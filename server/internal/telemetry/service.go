package telemetry

import (
	"context"
	"log/slog"
	"net/http"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/device"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/migrations"
)

// Where a reading came from (telemetry_readings.source).
const (
	SourceApp    int16 = 1 // uploaded by the app on the device's behalf
	SourceDevice int16 = 2 // sent by the device itself
)

// Reasons a single reading is not stored. The rest of its batch is unaffected.
const (
	ReasonInFuture         = "in_future"
	ReasonTooOld           = "too_old"
	ReasonBeforeBinding    = "before_binding"
	ReasonEmpty            = "empty"
	ReasonOutOfRange       = "out_of_range"
	ReasonDuplicateInBatch = "duplicate_in_batch"
)

// Service implements ingestion and history.
type Service struct {
	DB      *pg.DB
	Clock   clock.Clock
	Cfg     *config.Config
	Devices *device.Service
	Log     *slog.Logger
}

// Input is one uploaded reading.
type Input struct {
	MeasuredAt      time.Time
	TemperatureC    *float64
	HumidityPct     *float64
	SoilMoisturePct *float64
	LightLux        *float64
	BatteryPct      *int32
}

// DeviceReport is what the device says about itself at upload time.
type DeviceReport struct {
	BatteryPct        *int32
	RssiDbm           *int32
	FirmwareVersion   *string
	ReportIntervalMin *int32
}

// Rejection names one reading that was not stored.
type Rejection struct {
	Index  int
	Reason string
}

// Result is the outcome of one upload.
type Result struct {
	Accepted   int
	Duplicates int
	Rejected   []Rejection
	// DesiredIntervalMin is the reporting interval the owner chose; the uploader applies it
	// to the device.
	DesiredIntervalMin int
	ServerTime         time.Time
}

// IngestForUser stores readings the app collected from one of the user's devices.
func (s *Service) IngestForUser(ctx context.Context, userID, deviceID uuid.UUID, items []Input, report *DeviceReport) (*Result, error) {
	bound, err := s.Devices.Get(ctx, userID, deviceID)
	if err != nil {
		return nil, err
	}
	return s.ingest(ctx, bound, items, report, SourceApp)
}

// IngestForDevice stores readings sent by an authenticated device itself.
func (s *Service) IngestForDevice(ctx context.Context, dev *httpx.DevicePrincipal, items []Input, report *DeviceReport) (*Result, error) {
	binding, err := s.DB.Q().GetActiveBindingForDevice(ctx, dev.DeviceID)
	if pg.NoRows(err) {
		// Nobody owns the device right now, so there is no plant the data could belong to.
		return nil, httpx.Err(http.StatusConflict, device.CodeNotBound)
	}
	if err != nil {
		return nil, httpx.Internal(err)
	}
	return s.ingest(ctx, device.Bound{Device: db.Device{ID: dev.DeviceID, Serial: dev.Serial}, Binding: binding}, items, report, SourceDevice)
}

func (s *Service) ingest(ctx context.Context, bound device.Bound, items []Input, report *DeviceReport, source int16) (*Result, error) {
	now := s.Clock.Now()
	result := &Result{
		Rejected:           []Rejection{},
		DesiredIntervalMin: int(bound.Binding.ReportIntervalMin),
		ServerTime:         now,
	}

	// Readings from before the binding belong to nobody here, with one allowance: a monitor
	// samples on its own schedule, so what it measured in the minutes before it was bound is
	// kept (the owner sees a value at once instead of waiting for the next sample), unless
	// the device still belonged to someone else then.
	acceptFrom := bound.Binding.BoundAt
	if grace := s.Cfg.DevicePrebindGrace; grace > 0 {
		acceptFrom = acceptFrom.Add(-grace)
		previous, err := s.DB.Q().LastUnbindOfDevice(ctx, db.LastUnbindOfDeviceParams{DeviceID: bound.Device.ID, BindingID: bound.Binding.ID})
		switch {
		case err == nil && previous != nil && previous.After(acceptFrom):
			acceptFrom = *previous
		case err != nil && !pg.NoRows(err):
			return nil, httpx.Internal(err)
		}
	}

	// Judge every reading on its own: one bad sample must not block the rest of a batch
	// that the device will otherwise retry forever.
	valid := make([]Reading, 0, len(items))
	seen := make(map[time.Time]bool, len(items))
	for i, in := range items {
		at := in.MeasuredAt.UTC().Truncate(time.Second)
		reason := ""
		switch {
		case at.After(now.Add(s.Cfg.IngestFutureTolerance)):
			reason = ReasonInFuture
		case at.Before(now.Add(-s.Cfg.IngestMaxAge)):
			reason = ReasonTooOld
		case at.Before(acceptFrom):
			reason = ReasonBeforeBinding
		case in.TemperatureC == nil && in.HumidityPct == nil && in.SoilMoisturePct == nil:
			reason = ReasonEmpty
		case outside(in.TemperatureC, -40, 85), outside(in.HumidityPct, 0, 100), outside(in.SoilMoisturePct, 0, 100):
			reason = ReasonOutOfRange
		case seen[at]:
			reason = ReasonDuplicateInBatch
		}
		if reason != "" {
			result.Rejected = append(result.Rejected, Rejection{Index: i, Reason: reason})
			continue
		}
		seen[at] = true
		r := Reading{
			MeasuredAt: at, TemperatureC: in.TemperatureC, HumidityPct: in.HumidityPct, SoilMoisturePct: in.SoilMoisturePct,
		}
		// Optional extras never cause a rejection: an implausible value is simply not kept.
		if in.LightLux != nil && *in.LightLux >= 0 {
			r.LightLux = in.LightLux
		}
		if in.BatteryPct != nil && *in.BatteryPct >= 0 && *in.BatteryPct <= 100 {
			b := int16(*in.BatteryPct)
			r.BatteryPct = &b
		}
		valid = append(valid, r)
	}

	// The same samples can arrive by both paths at once (the app and the device itself).
	// Inserting in time order makes two such transactions take their row locks in the same
	// order, so one waits for the other instead of deadlocking.
	sort.Slice(valid, func(i, j int) bool { return valid[i].MeasuredAt.Before(valid[j].MeasuredAt) })

	status := db.UpdateDeviceReportParams{ID: bound.Device.ID, Now: now}
	if report != nil {
		status.BatteryPct = clampInt16(report.BatteryPct, 0, 100)
		status.RssiDbm = clampInt16(report.RssiDbm, -127, 20)
		if report.FirmwareVersion != nil && *report.FirmwareVersion != "" {
			status.FirmwareVersion = report.FirmwareVersion
		}
		status.ReportedIntervalMin = clampInt16(report.ReportIntervalMin, 1, 1440)
	}
	if status.BatteryPct == nil && len(valid) > 0 {
		status.BatteryPct = valid[len(valid)-1].BatteryPct // the newest sample's
	}

	store := func() error {
		return s.DB.InTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
			accepted := 0
			if len(valid) > 0 {
				inserted, err := insertReadings(ctx, tx, bound.Binding.PlantID, valid, source, now)
				if err != nil {
					return err
				}
				accepted = len(inserted)
				if accepted > 0 {
					var latest time.Time
					for at := range inserted {
						if at.After(latest) {
							latest = at
						}
					}
					if err := q.TouchPlantReading(ctx, db.TouchPlantReadingParams{ID: bound.Binding.PlantID, MeasuredAt: latest}); err != nil {
						return err
					}
				}
			}
			result.Accepted, result.Duplicates = accepted, len(valid)-accepted
			status.NewData = accepted > 0
			return q.UpdateDeviceReport(ctx, status)
		})
	}

	err := store()
	if pg.IsCode(err, pg.CodeCheckViolation) && len(valid) > 0 {
		// No partition for one of the months in this batch yet (a new month, or a clock moved
		// by the developer tools). Create what is missing and try once more.
		from, to := valid[0].MeasuredAt, valid[len(valid)-1].MeasuredAt
		if perr := migrations.EnsurePartitionsBetween(ctx, s.DB.Pool, from, to); perr != nil {
			return nil, httpx.Internal(perr)
		}
		s.Log.Info("created missing reading partitions on demand", "from", from, "to", to)
		err = store()
	}
	if err != nil {
		return nil, httpx.Internal(err)
	}
	return result, nil
}

func outside(v *float64, min, max float64) bool {
	return v != nil && (*v < min || *v > max || *v != *v) // the last test catches NaN
}

func clampInt16(v *int32, min, max int32) *int16 {
	if v == nil || *v < min || *v > max {
		return nil
	}
	out := int16(*v)
	return &out
}

// Latest returns the newest reading of a plant, or nil.
func (s *Service) Latest(ctx context.Context, plantID uuid.UUID) (*Reading, error) {
	return latestReading(ctx, s.DB.Pool, plantID)
}

// Between returns a plant's readings in [from, to], oldest first.
func (s *Service) Between(ctx context.Context, plantID uuid.UUID, from, to time.Time) ([]Reading, error) {
	return readingsBetween(ctx, s.DB.Pool, plantID, from, to)
}

// List returns a page of readings, newest first.
func (s *Service) List(ctx context.Context, plantID uuid.UUID, before, after *time.Time, limit int32) ([]Reading, error) {
	return listReadings(ctx, s.DB.Pool, plantID, before, after, limit)
}

// History ranges.
const (
	Range24h = "24h"
	Range7d  = "7d"
	Range30d = "30d"
)

// History is chart data for one range.
type History struct {
	Range   string
	Unit    string
	TZ      string
	From    time.Time
	To      time.Time
	Buckets []Bucket
	Stats   Bucket
}

// Window returns the bucket unit and the half-open interval [from, to) for a range ending
// "now" in the given location. Boundaries are aligned to whole buckets so that a chart has
// a fixed number of slots: 144 ten-minute bins, 168 hours, 30 calendar days.
func Window(rng string, now time.Time, loc *time.Location) (unit string, from, to time.Time) {
	local := now.In(loc)
	switch rng {
	case Range24h:
		to = now.Truncate(10 * time.Minute).Add(10 * time.Minute)
		return Unit10Min, to.Add(-24 * time.Hour), to
	case Range7d:
		// Start of the next local hour. Built from calendar fields: time.Truncate works on
		// absolute time and would be off by 30 minutes in zones such as Asia/Kolkata.
		to = time.Date(local.Year(), local.Month(), local.Day(), local.Hour()+1, 0, 0, 0, loc)
		return UnitHour, to.Add(-168 * time.Hour).UTC(), to.UTC()
	default:
		// Thirty local calendar days including today; days may be 23 or 25 hours long.
		to = time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, loc)
		from = time.Date(local.Year(), local.Month(), local.Day()-29, 0, 0, 0, 0, loc)
		return UnitDay, from.UTC(), to.UTC()
	}
}

// History aggregates a plant's readings for a chart.
func (s *Service) History(ctx context.Context, plantID uuid.UUID, rng string, loc *time.Location) (*History, error) {
	unit, from, to := Window(rng, s.Clock.Now(), loc)
	buckets, err := historyBuckets(ctx, s.DB.Pool, plantID, unit, loc.String(), from, to)
	if err != nil {
		return nil, httpx.Internal(err)
	}
	stats, err := historyStats(ctx, s.DB.Pool, plantID, from, to)
	if err != nil {
		return nil, httpx.Internal(err)
	}
	if buckets == nil {
		buckets = []Bucket{}
	}
	return &History{Range: rng, Unit: unit, TZ: loc.String(), From: from, To: to, Buckets: buckets, Stats: stats}, nil
}
