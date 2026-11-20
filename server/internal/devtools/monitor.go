//go:build devtools

package devtools

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/display"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// The monitor's side of what the server sends. With IOT_LINK=simulated the server talks to
// a stand-in for AWS IoT (package iotsim); these routes let the simulator be the monitor
// behind it: read what arrived, acknowledge it, and answer through the shadow.

func (h *handlers) mountMonitorRoutes(route func(pattern string, fn func(w http.ResponseWriter, r *http.Request) error)) {
	route("GET /dev/v1/iot/monitors/{serial}", h.monitorState)
	route("POST /dev/v1/iot/display-ack", h.displayAck)
	route("POST /dev/v1/iot/monitors/{serial}/shadow", h.reportShadow)
}

// monitorState is everything a monitor could know and everything the server keeps about
// reaching it: the display messages published to it (after=<seq> for the newer ones), its
// display shadow, and where the delivery and the shadow stand.
func (h *handlers) monitorState(w http.ResponseWriter, r *http.Request) error {
	serial := r.PathValue("serial")
	after, _ := strconv.Atoi(r.URL.Query().Get("after"))
	cfg := h.t.cfg
	// With the stand-in there is no network between server and monitor, so nothing is gained
	// by waiting for the background senders: do now what is due. It also keeps a hosted test
	// environment working where the process only gets CPU while it handles a request.
	if cfg.IoTLink == config.IoTLinkSimulated {
		if _, err := h.app.Display.DeliverDue(r.Context(), 20); err != nil {
			return httpx.Internal(err)
		}
		if _, err := h.app.Display.SyncShadows(r.Context(), 20); err != nil {
			return httpx.Internal(err)
		}
	}
	messages, err := h.t.cloud.Published(r.Context(), display.DisplayTopic(cfg.IoTTopicPrefix, serial), after)
	if err != nil {
		return httpx.Internal(err)
	}
	out := map[string]any{
		"serial":      serial,
		"link":        cfg.IoTLink,
		"topic":       display.DisplayTopic(cfg.IoTTopicPrefix, serial),
		"ack_topic":   display.AckTopic(cfg.IoTTopicPrefix, serial),
		"shadow_name": cfg.DisplayShadowName(),
		"publisher":   cfg.DisplayPublisherEnabled && h.app.Display.Link != nil,
		"shadows":     cfg.DisplayShadowFor(serial) && h.app.Display.Link != nil,
		"messages":    messages,
	}
	doc, err := h.t.cloud.Shadow(r.Context(), serial, cfg.DisplayShadowName())
	switch {
	case err == nil:
		out["shadow"] = map[string]any{"version": doc.Version, "desired": doc.Desired, "reported": doc.Reported}
	case !errors.Is(err, display.ErrNoShadow):
		return httpx.Internal(err)
	}

	q := h.t.db.Q()
	dev, err := q.GetDeviceBySerial(r.Context(), serial)
	if pg.NoRows(err) {
		httpx.JSON(w, http.StatusOK, out)
		return nil
	}
	if err != nil {
		return httpx.Internal(err)
	}
	if face, err := q.GetDeviceFace(r.Context(), dev.ID); err == nil {
		out["face"] = map[string]any{"face_id": face.FaceID, "epoch": face.Epoch, "power_mode": face.PowerMode, "reported_at": face.ReportedAt}
	} else if !pg.NoRows(err) {
		return httpx.Internal(err)
	}
	if d, err := q.GetDisplayDelivery(r.Context(), dev.ID); err == nil {
		out["delivery"] = map[string]any{
			"status": d.Status, "attempts": d.Attempts, "generation": d.Generation, "revision": d.SentRevision,
			"published_at": d.PublishedAt, "acked_at": d.AckedAt, "ack_status": d.AckStatus, "next_attempt_at": d.NextAttemptAt,
			"last_error": d.LastError,
		}
	} else if !pg.NoRows(err) {
		return httpx.Internal(err)
	}
	if s, err := q.GetDisplayShadow(r.Context(), dev.ID); err == nil {
		out["shadow_sync"] = map[string]any{
			"status": s.Status, "revision": s.Revision, "published_at": s.PublishedAt, "confirmed_at": s.ConfirmedAt,
			"next_attempt_at": s.NextAttemptAt, "last_error": s.LastError, "device_result": s.DeviceResult,
		}
	} else if !pg.NoRows(err) {
		return httpx.Internal(err)
	}
	httpx.JSON(w, http.StatusOK, out)
	return nil
}

// displayAck stands in for the second IoT rule and its queue: the body is what a monitor
// publishes on <prefix>/display/ack/<device id> after a display message. It reaches the
// same code that reads the real queue, with the fields the rule adds.
func (h *handlers) displayAck(w http.ResponseWriter, r *http.Request) error {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return httpx.Err(http.StatusBadRequest, httpx.CodeMalformedRequest)
	}
	var payload map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil || payload == nil {
		return httpx.Err(http.StatusBadRequest, httpx.CodeMalformedRequest)
	}
	id, _ := payload["id"].(string)
	payload["topic_device_id"], payload["mqtt_client_id"] = id, id
	payload["mqtt_topic"] = display.AckTopic(h.t.cfg.IoTTopicPrefix, id)
	body, err := json.Marshal(payload)
	if err != nil {
		return httpx.Internal(err)
	}
	out, err := h.app.Display.HandleAck(r.Context(), body)
	var bad *display.InvalidError
	switch {
	case errors.As(err, &bad):
		// What the queue worker would log and leave to the dead-letter queue.
		httpx.JSON(w, http.StatusOK, map[string]any{"result": "invalid", "reason": err.Error()})
		return nil
	case err != nil:
		return httpx.Internal(err)
	}
	httpx.JSON(w, http.StatusOK, out)
	return nil
}

// reportShadow is the monitor writing to the reported part of its display shadow, as it
// does over MQTT after it read the document: {"reported": {"display": …, "apply_result": …}}.
func (h *handlers) reportShadow(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Reported map[string]any `json:"reported"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	if body.Reported == nil {
		return httpx.InvalidField("reported", "is required")
	}
	if err := h.t.cloud.Report(r.Context(), r.PathValue("serial"), h.t.cfg.DisplayShadowName(), body.Reported); err != nil {
		return httpx.Internal(err)
	}
	return h.monitorState(w, r)
}
