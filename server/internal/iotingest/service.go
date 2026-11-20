package iotingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/device"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/display"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/telemetry"
)

// What became of a message.
const (
	ResultStored   = "stored"    // at least one new reading
	ResultNothing  = "nothing"   // valid, but nothing new: all duplicates, refused or without a value
	ResultIgnored  = "ignored"   // a kind that carries no readings (state_sync, event)
	ResultRetry    = "retry"     // the device has no owner yet and the sample is fresh: try again shortly
	ResultNotBound = "not_bound" // the device has no owner and the samples are too old to be kept
)

// Outcome is what Handle did with one message.
type Outcome struct {
	Result     string `json:"result"`
	DeviceID   string `json:"device_id"`
	Kind       string `json:"kind"`
	Accepted   int    `json:"accepted"`
	Duplicates int    `json:"duplicates"`
	Rejected   int    `json:"rejected"`
}

// Done reports whether the message is finished with and can be removed from the queue.
func (o Outcome) Done() bool { return o.Result != ResultRetry }

// Service turns device messages into readings.
type Service struct {
	DB        *pg.DB
	Clock     clock.Clock
	Cfg       *config.Config
	Devices   *device.Service
	Telemetry *telemetry.Service
	// Display learns from every reading message which face the monitor carries and works
	// out what it should show.
	Display *display.Service
	Log     *slog.Logger
}

// Limits returns what messages are checked against right now.
func (s *Service) Limits() Limits {
	return Limits{
		Now:             s.Clock.Now(),
		TopicPrefix:     s.Cfg.IoTTopicPrefix,
		FutureTolerance: s.Cfg.IngestFutureTolerance,
		MaxAge:          s.Cfg.IoTMaxAge,
		BackfillMaxAge:  s.Cfg.IoTBackfillMaxAge,
		MaxRecords:      s.Cfg.IoTBatchMaxRecords,
	}
}

// Handle processes the body of one queue message. An *InvalidError means the message can
// never be accepted; any other error is a fault on this side and worth another try.
func (s *Service) Handle(ctx context.Context, body []byte) (Outcome, error) {
	msg, err := Parse(body, s.Limits())
	if err != nil {
		return Outcome{}, err
	}
	out := Outcome{DeviceID: msg.DeviceID, Kind: string(msg.Kind), Result: ResultIgnored}

	// Every valid message shows that the device exists and is connected. The first one
	// registers it; binding by id needs this contact to be recent (see package device).
	dev, err := s.Devices.Contact(ctx, msg.DeviceID, msg.HardwareVersion)
	if err != nil {
		return out, err
	}
	if len(msg.Records) == 0 {
		return out, nil
	}

	binding, err := s.DB.Q().GetActiveBindingForDevice(ctx, dev.ID)
	if pg.NoRows(err) {
		// Nobody owns the device, so there is no plant the readings could belong to. A
		// sample from the last few minutes is worth keeping for the owner who is binding
		// the device right now (the ingest service accepts it once the binding exists), so
		// the message is left on the queue to come back. Older ones are dropped.
		newest := msg.Records[len(msg.Records)-1].At
		if grace := s.Cfg.DevicePrebindGrace; grace > 0 && s.Clock.Now().Sub(newest) <= grace {
			out.Result = ResultRetry
		} else {
			out.Result = ResultNotBound
		}
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("look up the owner of device %s: %w", msg.DeviceID, err)
	}

	inputs := make([]telemetry.Input, 0, len(msg.Records))
	for _, r := range msg.Records {
		if r.Empty() {
			out.Rejected++ // a sample in which no sensor gave a value
			continue
		}
		inputs = append(inputs, telemetry.Input{
			MeasuredAt: r.At, TemperatureC: r.Temperature, HumidityPct: r.Humidity, SoilMoisturePct: r.SoilMoisture, LightLux: r.Light,
		})
	}
	report := &telemetry.DeviceReport{BatteryPct: msg.Battery, ReportIntervalMin: msg.ReportIntervalMin()}
	if msg.SoftwareVersion != "" {
		report.FirmwareVersion = &msg.SoftwareVersion
	}
	res, err := s.Telemetry.IngestForDevice(ctx, &httpx.DevicePrincipal{DeviceID: dev.ID, Serial: dev.Serial}, inputs, report)
	if err != nil {
		if ae := httpx.AsAPIError(err); ae.Code == device.CodeNotBound {
			out.Result = ResultNotBound // unbound between the look-up above and the insert
			return out, nil
		}
		return out, fmt.Errorf("store readings of device %s (binding %s): %w", msg.DeviceID, binding.ID, err)
	}
	out.Accepted, out.Duplicates = res.Accepted, res.Duplicates
	out.Rejected += len(res.Rejected)
	out.Result = ResultNothing
	if res.Accepted > 0 {
		out.Result = ResultStored
	}

	// Now that the samples are stored: which face the monitor carries, and what it should
	// show. A failure here leaves the message on the queue; handling it again stores nothing
	// twice and ends up here again.
	if s.Display != nil {
		if err := s.Display.Observe(ctx, display.Observation{
			DeviceID: dev.ID, At: msg.SentAt, FaceID: msg.FaceID, PowerMode: msg.PowerMode,
			Usable: res.Accepted+res.Duplicates > 0,
		}); err != nil {
			return out, fmt.Errorf("work out the face of device %s: %w", msg.DeviceID, err)
		}
	}
	return out, nil
}

// Handler adapts Handle for a Worker.
func (s *Service) Handler() Handler {
	return func(ctx context.Context, body []byte) (bool, []any, error) {
		out, err := s.Handle(ctx, body)
		return out.Done(), []any{"device", out.DeviceID, "kind", out.Kind, "result", out.Result,
			"accepted", out.Accepted, "duplicates", out.Duplicates, "rejected", out.Rejected}, err
	}
}

// AckHandler lets a Worker feed the queue of display acknowledgements to package display.
func AckHandler(d *display.Service) Handler {
	return func(ctx context.Context, body []byte) (bool, []any, error) {
		out, err := d.HandleAck(ctx, body)
		var bad *display.InvalidError
		if errors.As(err, &bad) {
			err = &InvalidError{Reason: bad.Reason}
		}
		return out.Done(), []any{"device", out.DeviceID, "revision", out.Revision, "status", out.Status, "result", out.Result}, err
	}
}
