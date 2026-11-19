//go:build devtools

package devtools

import (
	"net/http"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// mountDeviceRoutes registers the routes that stand in for real hardware and for the
// factory's device registry.
func (h *handlers) mountDeviceRoutes(route func(pattern string, fn func(w http.ResponseWriter, r *http.Request) error)) {
	route("POST /dev/v1/devices", h.createDevices)
	route("GET /dev/v1/devices", h.listDevices)
	route("POST /dev/v1/devices/{serial}/backdate-binding", h.backdateBinding)
}

// createDevices registers virtual monitors. The claim code and the upload key are returned
// here and nowhere else (the database keeps only their hashes), exactly as a real monitor
// would reveal them only over Bluetooth.
func (h *handlers) createDevices(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Count int    `json:"count"`
		Model string `json:"model"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	if body.Count == 0 {
		body.Count = 1
	}
	if body.Count < 1 || body.Count > 10 {
		return httpx.InvalidField("count", "must be between 1 and 10")
	}
	items := make([]map[string]any, 0, body.Count)
	for i := 0; i < body.Count; i++ {
		reg, err := h.app.Devices.Register(r.Context(), body.Model, true)
		if err != nil {
			return httpx.Internal(err)
		}
		items = append(items, map[string]any{
			"id": reg.Device.ID, "serial": reg.Device.Serial, "ble_name": reg.Device.BleName, "model": reg.Device.Model,
			"claim_code": reg.ClaimCode, "ingest_key": reg.IngestKey,
		})
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *handlers) listDevices(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.t.db.Q().ListDevicesForDev(r.Context())
	if err != nil {
		return httpx.Internal(err)
	}
	items := make([]map[string]any, 0, len(rows))
	for _, d := range rows {
		item := map[string]any{
			"id": d.ID, "serial": d.Serial, "ble_name": d.BleName, "model": d.Model, "bound": d.BoundUserID != nil,
		}
		if d.BoundEmail != nil {
			item["bound_to"] = *d.BoundEmail
		}
		items = append(items, item)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

// backdateBinding moves the start of a device's active binding back by some days, so the
// simulator can upload readings "from the past" through the real upload endpoints (which
// refuse samples older than the binding).
func (h *handlers) backdateBinding(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Days int `json:"days"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	if body.Days < 1 || body.Days > 30 {
		return httpx.InvalidField("days", "must be between 1 and 30")
	}
	dev, err := h.t.db.Q().GetDeviceBySerial(r.Context(), r.PathValue("serial"))
	if pg.NoRows(err) {
		return httpx.NotFound()
	}
	if err != nil {
		return httpx.Internal(err)
	}
	boundAt, err := h.t.db.Q().BackdateBinding(r.Context(), db.BackdateBindingParams{
		DeviceID: dev.ID, BoundAt: h.t.clock.Now().AddDate(0, 0, -body.Days),
	})
	if pg.NoRows(err) {
		return httpx.Err(http.StatusConflict, "device_not_bound")
	}
	if err != nil {
		return httpx.Internal(err)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"serial": dev.Serial, "bound_at": boundAt.Format(time.RFC3339)})
	return nil
}
