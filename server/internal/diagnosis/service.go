package diagnosis

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/device"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/entitlement"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/events"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/i18n"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/plant"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/quota"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/telemetry"
)

// Error codes.
const (
	CodeDeviceOffline  = "device_offline"
	CodeNoReadings     = "no_readings"
	CodeQuotaExhausted = "diagnosis_quota_exhausted"
)

// window is how far back a diagnosis looks.
const window = 7 * 24 * time.Hour

// Service implements the diagnosis use cases.
type Service struct {
	DB        *pg.DB
	Clock     clock.Clock
	Cfg       *config.Config
	Catalog   *i18n.Catalog
	Plants    *plant.Service
	Devices   *device.Service
	Telemetry *telemetry.Service
	Log       *slog.Logger
}

// Quota returns the user's allowance right now.
func (s *Service) Quota(ctx context.Context, user *httpx.Principal) (quota.Status, error) {
	now := s.Clock.Now()
	q := s.DB.Q()
	membership, err := entitlement.Current(ctx, q, user.UserID, now)
	if err != nil {
		return quota.Status{}, httpx.Internal(err)
	}
	status, err := quota.Get(ctx, q, user.UserID, s.Cfg.FreeDiagnosesPerMonth, membership.IsVIP, now, quota.Location(user.Timezone))
	if err != nil {
		return quota.Status{}, httpx.Internal(err)
	}
	return status, nil
}

// Create generates a diagnosis for one of the user's plants.
//
// Rules (PRD FR-4): the device must be online; a free account uses one of its monthly
// diagnoses, a member none; when the allowance is used up the answer is 402. The request
// carries an idempotency key: a retry (flaky network, double tap) returns the report that
// already exists instead of producing, and charging for, a second one.
func (s *Service) Create(ctx context.Context, user *httpx.Principal, plantID uuid.UUID, idempotencyKey string) (db.Diagnosis, error) {
	q := s.DB.Q()
	if existing, err := q.FindDiagnosisByIdempotencyKey(ctx, db.FindDiagnosisByIdempotencyKeyParams{
		UserID: user.UserID, IdempotencyKey: idempotencyKey,
	}); err == nil {
		return existing, nil
	} else if !pg.NoRows(err) {
		return db.Diagnosis{}, httpx.Internal(err)
	}

	p, err := s.Plants.Get(ctx, user.UserID, plantID)
	if err != nil {
		return db.Diagnosis{}, err
	}
	now := s.Clock.Now()

	boundRow, err := q.GetBoundDeviceForPlant(ctx, plantID)
	if err != nil && !pg.NoRows(err) {
		return db.Diagnosis{}, httpx.Internal(err)
	}
	if pg.NoRows(err) || !s.Devices.Online(device.Bound{Device: boundRow.Device, Binding: boundRow.DeviceBinding}, now) {
		return db.Diagnosis{}, httpx.Err(http.StatusConflict, CodeDeviceOffline)
	}

	readings, err := s.Telemetry.Between(ctx, plantID, now.Add(-window), now)
	if err != nil {
		return db.Diagnosis{}, httpx.Internal(err)
	}
	if len(readings) == 0 {
		return db.Diagnosis{}, httpx.Err(http.StatusConflict, CodeNoReadings)
	}
	species, err := s.Plants.Species(ctx, q, p.SpeciesKey)
	if err != nil {
		return db.Diagnosis{}, httpx.Internal(err)
	}

	// The report is computed before the transaction: it is pure and may take a moment.
	loc := quota.Location(user.Timezone)
	samples := make([]Sample, 0, len(readings))
	for _, r := range readings {
		samples = append(samples, Sample{At: r.MeasuredAt, Temperature: r.TemperatureC, Humidity: r.HumidityPct, SoilMoisture: r.SoilMoisturePct})
	}
	report := Generate(Input{
		Samples: samples, Bands: plant.Bands(species), SpeciesKey: species.Key, WaterNeeds: species.WaterNeeds, Now: now, Location: loc,
	})
	raw, err := json.Marshal(report)
	if err != nil {
		return db.Diagnosis{}, httpx.Internal(err)
	}

	membership, err := entitlement.Current(ctx, q, user.UserID, now)
	if err != nil {
		return db.Diagnosis{}, httpx.Internal(err)
	}
	charged := !membership.IsVIP // only diagnoses made on the free tier use the allowance
	period, resetsAt := quota.Period(now, loc)
	info := httpx.Info(ctx)

	params := db.InsertDiagnosisParams{
		ID: uuid.Must(uuid.NewV7()), UserID: user.UserID, PlantID: plantID, IdempotencyKey: idempotencyKey,
		PlantName: p.Name, SpeciesKey: species.Key, Score: int16(report.Score), Verdict: report.Verdict,
		Report: raw, EngineVersion: EngineVersion, Charged: charged, Now: now,
	}
	if charged {
		params.QuotaPeriod = &period
	}

	var created db.Diagnosis
	var exhausted *httpx.APIError
	err = s.DB.InTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		// Insert first: a concurrent request with the same idempotency key waits on the
		// unique index here and then fails, before it could charge the allowance too.
		var err error
		if created, err = q.InsertDiagnosis(ctx, params); err != nil {
			return err
		}
		if charged {
			_, ok, err := quota.Charge(ctx, q, user.UserID, period, s.Cfg.FreeDiagnosesPerMonth, now)
			if err != nil {
				return err
			}
			if !ok {
				exhausted = httpx.Err(http.StatusPaymentRequired, CodeQuotaExhausted).
					With("limit", s.Cfg.FreeDiagnosesPerMonth).
					With("used", s.Cfg.FreeDiagnosesPerMonth).
					With("resets_at", resetsAt.Format(time.RFC3339))
				return exhausted // rolls the insert back
			}
		}
		return events.Emit(ctx, q, events.DiagnosisCreated, &user.UserID, info.InstallationID,
			map[string]any{"charged": charged, "score": report.Score, "verdict": report.Verdict}, now)
	})
	switch {
	case err == nil:
		return created, nil
	case exhausted != nil && errors.Is(err, exhausted):
		if emitErr := events.Emit(ctx, s.DB.Q(), events.DiagnosisBlockedQuota, &user.UserID, info.InstallationID, nil, now); emitErr != nil {
			s.Log.Warn("could not record a blocked diagnosis", "err", emitErr)
		}
		return db.Diagnosis{}, exhausted
	case pg.IsCode(err, pg.CodeUniqueViolation) && pg.ConstraintName(err) == "diagnoses_idempotency_key":
		existing, err := s.DB.Q().FindDiagnosisByIdempotencyKey(ctx, db.FindDiagnosisByIdempotencyKeyParams{
			UserID: user.UserID, IdempotencyKey: idempotencyKey,
		})
		if err != nil {
			return db.Diagnosis{}, httpx.Internal(err)
		}
		return existing, nil
	default:
		return db.Diagnosis{}, httpx.Internal(err)
	}
}

// Get returns one of the user's reports.
func (s *Service) Get(ctx context.Context, userID, id uuid.UUID) (db.Diagnosis, error) {
	d, err := s.DB.Q().GetDiagnosisForUser(ctx, db.GetDiagnosisForUserParams{ID: id, UserID: userID})
	if pg.NoRows(err) {
		return db.Diagnosis{}, httpx.NotFound()
	}
	if err != nil {
		return db.Diagnosis{}, httpx.Internal(err)
	}
	return d, nil
}

// List returns the user's reports, newest first, starting after the given position.
func (s *Service) List(ctx context.Context, userID uuid.UUID, beforeAt *time.Time, beforeID *uuid.UUID, limit int32) ([]db.Diagnosis, error) {
	rows, err := s.DB.Q().ListDiagnosesForUser(ctx, db.ListDiagnosesForUserParams{
		UserID: userID, BeforeCreatedAt: beforeAt, BeforeID: beforeID, MaxRows: limit,
	})
	if err != nil {
		return nil, httpx.Internal(err)
	}
	return rows, nil
}

// IsVIP reports the reader's membership, which decides whether the expert section shows.
func (s *Service) IsVIP(ctx context.Context, userID uuid.UUID) (bool, error) {
	status, err := entitlement.Current(ctx, s.DB.Q(), userID, s.Clock.Now())
	if err != nil {
		return false, httpx.Internal(err)
	}
	return status.IsVIP, nil
}
