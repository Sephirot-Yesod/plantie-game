package display

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/mood"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// The face of a monitor on battery.
//
// Such a monitor sleeps, so nothing can be sent to it. When it wakes up it reports, reads
// the named shadow <prefix>-display, writes desired.display to its face and reports what it
// did (reported.apply_result and reported.display). This side keeps desired.display equal
// to what the face should show and watches for the monitor's answer.
//
// The document says more than "show this": status tells the monitor whether there is a
// face to write to at all (inactive), whether the evaluation of its last report is still
// to come (awaiting_result), finished without a mood (unavailable) or finished with one
// (ready). evaluated_ts is the time of the report the document answers, so a monitor that
// just reported can tell an answer to that report from an older one.

// Statuses of a shadow row.
const (
	ShadowPending     = "pending"         // a revision that is not in the cloud yet
	ShadowSaved       = "cloud_saved"     // in the cloud; the monitor has not answered
	ShadowWritten     = "device_written"  // the monitor wrote it to the face
	ShadowInactive    = "device_inactive" // the monitor confirmed that there is nothing to show
	ShadowFailed      = "device_failed"   // the monitor could not write it
	ShadowUnconfirmed = "unconfirmed"     // no answer within the confirmation period
)

const (
	shadowTimeout    = 15 * time.Second // one call to the cloud
	shadowStaleAfter = 2 * time.Minute  // a look that never reported back is taken over
	shadowRetryAfter = 30 * time.Second // pause after a failed look
)

var shadowErrorCode = regexp.MustCompile(`^[a-z0-9_]{0,64}$`)

// shadowTarget builds the document a monitor's shadow should hold, without its revision.
// A monitor without a legitimate target gets an explicit "inactive": the previous owner's
// or the previous face's emoji is never left standing.
func (s *Service) shadowTarget(ctx context.Context, q *db.Queries, dev db.Device) (map[string]any, error) {
	doc := map[string]any{
		"schema_version": SchemaDisplayShadow, "device_id": dev.Serial, "status": "inactive",
		"binding_id": nil, "binding_epoch": nil, "sub_device_id": nil, "emoji": nil, "ble_command": nil,
		"source_ts": nil, "evaluated_ts": nil, "evaluation_id": nil, "result_kind": nil,
	}
	binding, err := q.GetActiveBindingForDevice(ctx, dev.ID)
	if pg.NoRows(err) {
		return doc, nil
	}
	if err != nil {
		return nil, err
	}
	doc["binding_id"] = binding.ID.String()
	relation, err := q.GetDeviceFace(ctx, dev.ID)
	if pg.NoRows(err) || (err == nil && (relation.FaceID == nil || relation.PowerMode != PowerBattery)) {
		return doc, nil
	}
	if err != nil {
		return nil, err
	}
	doc["binding_epoch"], doc["sub_device_id"], doc["status"] = relation.Epoch.String(), *relation.FaceID, "awaiting_result"
	if relation.BindingID == nil || *relation.BindingID != binding.ID {
		return doc, nil // the monitor has not reported since it was bound
	}
	doc["evaluation_id"], doc["evaluated_ts"], doc["status"] = relation.EvaluationID.String(), relation.ReportedAt.Unix(), "unavailable"
	current, err := q.GetCurrentDisplay(ctx, dev.ID)
	if pg.NoRows(err) {
		return doc, nil
	}
	if err != nil {
		return nil, err
	}
	doc["status"], doc["emoji"], doc["ble_command"] = "ready", current.Emoji, mood.FaceFile(current.Emoji)
	doc["source_ts"] = current.SourceAt.Unix()
	// "retained": the last report had nothing a mood could be worked out from, and the face
	// keeps the one from before.
	doc["result_kind"] = "retained"
	if current.SourceAt.Equal(relation.ReportedAt) {
		doc["result_kind"] = "calculated"
	}
	return doc, nil
}

// shadowLease is one claimed look at a monitor's shadow.
type shadowLease struct {
	row     db.DisplayShadow
	thing   string
	payload map[string]any // normalised, with its revision
	skip    bool           // this monitor does not get a shadow
}

// SyncShadows looks at the shadows that are due, at most max of them, and returns how many
// it handled.
func (s *Service) SyncShadows(ctx context.Context, max int) (int, error) {
	if s.Link == nil {
		return 0, nil
	}
	handled := 0
	for handled < max && ctx.Err() == nil {
		lease, err := s.claimShadow(ctx)
		if err != nil {
			return handled, err
		}
		if lease == nil {
			break
		}
		handled++
		now := s.Clock.Now()
		release := db.ReleaseShadowSyncParams{DeviceID: lease.row.DeviceID, Generation: lease.row.Generation, Now: now}
		if lease.skip {
			if err := s.DB.Q().ReleaseShadowSync(ctx, release); err != nil {
				return handled, err
			}
			continue
		}
		finish, err := s.lookAtShadow(ctx, lease, now)
		if err != nil {
			// The cloud could not be reached or holds something unexpected. Only the kind of
			// failure is kept: its text can carry what the cloud answered.
			s.Log.Warn("a display shadow could not be brought up to date", "device", lease.thing, "err", err)
			retryAt := now.Add(shadowRetryAfter)
			release.NextAttemptAt, release.LastError = &retryAt, text(bounded(err.Error()))
			if err := s.DB.Q().ReleaseShadowSync(ctx, release); err != nil {
				return handled, err
			}
			continue
		}
		recorded, err := s.DB.Q().FinishShadowSync(ctx, *finish)
		if err != nil {
			return handled, err
		}
		if recorded == 0 {
			// Someone asked to look again meanwhile; that request stands.
			release.NextAttemptAt = &now
			if err := s.DB.Q().ReleaseShadowSync(ctx, release); err != nil {
				return handled, err
			}
		}
	}
	return handled, nil
}

// claimShadow takes the next shadow that is due and brings its document up to date with
// the database, giving it a new revision if it changed.
func (s *Service) claimShadow(ctx context.Context) (*shadowLease, error) {
	now := s.Clock.Now()
	var lease *shadowLease
	err := s.DB.InTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		row, err := q.ClaimDisplayShadow(ctx, db.ClaimDisplayShadowParams{Now: now, StaleBefore: now.Add(-shadowStaleAfter)})
		if pg.NoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		dev, err := q.GetDevice(ctx, row.DeviceID)
		if err != nil {
			return err
		}
		lease = &shadowLease{row: row, thing: dev.Serial}
		if !s.Cfg.DisplayShadowFor(dev.Serial) {
			lease.skip = true
			return nil
		}
		target, err := s.shadowTarget(ctx, q, dev)
		if err != nil {
			return err
		}
		if target, err = normalise(target); err != nil {
			return err
		}
		var stored map[string]any
		if err := json.Unmarshal(row.Payload, &stored); err != nil {
			return err
		}
		delete(stored, "revision")
		if !reflect.DeepEqual(stored, target) {
			lease.row.Revision++
			target["revision"] = lease.row.Revision
			raw, err := json.Marshal(target)
			if err != nil {
				return err
			}
			lease.row.Payload, lease.row.Status = raw, ShadowPending
			lease.row.PublishedAt, lease.row.PublishedRevision, lease.row.ConfirmedAt = nil, nil, nil
			if err := q.SetShadowTarget(ctx, db.SetShadowTargetParams{
				DeviceID: row.DeviceID, Revision: lease.row.Revision, Payload: raw, Now: now,
			}); err != nil {
				return err
			}
		}
		lease.payload, err = normalise(json.RawMessage(lease.row.Payload))
		return err
	})
	return lease, err
}

// lookAtShadow compares the cloud with the claimed document, writes the document if they
// differ, and otherwise reads the monitor's answer. It returns what to record.
func (s *Service) lookAtShadow(ctx context.Context, lease *shadowLease, now time.Time) (*db.FinishShadowSyncParams, error) {
	name := s.Cfg.DisplayShadowName()
	call := func(fn func(context.Context) error) error {
		callCtx, cancel := context.WithTimeout(ctx, shadowTimeout)
		defer cancel()
		return fn(callCtx)
	}
	var doc ShadowDocument
	read := func(c context.Context) (err error) { doc, err = s.Link.Shadow(c, lease.thing, name); return }
	err := call(read)
	if errors.Is(err, ErrNoShadow) {
		// Create it with a neutral marker in "reported". "desired" is only ever written
		// against a version, so two writers cannot overwrite each other.
		if err = call(func(c context.Context) error {
			return s.Link.UpdateShadow(c, lease.thing, name, json.RawMessage(`{"reported":{"bootstrap":true}}`), 0)
		}); err == nil {
			err = call(read)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("read the shadow: %w", err)
	}

	row := lease.row
	finish := &db.FinishShadowSyncParams{
		DeviceID: row.DeviceID, Generation: row.Generation, Revision: row.Revision, Now: now,
		Status: ShadowSaved, PublishedAt: row.PublishedAt, PublishedRevision: &row.Revision,
	}
	desired, _ := doc.Desired["display"].(map[string]any)
	if cloud, ok := desired["revision"].(float64); ok && int64(cloud) > row.Revision {
		// Somebody restored an old database, or two environments share one shadow.
		return nil, fmt.Errorf("the cloud holds revision %d, newer than revision %d here: not overwritten", int64(cloud), row.Revision)
	}
	want := withoutNulls(lease.payload)
	if !reflect.DeepEqual(desired, want) {
		state, err := json.Marshal(map[string]any{"desired": map[string]any{"display": lease.payload}})
		if err != nil {
			return nil, err
		}
		if err := call(func(c context.Context) error {
			return s.Link.UpdateShadow(c, lease.thing, name, state, doc.Version)
		}); err != nil {
			return nil, fmt.Errorf("write the shadow: %w", err)
		}
		finish.PublishedAt = &now
	} else {
		if finish.PublishedAt == nil {
			finish.PublishedAt = &now
		}
		if status, result := confirmation(doc.Reported, lease.payload, want); status != "" {
			raw, err := json.Marshal(result)
			if err != nil {
				return nil, err
			}
			finish.Status, finish.ConfirmedAt, finish.DeviceResult = status, &now, raw
		}
	}

	// Look again until the monitor has answered. It answers after its next report, which
	// on battery is up to an hour away; after the confirmation period nobody is waiting.
	switch {
	case finish.Status == ShadowWritten || finish.Status == ShadowInactive:
	case now.Sub(*finish.PublishedAt) >= s.Cfg.DisplayShadowConfirmTimeout:
		if finish.Status != ShadowFailed {
			finish.Status = ShadowUnconfirmed
		}
	default:
		next := now.Add(s.Cfg.DisplayShadowConfirm)
		finish.NextAttemptAt = &next
	}
	return finish, nil
}

// shadowIdentity is what the monitor's answer must repeat to count as an answer to this
// document and not to an earlier one.
var shadowIdentity = []string{"revision", "device_id", "binding_id", "binding_epoch", "sub_device_id", "evaluated_ts"}

// confirmation reads the monitor's answer from the reported part of the shadow. It returns
// the status to record and what the monitor said, or "" when there is no answer to this
// document yet.
func confirmation(reported, payload, want map[string]any) (string, map[string]any) {
	report, _ := reported["apply_result"].(map[string]any)
	if _, ok := report["revision"].(float64); !ok {
		return "", nil
	}
	for _, key := range shadowIdentity {
		if !reflect.DeepEqual(report[key], payload[key]) { // a key the cloud dropped as null reads as nil on both sides
			return "", nil
		}
	}
	said, _ := report["status"].(string)
	echoed, _ := reported["display"].(map[string]any)
	var status string
	switch {
	case said == "failed":
		status = ShadowFailed
	case !reflect.DeepEqual(echoed, want):
		return "", nil // the answer does not show the document it claims to answer
	case said == "written" && payload["status"] == "ready":
		status = ShadowWritten
	case said == "inactive" && payload["status"] != "ready":
		status = ShadowInactive
	default:
		return "", nil
	}
	result := map[string]any{"status": said}
	for _, key := range shadowIdentity {
		result[key] = report[key]
	}
	// Only a short code is kept, never free text from a device.
	code, _ := report["error_code"].(string)
	if _, isText := report["error_code"].(string); (report["error_code"] != nil && !isText) || !shadowErrorCode.MatchString(code) {
		code = "invalid_error_code"
	}
	result["error_code"] = code
	return status, result
}

func uuidPtr(s string) *uuid.UUID {
	id, err := uuid.Parse(s)
	if err != nil {
		return nil
	}
	return &id
}
