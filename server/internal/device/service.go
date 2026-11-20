// Package device is the monitor registry and the binding of monitors to accounts
// (PRD FR-1, FR-5).
//
// The binding lives on the server and is the only authority: a device belongs to at most
// one account at a time (a partial unique index enforces it).
//
// The monitors are the hardware of the older plantie system. They carry no secret an app
// could read while pairing, so a device is bound by its id, first come first served, as
// plantie does it (DEVICE_BIND_PROOF=none). Because the ids are sequential, two things keep
// that from being an open door: only a device that has reported to the cloud recently can
// be bound (a unit in a warehouse cannot be taken), and attempts are limited per account
// and per device. Hardware that does carry a pairing secret can use claim_code instead, in
// which case an unknown serial and a wrong code give the same answer.
package device

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/events"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/i18n"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/plant"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/ratelimit"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/points"
)

// Error codes.
const (
	CodeBindProofInvalid = "bind_proof_invalid"
	CodeBoundElsewhere   = "device_bound_elsewhere"
	CodeLimitReached     = "device_limit_reached"
	CodeNotBound         = "device_not_bound"
	CodeNotSeen          = "device_not_seen"
)

// NameMaxLength is the PRD's limit for a device name, in Unicode code points.
const NameMaxLength = 20

// Guessing (a claim code, or with binding by id the id itself) is limited per account and
// per device.
var (
	limitBindPerUser   = ratelimit.Rule{Max: 20, Window: time.Hour}
	limitBindPerSerial = ratelimit.Rule{Max: 10, Window: time.Hour}
)

// Service implements the device use cases.
type Service struct {
	DB      *pg.DB
	Clock   clock.Clock
	Cfg     *config.Config
	Catalog *i18n.Catalog
	Limiter *ratelimit.Limiter
	Log     *slog.Logger
	// OnBindingChange, when set, runs inside the transaction that binds or unbinds a
	// monitor, after the binding was created or closed. Package display uses it to stop
	// showing one owner's plant on a monitor that is not theirs any more.
	OnBindingChange func(ctx context.Context, q *db.Queries, deviceID uuid.UUID, now time.Time) error
}

// Bound is a device together with its active binding.
type Bound struct {
	Device  db.Device
	Binding db.DeviceBinding
	// Display is what the monitor's face should show, when there is something (List and Get
	// fill it in; see package display for how it comes about).
	Display *db.GetCurrentDisplayRow
}

func (s *Service) bindingChanged(ctx context.Context, q *db.Queries, deviceID uuid.UUID, now time.Time) error {
	if s.OnBindingChange == nil {
		return nil
	}
	return s.OnBindingChange(ctx, q, deviceID, now)
}

// withDisplay adds what the face shows to a bound device.
func (s *Service) withDisplay(ctx context.Context, b Bound) (Bound, error) {
	current, err := s.DB.Q().GetCurrentDisplay(ctx, b.Device.ID)
	switch {
	case err == nil:
		b.Display = &current
	case !pg.NoRows(err):
		return Bound{}, httpx.Internal(err)
	}
	return b, nil
}

// Online reports whether new readings arrived recently enough (PRD FR-2: offline after two
// hours without data). last_seen_at is cleared when a device is bound, so it always refers
// to data uploaded under the current binding.
func (s *Service) Online(b Bound, now time.Time) bool {
	seen := b.Device.LastSeenAt
	return seen != nil && now.Sub(*seen) <= s.Cfg.DeviceOfflineAfter
}

// BindResult is what binding returns.
type BindResult struct {
	Bound         Bound
	Plant         db.Plant
	AlreadyBound  bool
	PointsAwarded int64
	PointsBalance int64
}

// Bind binds the device with the given serial to the user.
func (s *Service) Bind(ctx context.Context, user *httpx.Principal, serial, claimCode string) (*BindResult, error) {
	if err := s.Limiter.Allow(ctx, "bind:user:"+user.UserID.String(), limitBindPerUser, httpx.CodeRateLimited); err != nil {
		return nil, err
	}
	if err := s.Limiter.Allow(ctx, "bind:serial:"+serial, limitBindPerSerial, httpx.CodeRateLimited); err != nil {
		return nil, err
	}

	now := s.Clock.Now()
	info := httpx.Info(ctx)
	result := &BindResult{}

	err := s.DB.InTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		// Lock order everywhere: user first, then device.
		if _, err := q.LockUser(ctx, user.UserID); err != nil {
			return err
		}
		dev, err := q.LockDeviceBySerial(ctx, serial)
		if pg.NoRows(err) {
			return httpx.Err(http.StatusForbidden, CodeBindProofInvalid)
		}
		if err != nil {
			return err
		}
		if s.Cfg.DeviceBindProof == config.BindProofClaimCode {
			sum := sha256.Sum256([]byte(claimCode))
			if dev.ClaimHash == nil || subtle.ConstantTimeCompare(sum[:], dev.ClaimHash) != 1 {
				return httpx.Err(http.StatusForbidden, CodeBindProofInvalid)
			}
		}

		current, err := q.GetActiveBindingForDevice(ctx, dev.ID)
		switch {
		case err == nil && current.UserID == user.UserID:
			// Binding the device you already have is not an error and awards nothing.
			p, err := q.GetPlantForUser(ctx, db.GetPlantForUserParams{ID: current.PlantID, UserID: user.UserID})
			if err != nil {
				return err
			}
			balance, err := points.Balance(ctx, q, user.UserID)
			if err != nil {
				return err
			}
			result.Bound, result.Plant, result.AlreadyBound, result.PointsBalance = Bound{Device: dev, Binding: current}, p, true, balance
			return nil
		case err == nil:
			return httpx.Err(http.StatusConflict, CodeBoundElsewhere)
		case !pg.NoRows(err):
			return err
		}

		// Bound by id alone: the monitor must have reported in lately, which only a unit that
		// is switched on and connected does.
		if s.Cfg.DeviceBindProof == config.BindProofNone && s.Cfg.DeviceBindSeenWithin > 0 {
			if dev.LastContactAt == nil || now.Sub(*dev.LastContactAt) > s.Cfg.DeviceBindSeenWithin {
				return httpx.Err(http.StatusConflict, CodeNotSeen)
			}
		}

		owned, err := q.CountActiveBindingsForUser(ctx, user.UserID)
		if err != nil {
			return err
		}
		if owned >= int64(s.Cfg.MaxDevicesPerAccount) {
			return httpx.Err(http.StatusConflict, CodeLimitReached).With("limit", s.Cfg.MaxDevicesPerAccount)
		}

		// The same account binding the same monitor again within the retention period gets
		// its plant, history and settings back.
		binding := db.CreateBindingParams{
			ID: uuid.Must(uuid.NewV7()), DeviceID: dev.ID, UserID: user.UserID, ReportIntervalMin: 10, Now: now,
			Name: s.Catalog.Text(user.Language, "srv.device.default_name", nil),
		}
		restored := false
		p, err := q.FindRestorablePlant(ctx, db.FindRestorablePlantParams{DeviceID: dev.ID, UserID: user.UserID, Now: now})
		switch {
		case err == nil:
			if p, err = q.RestorePlant(ctx, db.RestorePlantParams{ID: p.ID, Now: now}); err != nil {
				return err
			}
			if last, err := q.GetLastBindingForPlant(ctx, p.ID); err == nil {
				binding.Name, binding.ReportIntervalMin = last.Name, last.ReportIntervalMin
			}
			restored = true
		case pg.NoRows(err):
			p, err = q.CreatePlant(ctx, db.CreatePlantParams{
				ID: uuid.Must(uuid.NewV7()), UserID: user.UserID, SpeciesKey: plant.GenericSpecies, Now: now,
				Name: s.Catalog.Text(user.Language, "srv.plant.default_name", nil),
			})
			if err != nil {
				return err
			}
		default:
			return err
		}
		binding.PlantID = p.ID

		created, err := q.CreateBinding(ctx, binding)
		if pg.IsCode(err, pg.CodeUniqueViolation) {
			return httpx.Err(http.StatusConflict, CodeBoundElsewhere)
		}
		if err != nil {
			return err
		}
		if err := q.ResetDeviceSeen(ctx, db.ResetDeviceSeenParams{ID: dev.ID, Now: now}); err != nil {
			return err
		}
		dev.LastSeenAt = nil
		if err := s.bindingChanged(ctx, q, dev.ID, now); err != nil {
			return err
		}

		// First-bind bonus (PRD FR-8): once per account and once per physical monitor, so
		// passing one monitor between new accounts earns nothing.
		award, err := points.Award(ctx, tx, points.AwardInput{
			UserID:    user.UserID,
			Rule:      points.RuleFirstBind,
			DedupeKey: points.RuleFirstBind,
			ClaimKeys: []string{"first_bind:user:" + user.UserID.String(), "first_bind:hw:" + dev.Serial},
			RefType:   "device",
			RefID:     dev.ID.String(),
			Now:       now,
		})
		if err != nil {
			return err
		}

		result.Bound, result.Plant = Bound{Device: dev, Binding: created}, p
		result.PointsAwarded, result.PointsBalance = award.Awarded, award.Balance
		return events.Emit(ctx, q, events.DeviceBound, &user.UserID, info.InstallationID,
			map[string]any{"points_awarded": award.Awarded, "restored": restored, "model": dev.Model}, now)
	})
	if err != nil {
		var ae *httpx.APIError
		if errors.As(err, &ae) {
			// Count failed binds for the "binding success rate" funnel (PRD section 7).
			if emitErr := events.Emit(ctx, s.DB.Q(), events.DeviceBindFailed, &user.UserID, info.InstallationID,
				map[string]any{"code": ae.Code}, now); emitErr != nil {
				s.Log.Warn("could not record a failed bind", "err", emitErr)
			}
			return nil, ae
		}
		return nil, httpx.Internal(err)
	}
	return result, nil
}

// Unbind releases one of the user's devices.
func (s *Service) Unbind(ctx context.Context, userID, deviceID uuid.UUID) error {
	now := s.Clock.Now()
	err := s.DB.InTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		binding, err := q.LockActiveBindingForUser(ctx, db.LockActiveBindingForUserParams{DeviceID: deviceID, UserID: userID})
		if err != nil {
			return err
		}
		return s.unbind(ctx, q, binding, "user", now)
	})
	if pg.NoRows(err) {
		return httpx.NotFound()
	}
	if err != nil {
		return httpx.Internal(err)
	}
	return nil
}

// UnbindAllForUser releases every device of a user inside the caller's transaction. Account
// deletion uses it (account.Unbinder).
func (s *Service) UnbindAllForUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID, reason string, now time.Time) error {
	q := db.New(tx)
	bindings, err := q.ListActiveBindingsForUserForUpdate(ctx, userID)
	if err != nil {
		return err
	}
	for _, b := range bindings {
		if err := s.unbind(ctx, q, b, reason, now); err != nil {
			return err
		}
	}
	return nil
}

// unbind closes a binding and hides its plant. From this statement on, every read of the
// plant's readings and reports finds nothing ("cleared" for the user, PRD FR-5). The rows
// themselves are deleted when the retention period ends (the prototype promises 30 days
// for re-binding); with UNBIND_RETENTION_DAYS=0 they are deleted right here.
func (s *Service) unbind(ctx context.Context, q *db.Queries, b db.DeviceBinding, reason string, now time.Time) error {
	if err := q.CloseBinding(ctx, db.CloseBindingParams{ID: b.ID, Now: now, Reason: reason}); err != nil {
		return err
	}
	if s.Cfg.UnbindRetentionDays == 0 {
		if err := q.DeletePlant(ctx, b.PlantID); err != nil {
			return err
		}
	} else if err := q.ArchivePlant(ctx, db.ArchivePlantParams{
		ID: b.PlantID, Now: now, PurgeAfter: now.AddDate(0, 0, s.Cfg.UnbindRetentionDays),
	}); err != nil {
		return err
	}
	if err := s.bindingChanged(ctx, q, b.DeviceID, now); err != nil {
		return err
	}
	return events.Emit(ctx, q, events.DeviceUnbound, &b.UserID, nil, map[string]any{"reason": reason}, now)
}

// List returns the user's bound devices.
func (s *Service) List(ctx context.Context, userID uuid.UUID) ([]Bound, error) {
	rows, err := s.DB.Q().ListBoundDevices(ctx, userID)
	if err != nil {
		return nil, httpx.Internal(err)
	}
	out := make([]Bound, 0, len(rows))
	for _, r := range rows {
		b, err := s.withDisplay(ctx, Bound{Device: r.Device, Binding: r.DeviceBinding})
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// Get returns one of the user's bound devices; anything else is "not found".
func (s *Service) Get(ctx context.Context, userID, deviceID uuid.UUID) (Bound, error) {
	row, err := s.DB.Q().GetBoundDevice(ctx, db.GetBoundDeviceParams{UserID: userID, DeviceID: deviceID})
	if pg.NoRows(err) {
		return Bound{}, httpx.NotFound()
	}
	if err != nil {
		return Bound{}, httpx.Internal(err)
	}
	return s.withDisplay(ctx, Bound{Device: row.Device, Binding: row.DeviceBinding})
}

// Update renames a device and/or changes the wanted reporting interval. The interval is
// handed to the device with the next upload (see telemetry.Result.DesiredIntervalMin).
func (s *Service) Update(ctx context.Context, userID, deviceID uuid.UUID, name *string, intervalMin *int32) (Bound, error) {
	params := db.UpdateBindingParams{}
	if name != nil {
		trimmed := strings.TrimSpace(*name)
		if n := utf8.RuneCountInString(trimmed); n < 1 || n > NameMaxLength {
			return Bound{}, httpx.InvalidField("name", fmt.Sprintf("must be 1 to %d characters", NameMaxLength))
		}
		params.Name = &trimmed
	}
	if intervalMin != nil {
		v := int16(*intervalMin)
		params.ReportIntervalMin = &v
	}

	err := s.DB.InTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		binding, err := q.LockActiveBindingForUser(ctx, db.LockActiveBindingForUserParams{DeviceID: deviceID, UserID: userID})
		if err != nil {
			return err
		}
		params.ID = binding.ID
		_, err = q.UpdateBinding(ctx, params)
		return err
	})
	if pg.NoRows(err) {
		return Bound{}, httpx.NotFound()
	}
	if err != nil {
		return Bound{}, httpx.Internal(err)
	}
	return s.Get(ctx, userID, deviceID)
}

// AuthenticateKey checks a monitor's own key for the direct-upload path. It returns nil
// when serial and key do not belong together.
func (s *Service) AuthenticateKey(ctx context.Context, serial, key string) (*httpx.DevicePrincipal, error) {
	dev, err := s.DB.Q().GetDeviceBySerial(ctx, serial)
	if pg.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(key))
	if dev.IngestKeyHash == nil || subtle.ConstantTimeCompare(sum[:], dev.IngestKeyHash) != 1 {
		return nil, nil
	}
	return &httpx.DevicePrincipal{DeviceID: dev.ID, Serial: dev.Serial}, nil
}

// Registered is a newly registered device together with its secrets. The secrets exist in
// clear only here: the database keeps hashes.
type Registered struct {
	Device    db.Device
	ClaimCode string
	IngestKey string
}

// Register adds a device to the registry. In production this is what a provisioning import
// will call; today the developer tools use it to create virtual devices.
func (s *Service) Register(ctx context.Context, model string, virtual bool) (*Registered, error) {
	if model == "" {
		model = "Monitor Pro"
	}
	enc := base32.StdEncoding.WithPadding(base32.NoPadding)
	random := func(n int) ([]byte, error) {
		b := make([]byte, n)
		_, err := rand.Read(b)
		return b, err
	}
	serialBytes, err := random(6)
	if err != nil {
		return nil, err
	}
	claimBytes, err := random(8)
	if err != nil {
		return nil, err
	}
	keyBytes, err := random(32)
	if err != nil {
		return nil, err
	}
	serial := "PEM" + enc.EncodeToString(serialBytes)[:10]
	claim := enc.EncodeToString(claimBytes)[:12]
	key := "dk_" + base64.RawURLEncoding.EncodeToString(keyBytes)
	bleName := "plantemoji_" + serial[len(serial)-4:]
	firmware := "2.1.4"

	claimHash, keyHash := sha256.Sum256([]byte(claim)), sha256.Sum256([]byte(key))
	dev, err := s.DB.Q().CreateDevice(ctx, db.CreateDeviceParams{
		ID: uuid.Must(uuid.NewV7()), Serial: serial, Model: model, BleName: &bleName,
		ClaimHash: claimHash[:], IngestKeyHash: keyHash[:], FirmwareVersion: &firmware,
		IsVirtual: virtual, Now: s.Clock.Now(),
	})
	if err != nil {
		return nil, err
	}
	return &Registered{Device: dev, ClaimCode: claim, IngestKey: key}, nil
}

// DefaultModel names a monitor that registered itself and did not say what it is.
const DefaultModel = "plantemoji monitor"

// Contact records that a device reported in through the cloud, registering it if this is
// the first time. model is the hardware version the device reported, if it did.
func (s *Service) Contact(ctx context.Context, serial, model string) (db.Device, error) {
	params := db.TouchDeviceContactParams{ID: uuid.Must(uuid.NewV7()), Serial: serial, Model: DefaultModel, Now: s.Clock.Now()}
	if model != "" {
		params.Model, params.ReportedModel = model, &model
	}
	dev, err := s.DB.Q().TouchDeviceContact(ctx, params)
	if err != nil {
		return db.Device{}, fmt.Errorf("record contact of device %s: %w", serial, err)
	}
	return dev, nil
}
