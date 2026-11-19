package telemetry

import (
	"context"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/account"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/plant"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/quota"
)

// Handler serves the reading endpoints.
type Handler struct {
	Svc    *Service
	Plants *plant.Service
}

func inputs(body *apigen.ReadingsUpload) ([]Input, *DeviceReport) {
	items := make([]Input, 0, len(body.Readings))
	for _, r := range body.Readings {
		items = append(items, Input{
			MeasuredAt:      r.MeasuredAt,
			TemperatureC:    r.TemperatureC,
			HumidityPct:     r.HumidityPct,
			SoilMoisturePct: r.SoilMoisturePct,
			LightLux:        r.LightLux,
			BatteryPct:      r.BatteryPct,
		})
	}
	if body.Device == nil {
		return items, nil
	}
	return items, &DeviceReport{
		BatteryPct:        body.Device.BatteryPct,
		RssiDbm:           body.Device.RssiDbm,
		FirmwareVersion:   body.Device.FirmwareVersion,
		ReportIntervalMin: body.Device.ReportIntervalMin,
	}
}

func resultToAPI(res *Result) apigen.ReadingsUploadResult {
	rejected := make([]apigen.RejectedReading, 0, len(res.Rejected))
	for _, r := range res.Rejected {
		rejected = append(rejected, apigen.RejectedReading{Index: int32(r.Index), Reason: r.Reason})
	}
	return apigen.ReadingsUploadResult{
		Accepted:   int32(res.Accepted),
		Duplicates: int32(res.Duplicates),
		Rejected:   rejected,
		Desired:    apigen.DesiredDeviceConfig{ReportIntervalMin: int32(res.DesiredIntervalMin)},
		ServerTime: res.ServerTime,
	}
}

// UploadReadings implements POST /devices/{device_id}/readings (the app as gateway).
func (h *Handler) UploadReadings(ctx context.Context, req apigen.UploadReadingsRequestObject) (apigen.UploadReadingsResponseObject, error) {
	items, report := inputs(req.Body)
	res, err := h.Svc.IngestForUser(ctx, httpx.User(ctx).UserID, req.DeviceId, items, report)
	if err != nil {
		return nil, err
	}
	return apigen.UploadReadings200JSONResponse(resultToAPI(res)), nil
}

// IngestDeviceReadings implements POST /ingest/devices/{serial}/readings (the device itself).
func (h *Handler) IngestDeviceReadings(ctx context.Context, req apigen.IngestDeviceReadingsRequestObject) (apigen.IngestDeviceReadingsResponseObject, error) {
	dev := httpx.Info(ctx).Device()
	if dev == nil { // unreachable: the operation declares deviceKey security
		return nil, httpx.Unauthorized()
	}
	items, report := inputs(req.Body)
	res, err := h.Svc.IngestForDevice(ctx, dev, items, report)
	if err != nil {
		return nil, err
	}
	return apigen.IngestDeviceReadings200JSONResponse(resultToAPI(res)), nil
}

// ReadingToAPI converts a stored reading to its wire form.
func ReadingToAPI(r Reading) apigen.Reading {
	out := apigen.Reading{
		MeasuredAt:      r.MeasuredAt,
		TemperatureC:    r.TemperatureC,
		HumidityPct:     r.HumidityPct,
		SoilMoisturePct: r.SoilMoisturePct,
		LightLux:        r.LightLux,
	}
	if r.BatteryPct != nil {
		v := int32(*r.BatteryPct)
		out.BatteryPct = &v
	}
	return out
}

// GetPlantHistory implements GET /plants/{plant_id}/history.
func (h *Handler) GetPlantHistory(ctx context.Context, req apigen.GetPlantHistoryRequestObject) (apigen.GetPlantHistoryResponseObject, error) {
	user := httpx.User(ctx)
	if _, err := h.Plants.Get(ctx, user.UserID, req.PlantId); err != nil {
		return nil, err
	}
	loc := quota.Location(user.Timezone)
	if req.Params.Tz != nil {
		if !account.ValidTimezone(*req.Params.Tz) {
			return nil, httpx.Invalid(httpx.Field{In: "query", Field: "tz", Message: "is not an IANA time zone name"})
		}
		loc, _ = time.LoadLocation(*req.Params.Tz)
	}
	hist, err := h.Svc.History(ctx, req.PlantId, string(req.Params.Range), loc)
	if err != nil {
		return nil, err
	}

	out := apigen.History{
		Range: hist.Range, Unit: hist.Unit, Tz: hist.TZ, From: hist.From, To: hist.To,
		Buckets: make([]apigen.HistoryBucket, 0, len(hist.Buckets)),
		Stats: apigen.HistoryStats{
			Samples:        hist.Stats.Samples,
			TemperatureAvg: hist.Stats.Temperature.Avg, TemperatureMin: hist.Stats.Temperature.Min, TemperatureMax: hist.Stats.Temperature.Max,
			HumidityAvg: hist.Stats.Humidity.Avg, HumidityMin: hist.Stats.Humidity.Min, HumidityMax: hist.Stats.Humidity.Max,
			SoilMoistureAvg: hist.Stats.SoilMoisture.Avg, SoilMoistureMin: hist.Stats.SoilMoisture.Min, SoilMoistureMax: hist.Stats.SoilMoisture.Max,
		},
	}
	for _, b := range hist.Buckets {
		out.Buckets = append(out.Buckets, apigen.HistoryBucket{
			Start: b.Start, Samples: b.Samples,
			TemperatureAvg: b.Temperature.Avg, TemperatureMin: b.Temperature.Min, TemperatureMax: b.Temperature.Max,
			HumidityAvg: b.Humidity.Avg, HumidityMin: b.Humidity.Min, HumidityMax: b.Humidity.Max,
			SoilMoistureAvg: b.SoilMoisture.Avg, SoilMoistureMin: b.SoilMoisture.Min, SoilMoistureMax: b.SoilMoisture.Max,
		})
	}
	return apigen.GetPlantHistory200JSONResponse(out), nil
}

type readingCursor struct {
	Before time.Time `json:"b"`
}

// ListPlantReadings implements GET /plants/{plant_id}/readings.
func (h *Handler) ListPlantReadings(ctx context.Context, req apigen.ListPlantReadingsRequestObject) (apigen.ListPlantReadingsResponseObject, error) {
	if _, err := h.Plants.Get(ctx, httpx.User(ctx).UserID, req.PlantId); err != nil {
		return nil, err
	}
	limit := httpx.PageLimit(req.Params.Limit, 20, 100)
	var before *time.Time
	if req.Params.Cursor != nil {
		var c readingCursor
		if err := httpx.DecodeCursor(*req.Params.Cursor, &c); err != nil {
			return nil, err
		}
		before = &c.Before
	}
	rows, err := h.Svc.List(ctx, req.PlantId, before, req.Params.After, limit+1)
	if err != nil {
		return nil, httpx.Internal(err)
	}
	page := apigen.ReadingPage{Items: make([]apigen.Reading, 0, len(rows))}
	if int32(len(rows)) > limit {
		rows = rows[:limit]
		next := httpx.EncodeCursor(readingCursor{Before: rows[len(rows)-1].MeasuredAt})
		page.NextCursor = &next
	}
	for _, r := range rows {
		page.Items = append(page.Items, ReadingToAPI(r))
	}
	return apigen.ListPlantReadings200JSONResponse(page), nil
}
