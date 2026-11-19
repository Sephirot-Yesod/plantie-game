// Package home assembles the Monitor tab in one call (PRD FR-2), so a cold start needs a
// single round trip: binding state, device, plant, latest reading, emoji status, gauges,
// diagnosis allowance, the latest report, membership and points.
package home

import (
	"context"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/account"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/assess"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/device"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/diagnosis"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/entitlement"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/i18n"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/mood"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/plant"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/points"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/quota"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/telemetry"
)

// Binding states (PRD section 6.1, as far as the server sees them).
const (
	StateUnbound = "unbound"
	StateBound   = "bound"
)

// unboundRefresh is how often an app without a device should look again.
const unboundRefreshSeconds = 300

// Handler serves GET /home.
type Handler struct {
	DB        *pg.DB
	Clock     clock.Clock
	Cfg       *config.Config
	Catalog   *i18n.Catalog
	Devices   *device.Service
	Plants    *plant.Service
	Telemetry *telemetry.Service
	Diagnoses *diagnosis.Service
}

// GetHome implements GET /home.
func (h *Handler) GetHome(ctx context.Context, _ apigen.GetHomeRequestObject) (apigen.GetHomeResponseObject, error) {
	user := httpx.User(ctx)
	now := h.Clock.Now()
	locale := httpx.Locale(ctx)
	loc := quota.Location(user.Timezone)
	q := h.DB.Q()

	membership, err := entitlement.Current(ctx, q, user.UserID, now)
	if err != nil {
		return nil, httpx.Internal(err)
	}
	balance, err := points.Balance(ctx, q, user.UserID)
	if err != nil {
		return nil, httpx.Internal(err)
	}
	allowance, err := quota.Get(ctx, q, user.UserID, h.Cfg.FreeDiagnosesPerMonth, membership.IsVIP, now, loc)
	if err != nil {
		return nil, httpx.Internal(err)
	}

	out := apigen.Home{
		BindingState:   StateUnbound,
		Metrics:        []apigen.MetricStatus{},
		DiagnosisQuota: account.QuotaToAPI(allowance),
		Membership:     account.MembershipToAPI(membership),
		PointsBalance:  balance,
		RefreshAfterS:  unboundRefreshSeconds,
		ServerTime:     now,
	}

	bound, err := h.Devices.List(ctx, user.UserID)
	if err != nil {
		return nil, err
	}
	if len(bound) == 0 {
		// The Monitor tab shows onboarding (PRD section 3).
		return apigen.GetHome200JSONResponse(out), nil
	}
	// One device per account in this release; with more, this is the first one bound.
	b := bound[0]

	p, err := q.GetPlantForUser(ctx, db.GetPlantForUserParams{ID: b.Binding.PlantID, UserID: user.UserID})
	if err != nil {
		return nil, httpx.Internal(err)
	}
	species, err := h.Plants.Species(ctx, q, p.SpeciesKey)
	if err != nil {
		return nil, httpx.Internal(err)
	}
	bands := plant.Bands(species)
	latest, err := h.Telemetry.Latest(ctx, p.ID)
	if err != nil {
		return nil, httpx.Internal(err)
	}

	out.BindingState = StateBound
	dev := h.Devices.ToAPI(b)
	out.Device = &dev
	pl := h.Plants.ToAPI(p, &b.Device.ID, locale, loc)
	out.Plant = &pl
	// Poll at the device's reporting frequency while in the foreground (PRD FR-2).
	out.RefreshAfterS = int32(b.Binding.ReportIntervalMin) * 60

	var reading *mood.Reading
	if latest != nil {
		r := telemetry.ReadingToAPI(*latest)
		out.LatestReading = &r
		reading = &mood.Reading{Temperature: latest.TemperatureC, Humidity: latest.HumidityPct, SoilMoisture: latest.SoilMoisturePct}
		// The humidity range shown next to the gauge is the one this reading is judged by.
		bands = bands.At(latest.TemperatureC)
	}
	status := mood.Evaluate(reading, dev.Online, bands, now.In(loc).Hour())
	out.Mood = &apigen.Mood{
		Code:     status.Code,
		Emoji:    mood.Emoji(status.Code),
		State:    status.State,
		Severity: status.Severity,
		Title:    h.Catalog.Text(locale, status.TitleKey, nil),
	}
	for _, m := range status.Metrics {
		out.Metrics = append(out.Metrics, h.metric(m, bands, locale))
	}

	if d, err := q.LatestDiagnosisForPlant(ctx, p.ID); err == nil {
		summary := h.Diagnoses.Summary(d, diagnosis.Reader{Locale: locale})
		out.LatestDiagnosis = &summary
	} else if !pg.NoRows(err) {
		return nil, httpx.Internal(err)
	}
	return apigen.GetHome200JSONResponse(out), nil
}

// metric converts one gauge to its wire form: value, level and a label in the reader's
// language ("Good", "Dry · water soon", ...).
func (h *Handler) metric(m mood.Metric, bands assess.Bands, locale string) apigen.MetricStatus {
	unit := "percent"
	if m.Key == assess.Temperature {
		unit = "celsius"
	}
	out := apigen.MetricStatus{
		Key:   m.Key,
		Name:  h.Catalog.Text(locale, "srv.metric."+m.Key+".name", nil),
		Unit:  unit,
		Value: m.Value,
		Range: plant.BandToAPI(bands.For(m.Key)),
	}
	if m.Value == nil {
		out.Level = "no_data"
		out.Label = h.Catalog.Text(locale, "srv.metric.no_data", nil)
	} else {
		out.Level = string(m.Level)
		out.Label = h.Catalog.Text(locale, "srv.metric."+m.Key+"."+string(m.Level), nil)
	}
	return out
}
