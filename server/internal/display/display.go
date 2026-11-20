// Package display decides what the face on a monitor shows and gets it there.
//
// The monitor (plantie's T5 hardware) carries a small detachable screen, the face. Every
// device message says which face is attached and how the monitor is powered. What the face
// shows is the plant's mood, the same one the app's home screen shows (package condition).
// It reaches the face in one of three ways, as in plantie:
//
//   - a monitor that is plugged in ("active") stays connected: the server publishes a
//     display message to it and waits for its acknowledgement (delivery.go);
//   - a monitor on battery sleeps between reports: it reads a shadow document when it wakes
//     up and writes back what it did (shadow.go);
//   - the app can read the current command from the API and write it to the face over
//     Bluetooth itself.
//
// The wire formats are in wire.go and in doc/PROTOCOL.device.md.
package display

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/condition"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/device"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/mood"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/quota"
)

// How a monitor is powered (the power_mode of the device protocol).
const (
	PowerActive  = "active"
	PowerBattery = "battery"
)

// Link is the way to the monitors: the data endpoint of AWS IoT Core, or a stand-in.
type Link interface {
	// Publish sends one MQTT message with QoS 1 and without the retain flag. Success means
	// the broker took it, not that a monitor received it.
	Publish(ctx context.Context, topic string, payload []byte) error
	// Shadow reads a named shadow of a thing. ErrNoShadow means it does not exist yet.
	Shadow(ctx context.Context, thing, name string) (ShadowDocument, error)
	// UpdateShadow merges state (an object with "desired" and/or "reported") into a named
	// shadow; a null value removes a key. With a version other than zero the update only
	// happens if the shadow still has that version (ErrShadowConflict otherwise).
	UpdateShadow(ctx context.Context, thing, name string, state json.RawMessage, version int64) error
}

// Errors of a Link.
var (
	ErrNoShadow       = errors.New("the shadow does not exist")
	ErrShadowConflict = errors.New("the shadow was changed in the meantime")
)

// ShadowDocument is the part of a shadow this package looks at.
type ShadowDocument struct {
	Version  int64
	Desired  map[string]any
	Reported map[string]any
}

// Service keeps track of faces and what they show.
type Service struct {
	DB        *pg.DB
	Clock     clock.Clock
	Cfg       *config.Config
	Log       *slog.Logger
	Condition *condition.Evaluator
	// Link is nil in a process that cannot reach monitors; nothing is sent then, and the
	// app's Bluetooth path still works.
	Link Link
}

// Observation is what one device message says about the monitor's face.
type Observation struct {
	DeviceID uuid.UUID
	// At is the message's own time ("ts"), which orders observations.
	At time.Time
	// FaceID is "" when the monitor reports that no face is attached.
	FaceID    string
	PowerMode string
	// Usable says whether the message carried a sample with at least one value. Without
	// one there is nothing new to judge, and the face keeps what it shows.
	Usable bool
}

// Observe takes in what a message from a bound monitor says about its face, works out
// what the face should show now and asks for that to be delivered. It is called for every
// reading message once its samples are stored, and can be repeated: a message handled
// twice changes nothing the second time.
func (s *Service) Observe(ctx context.Context, o Observation) error {
	now := s.Clock.Now()
	return s.DB.InTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		// The device row first: binding and unbinding hold it too.
		dev, err := q.LockDevice(ctx, o.DeviceID)
		if err != nil {
			return err
		}
		binding, err := q.GetActiveBindingForDevice(ctx, dev.ID)
		if pg.NoRows(err) {
			return nil // nobody's monitor: there is no plant whose mood it could show
		}
		if err != nil {
			return err
		}
		if err := q.LockFaceChanges(ctx); err != nil {
			return err
		}

		previous, err := q.GetDeviceFace(ctx, dev.ID)
		known := err == nil
		if err != nil && !pg.NoRows(err) {
			return err
		}
		if known && o.At.Before(previous.ReportedAt) {
			// An older message arriving late must not bring back a face that has since been
			// taken off or replaced.
			return nil
		}

		sameFace := known && o.FaceID != "" && previous.FaceID != nil && *previous.FaceID == o.FaceID
		if o.FaceID != "" && !sameFace {
			// The same for the face: if another monitor reported it after this message was
			// sent, the face has moved on and this message is the late one.
			holder, err := q.GetFaceHolder(ctx, db.GetFaceHolderParams{FaceID: &o.FaceID, DeviceID: dev.ID})
			if err == nil && holder.ReportedAt.After(o.At) {
				return nil
			}
			if err != nil && !pg.NoRows(err) {
				return err
			}
		}
		epoch := uuid.Must(uuid.NewV7())
		if known && (sameFace || o.FaceID == "") {
			epoch = previous.Epoch
		}
		var faceID *string
		if o.FaceID != "" {
			faceID = &o.FaceID
			if !sameFace {
				// The screen is an accessory that can be moved, even to another account's
				// monitor. Only the screen moves; plants and monitors stay where they are.
				moved, err := q.DetachFaceFromOthers(ctx, db.DetachFaceFromOthersParams{FaceID: faceID, DeviceID: dev.ID, At: o.At, Now: now})
				if err != nil {
					return err
				}
				for _, other := range moved {
					if err := s.targetGone(ctx, q, other, "the face was moved to another monitor", now); err != nil {
						return err
					}
				}
			}
		}
		relation, err := q.UpsertDeviceFace(ctx, db.UpsertDeviceFaceParams{
			DeviceID: dev.ID, FaceID: faceID, Epoch: epoch, PowerMode: o.PowerMode, ReportedAt: o.At,
			EvaluationID: uuid.Must(uuid.NewV7()), BindingID: &binding.ID, Now: now,
		})
		if err != nil {
			return err
		}
		// A command on its way to a face that is gone, replaced, or behind a monitor that
		// went to sleep is not sent again.
		if o.FaceID == "" || o.PowerMode != PowerActive || (known && !sameFace) {
			if err := s.targetGone(ctx, q, dev.ID, "the face or the power mode changed", now); err != nil {
				return err
			}
		} else if s.Cfg.DisplayShadowEnabled {
			if err := q.RequestShadowSync(ctx, db.RequestShadowSyncParams{DeviceID: dev.ID, Now: now}); err != nil {
				return err
			}
		}
		if o.FaceID == "" {
			return nil
		}

		// A message without a usable sample changes nothing on the screen: it is not blanked
		// for a sensor that failed once.
		if o.Usable {
			if err := s.evaluate(ctx, q, dev, binding, relation, o, now); err != nil {
				return err
			}
		}

		// Messages are not retained by the broker, so a monitor that was away has missed
		// what was sent meanwhile: every message from a plugged-in monitor gets the current
		// command sent again, as plantie does. The monitor ignores a revision it has shown.
		if o.PowerMode == PowerActive && s.Cfg.DisplayPublisherEnabled {
			if _, err := q.GetCurrentDisplay(ctx, dev.ID); err == nil {
				return q.RequestDisplayDelivery(ctx, db.RequestDisplayDeliveryParams{DeviceID: dev.ID, Now: now})
			} else if !pg.NoRows(err) {
				return err
			}
		}
		return nil
	})
}

// evaluate works out the plant's mood and writes it down as what the attached face should
// show. The caller holds LockFaceChanges.
func (s *Service) evaluate(ctx context.Context, q *db.Queries, dev db.Device, binding db.DeviceBinding, relation db.DeviceFace, o Observation, now time.Time) error {
	p, err := q.GetPlantForUser(ctx, db.GetPlantForUserParams{ID: binding.PlantID, UserID: binding.UserID})
	if err != nil {
		return err
	}
	owner, err := q.GetUser(ctx, binding.UserID)
	if err != nil {
		return err
	}
	snap, err := s.Condition.Now(ctx, q, device.Bound{Device: dev, Binding: binding}, p, quota.Location(owner.Timezone), now)
	if err != nil {
		return err
	}
	if snap.Mood.State != mood.StateOK {
		// The newest reading is too old to say how the plant is doing now (a backlog from a
		// monitor that was away): the face keeps what it shows.
		return nil
	}
	revision, changed := int64(1), true
	old, err := q.GetFaceDisplay(ctx, o.FaceID)
	switch {
	case err == nil:
		changed = old.DeviceID != dev.ID || old.Epoch != relation.Epoch || old.Emoji != snap.Mood.Code ||
			old.BindingID == nil || *old.BindingID != binding.ID || old.PlantID == nil || *old.PlantID != p.ID
		revision = old.Revision
		if changed {
			revision++
		}
	case !pg.NoRows(err):
		return err
	}
	if _, err := q.UpsertFaceDisplay(ctx, db.UpsertFaceDisplayParams{
		FaceID: o.FaceID, DeviceID: dev.ID, BindingID: &binding.ID, PlantID: &p.ID, Epoch: relation.Epoch,
		Emoji: snap.Mood.Code, Severity: snap.Mood.Severity, Revision: revision, SourceAt: o.At, Now: now,
	}); err != nil {
		return err
	}
	if changed {
		s.Log.Debug("the face shows something new", "device", dev.Serial, "face", o.FaceID,
			"emoji", snap.Mood.Code, "revision", revision)
	}
	return nil
}

// targetGone stops a delivery that is under way and has the battery shadow looked at.
func (s *Service) targetGone(ctx context.Context, q *db.Queries, deviceID uuid.UUID, reason string, now time.Time) error {
	if err := q.CancelDisplayDelivery(ctx, db.CancelDisplayDeliveryParams{DeviceID: deviceID, Reason: &reason, Now: now}); err != nil {
		return err
	}
	if !s.Cfg.DisplayShadowEnabled {
		return nil
	}
	return q.RequestShadowSync(ctx, db.RequestShadowSyncParams{DeviceID: deviceID, Now: now})
}

// BindingChanged is called inside the transaction that binds or unbinds a monitor
// (device.Service.OnBindingChange). After an unbind, nothing computed for the previous
// owner's plant is shown, sent or handed to the next owner.
func (s *Service) BindingChanged(ctx context.Context, q *db.Queries, deviceID uuid.UUID, now time.Time) error {
	_, err := q.GetActiveBindingForDevice(ctx, deviceID)
	switch {
	case pg.NoRows(err):
		if err := q.ForgetDisplaysOfDevice(ctx, db.ForgetDisplaysOfDeviceParams{DeviceID: deviceID, Now: now}); err != nil {
			return err
		}
		return s.targetGone(ctx, q, deviceID, "the monitor was unbound", now)
	case err != nil:
		return err
	}
	if !s.Cfg.DisplayShadowEnabled {
		return nil
	}
	return q.RequestShadowSync(ctx, db.RequestShadowSyncParams{DeviceID: deviceID, Now: now})
}

// Run sends what is due until ctx ends: display messages to monitors that are plugged in,
// and shadow documents for monitors on battery. Several processes may run it at once; each
// piece of work is claimed by one of them.
func (s *Service) Run(ctx context.Context) {
	if s.Link == nil {
		return
	}
	loop := func(every time.Duration, name string, step func(context.Context, int) (int, error)) {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			if _, err := step(ctx, 100); err != nil && ctx.Err() == nil {
				s.Log.Error(name+" failed; it is tried again", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}
	if s.Cfg.DisplayPublisherEnabled {
		go loop(s.Cfg.DisplayPoll, "sending display messages", s.DeliverDue)
	}
	if s.Cfg.DisplayShadowEnabled {
		go loop(s.Cfg.DisplayShadowPoll, "writing display shadows", s.SyncShadows)
	}
}
