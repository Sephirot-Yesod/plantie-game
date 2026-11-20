package device

import (
	"context"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/mood"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/plant"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/quota"
)

// Handler serves the device endpoints.
type Handler struct {
	Svc    *Service
	Plants *plant.Service
}

// ToAPI converts a bound device to its wire form.
func (s *Service) ToAPI(b Bound) apigen.Device {
	d := b.Device
	out := apigen.Device{
		Id:                      d.ID,
		Serial:                  d.Serial,
		Name:                    b.Binding.Name,
		Model:                   d.Model,
		BleName:                 d.BleName,
		FirmwareVersion:         d.FirmwareVersion,
		FirmwareUpdateAvailable: false,
		Signal:                  signalLevel(d.RssiDbm),
		Online:                  s.Online(b, s.Clock.Now()),
		ReportIntervalMin:       int32(b.Binding.ReportIntervalMin),
		BoundAt:                 b.Binding.BoundAt,
		PlantId:                 b.Binding.PlantID,
	}
	if d.BatteryPct != nil {
		v := int32(*d.BatteryPct)
		out.BatteryPct = &v
	}
	if d.RssiDbm != nil {
		v := int32(*d.RssiDbm)
		out.RssiDbm = &v
	}
	if d.ReportedIntervalMin != nil {
		v := int32(*d.ReportedIntervalMin)
		out.ReportedIntervalMin = &v
	}
	out.LastSeenAt = d.LastSeenAt
	if f := b.Display; f != nil {
		out.Display = &apigen.DeviceDisplay{
			FaceId: f.FaceID, Epoch: f.Epoch, Revision: f.Revision, Code: f.Emoji, Emoji: mood.Emoji(f.Emoji),
			BleCommand: mood.FaceFile(f.Emoji), PowerMode: f.PowerMode, UpdatedAt: f.UpdatedAt,
		}
	}
	return out
}

// signalLevel turns a Bluetooth RSSI into the three levels the app shows.
func signalLevel(rssi *int16) string {
	switch {
	case rssi == nil:
		return "unknown"
	case *rssi >= -65:
		return "strong"
	case *rssi >= -80:
		return "medium"
	default:
		return "weak"
	}
}

// ListDevices implements GET /devices.
func (h *Handler) ListDevices(ctx context.Context, _ apigen.ListDevicesRequestObject) (apigen.ListDevicesResponseObject, error) {
	bound, err := h.Svc.List(ctx, httpx.User(ctx).UserID)
	if err != nil {
		return nil, err
	}
	items := make([]apigen.Device, 0, len(bound))
	for _, b := range bound {
		items = append(items, h.Svc.ToAPI(b))
	}
	return apigen.ListDevices200JSONResponse{Items: items}, nil
}

// GetDevice implements GET /devices/{device_id}.
func (h *Handler) GetDevice(ctx context.Context, req apigen.GetDeviceRequestObject) (apigen.GetDeviceResponseObject, error) {
	b, err := h.Svc.Get(ctx, httpx.User(ctx).UserID, req.DeviceId)
	if err != nil {
		return nil, err
	}
	return apigen.GetDevice200JSONResponse(h.Svc.ToAPI(b)), nil
}

// BindDevice implements POST /devices.
func (h *Handler) BindDevice(ctx context.Context, req apigen.BindDeviceRequestObject) (apigen.BindDeviceResponseObject, error) {
	user := httpx.User(ctx)
	claim := ""
	if req.Body.ClaimCode != nil {
		claim = *req.Body.ClaimCode
	}
	res, err := h.Svc.Bind(ctx, user, req.Body.Serial, claim)
	if err != nil {
		return nil, err
	}
	return apigen.BindDevice200JSONResponse{
		Device:        h.Svc.ToAPI(res.Bound),
		Plant:         h.Plants.ToAPI(res.Plant, &res.Bound.Device.ID, httpx.Locale(ctx), quota.Location(user.Timezone)),
		AlreadyBound:  res.AlreadyBound,
		PointsAwarded: res.PointsAwarded,
		PointsBalance: res.PointsBalance,
	}, nil
}

// UpdateDevice implements PATCH /devices/{device_id}.
func (h *Handler) UpdateDevice(ctx context.Context, req apigen.UpdateDeviceRequestObject) (apigen.UpdateDeviceResponseObject, error) {
	var interval *int32
	if req.Body.ReportIntervalMin != nil {
		v := int32(*req.Body.ReportIntervalMin)
		interval = &v
	}
	b, err := h.Svc.Update(ctx, httpx.User(ctx).UserID, req.DeviceId, req.Body.Name, interval)
	if err != nil {
		return nil, err
	}
	return apigen.UpdateDevice200JSONResponse(h.Svc.ToAPI(b)), nil
}

// UnbindDevice implements DELETE /devices/{device_id}.
func (h *Handler) UnbindDevice(ctx context.Context, req apigen.UnbindDeviceRequestObject) (apigen.UnbindDeviceResponseObject, error) {
	if err := h.Svc.Unbind(ctx, httpx.User(ctx).UserID, req.DeviceId); err != nil {
		return nil, err
	}
	return apigen.UnbindDevice204Response{}, nil
}
