//go:build devtools

// Package devtools holds the developer endpoints behind /dev/v1: a movable clock, the
// codes that were "sent", virtual devices, membership grants and on-demand sweeps. They
// let the web simulator and the end-to-end tests walk every flow without an iPhone, real
// hardware or waiting for real time to pass.
//
// Three independent barriers keep them out of production:
//   - this file is compiled only with `-tags devtools`; a release build has stubs instead;
//   - DEV_TOOLS_ENABLED must be true, and the configuration refuses that in production;
//   - every call needs the X-Dev-Token header.
package devtools

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/display"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/entitlement"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/iotsim"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/notify"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/scheduler"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/server"
	"github.com/Sephirot-Yesod/plantie-game/server/migrations"
)

// Compiled reports whether this binary contains the developer tools.
const Compiled = true

// HeaderToken carries DEV_TOOLS_TOKEN.
const HeaderToken = "X-Dev-Token"

// Tools is the developer-tools state. A nil *Tools means "off"; its methods are nil-safe.
type Tools struct {
	cfg *config.Config
	db  *pg.DB
	log *slog.Logger
	// All three are kept in the database, so that they are the same for every process of
	// a hosted server (shared.go).
	clock  *sharedClock
	outbox *outbox
	// cloud stands in for AWS IoT's data endpoint when IOT_LINK=simulated: what the server
	// sends to a monitor ends up here, and the simulator plays the monitor.
	cloud *iotsim.Cloud
}

// Setup returns the tools when they are enabled, or nil when they are not.
func Setup(ctx context.Context, cfg *config.Config, database *pg.DB, log *slog.Logger) (*Tools, error) {
	if !cfg.DevToolsEnabled {
		return nil, nil
	}
	if cfg.IsProduction() { // config.Validate already refuses this; never rely on one check
		return nil, fmt.Errorf("developer tools cannot be enabled in production")
	}
	t := &Tools{
		cfg: cfg, db: database, log: log,
		clock:  &sharedClock{Offset: clock.NewOffset(0), store: shared{db: database}},
		outbox: &outbox{store: shared{db: database}},
		cloud:  iotsim.NewWithStore(shared{db: database, prefix: prefixCloud}),
	}
	// The clock offset survives restarts: rows written "in the future" would otherwise
	// confuse the next run.
	if err := t.clock.load(ctx); err != nil {
		return nil, err
	}
	log.Warn("DEVELOPER TOOLS ARE ENABLED: /dev/v1 can read sign-in codes and move the clock",
		"environment", cfg.Environment, "clock_offset", t.clock.Get().String())
	return t, nil
}

// Clock returns the clock the server should use.
func (t *Tools) Clock() clock.Clock {
	if t == nil {
		return clock.System{}
	}
	return t.clock
}

// Link returns the stand-in for AWS IoT's data endpoint, or nil when the tools are off.
func (t *Tools) Link() display.Link {
	if t == nil {
		return nil // a nil interface, not a typed nil pointer
	}
	return t.cloud
}

// WrapNotifier makes outgoing codes readable through GET /dev/v1/outbox.
func (t *Tools) WrapNotifier(n notify.Notifier) notify.Notifier {
	if t == nil {
		return n
	}
	t.outbox.next = n
	return t.outbox
}

// Mount registers the /dev/v1 routes on the application's router.
func (t *Tools) Mount(app *server.App, runner *scheduler.Runner) {
	if t == nil {
		return
	}
	h := &handlers{t: t, app: app, runner: runner}
	// Another process may have moved the clock: look before handling a request.
	inner := app.Handler
	app.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.clock.sync(r.Context())
		inner.ServeHTTP(w, r)
	})
	route := func(pattern string, fn func(w http.ResponseWriter, r *http.Request) error) {
		app.Mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			token := r.Header.Get(HeaderToken)
			if subtle.ConstantTimeCompare([]byte(token), []byte(t.cfg.DevToolsToken)) != 1 {
				app.Responder.Error(w, r, httpx.Unauthorized())
				return
			}
			if err := fn(w, r); err != nil {
				app.Responder.Error(w, r, err)
			}
		})
	}
	route("GET /dev/v1/state", h.state)
	route("POST /dev/v1/clock/advance", h.advanceClock)
	route("POST /dev/v1/reset", h.reset)
	route("GET /dev/v1/outbox", h.outbox)
	route("GET /dev/v1/users", h.findUser)
	route("POST /dev/v1/entitlements", h.grantVIP)
	route("DELETE /dev/v1/entitlements", h.revokeVIP)
	route("POST /dev/v1/sweeps/{name}/run", h.runSweep)
	route("PUT /dev/v1/i18n/{locale}/{key}", h.putMessage)
	route("DELETE /dev/v1/i18n/{locale}/{key}", h.deleteMessage)
	h.mountDeviceRoutes(route)
	h.mountMonitorRoutes(route)
}

type handlers struct {
	t      *Tools
	app    *server.App
	runner *scheduler.Runner
}

func decode(r *http.Request, v any) error {
	if r.Body == nil || r.Body == http.NoBody {
		return nil
	}
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		return httpx.Err(http.StatusBadRequest, httpx.CodeMalformedRequest).Because(err)
	}
	return nil
}

func (h *handlers) state(w http.ResponseWriter, _ *http.Request) error {
	now := h.t.clock.Now()
	httpx.JSON(w, http.StatusOK, map[string]any{
		"server_time":           now.Format(time.RFC3339),
		"real_time":             clock.System{}.Now().Format(time.RFC3339),
		"clock_offset_seconds":  int64(h.t.clock.Get().Seconds()),
		"environment":           h.t.cfg.Environment,
		"scheduler_enabled":     h.t.cfg.SchedulerEnabled,
		"sweeps":                h.runner.Names(),
		"free_diagnoses":        h.t.cfg.FreeDiagnosesPerMonth,
		"offline_after_s":       int(h.t.cfg.DeviceOfflineAfter.Seconds()),
		"unbind_retention_days": h.t.cfg.UnbindRetentionDays,
		"deletion_grace_days":   h.t.cfg.AccountDeletionGraceDays,
	})
	return nil
}

// advanceClock moves business time forward. It never goes back: rows written at a later
// time would then be "in the future". POST /dev/v1/reset is the way back.
func (h *handlers) advanceClock(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Seconds int64 `json:"seconds"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	if body.Seconds <= 0 || body.Seconds > 5*366*24*3600 {
		return httpx.InvalidField("seconds", "must be between 1 and five years")
	}
	// Added to what is stored, not to what this process believes: two processes moving the
	// clock at once must not move it back.
	if err := h.t.clock.change(r.Context(), func(seconds int64) int64 { return seconds + body.Seconds }); err != nil {
		return httpx.Internal(err)
	}
	// Readings need a partition for the month the clock is now in.
	if err := migrations.EnsurePartitions(r.Context(), h.t.db.Pool, h.t.clock.Now()); err != nil {
		return httpx.Internal(err)
	}
	return h.state(w, r)
}

// reset empties everything users created and puts the clock back. Translations and plant
// species stay.
func (h *handlers) reset(w http.ResponseWriter, r *http.Request) error {
	if h.t.cfg.Environment != config.EnvLocal && h.t.cfg.Environment != config.EnvTest {
		return httpx.Forbidden()
	}
	const stmt = `TRUNCATE users, installations, auth_otps, rate_limits, devices, events, reward_claims CASCADE`
	if _, err := h.t.db.Pool.Exec(r.Context(), stmt); err != nil {
		return httpx.Internal(err)
	}
	if err := h.t.clock.change(r.Context(), func(int64) int64 { return 0 }); err != nil {
		return httpx.Internal(err)
	}
	if err := h.t.cloud.Reset(r.Context()); err != nil {
		return httpx.Internal(err)
	}
	// Only the recorded messages: the prefix is the whole key.
	if err := (shared{db: h.t.db, prefix: settingOutbox}).Clear(r.Context()); err != nil {
		return httpx.Internal(err)
	}
	return h.state(w, r)
}

func (h *handlers) outbox(w http.ResponseWriter, r *http.Request) error {
	to := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("to")))
	items := []map[string]any{}
	sent, err := h.t.outbox.all(r.Context(), to)
	if err != nil {
		return httpx.Internal(err)
	}
	for _, m := range sent {
		items = append(items, map[string]any{
			"channel": m.Channel, "to": m.To, "subject": m.Subject, "body": m.Body, "code": m.Code,
			"sent_at": m.At.Format(time.RFC3339),
		})
		if len(items) == 20 {
			break
		}
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

// lookupUser finds an account by id (user_id) or by e-mail / phone (identifier).
func (h *handlers) lookupUser(ctx context.Context, r *http.Request, userID, identifier string) (db.User, error) {
	if userID == "" {
		userID = r.URL.Query().Get("user_id")
	}
	if identifier == "" {
		identifier = r.URL.Query().Get("identifier")
	}
	if userID != "" {
		id, err := uuid.Parse(userID)
		if err != nil {
			return db.User{}, httpx.InvalidField("user_id", "is not a UUID")
		}
		user, err := h.t.db.Q().GetUser(ctx, id)
		if pg.NoRows(err) {
			return db.User{}, httpx.NotFound()
		}
		return user, err
	}
	identifier = strings.ToLower(strings.TrimSpace(identifier))
	if identifier == "" {
		return db.User{}, httpx.InvalidField("identifier", "give user_id or identifier")
	}
	var user db.User
	err := h.t.db.Pool.QueryRow(ctx, `SELECT id FROM users WHERE email = $1 OR phone = $1`, identifier).Scan(&user.ID)
	if pg.NoRows(err) {
		return db.User{}, httpx.NotFound()
	}
	if err != nil {
		return db.User{}, err
	}
	return h.t.db.Q().GetUser(ctx, user.ID)
}

func (h *handlers) findUser(w http.ResponseWriter, r *http.Request) error {
	user, err := h.lookupUser(r.Context(), r, "", "")
	if err != nil {
		return err
	}
	status, err := entitlement.Current(r.Context(), h.t.db.Q(), user.ID, h.t.clock.Now())
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, map[string]any{
		"id": user.ID, "email": user.Email, "phone": user.Phone, "status": user.Status,
		"language": user.Language, "timezone": user.Timezone, "is_vip": status.IsVIP,
		"created_at": user.CreatedAt.Format(time.RFC3339),
	})
	return nil
}

// grantVIP stands in for a purchase until the Apple subscription milestone.
func (h *handlers) grantVIP(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		UserID     string `json:"user_id"`
		Identifier string `json:"identifier"`
		Days       int    `json:"days"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	if body.Days <= 0 {
		body.Days = 30
	}
	user, err := h.lookupUser(r.Context(), r, body.UserID, body.Identifier)
	if err != nil {
		return err
	}
	now := h.t.clock.Now()
	ends := now.AddDate(0, 0, body.Days)
	row, err := entitlement.Grant(r.Context(), h.t.db.Q(), user.ID, entitlement.SourceDev, "dev:"+user.ID.String(), now, &ends, now)
	if err != nil {
		return httpx.Internal(err)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"user_id": user.ID, "is_vip": true, "vip_until": row.EndsAt.Format(time.RFC3339)})
	return nil
}

func (h *handlers) revokeVIP(w http.ResponseWriter, r *http.Request) error {
	user, err := h.lookupUser(r.Context(), r, "", "")
	if err != nil {
		return err
	}
	n, err := entitlement.RevokeBySource(r.Context(), h.t.db.Q(), user.ID, entitlement.SourceDev, "dev", h.t.clock.Now())
	if err != nil {
		return httpx.Internal(err)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"user_id": user.ID, "revoked": n})
	return nil
}

func (h *handlers) runSweep(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	summary, err := h.runner.RunOnce(r.Context(), name)
	if err == scheduler.ErrBusy {
		return httpx.Err(http.StatusConflict, "sweep_busy")
	}
	if err != nil {
		if strings.HasPrefix(err.Error(), "unknown sweep") {
			return httpx.NotFound()
		}
		return httpx.Internal(err)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"sweep": name, "summary": summary, "server_time": h.t.clock.Now().Format(time.RFC3339)})
	return nil
}

// putMessage and deleteMessage edit one translation, as the admin console will later.
// Deleting a key in one language is how the English fallback is tested.
func (h *handlers) putMessage(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Value string `json:"value"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	if body.Value == "" {
		return httpx.InvalidField("value", "is required")
	}
	if !h.app.Deps.Catalog.Has(r.PathValue("locale")) {
		return httpx.NotFound()
	}
	if err := h.t.db.Q().UpsertAdminMessage(r.Context(), db.UpsertAdminMessageParams{
		Locale: r.PathValue("locale"), Key: r.PathValue("key"), Value: body.Value, Now: h.t.clock.Now(),
	}); err != nil {
		return httpx.Internal(err)
	}
	return h.reloadCatalog(w, r)
}

func (h *handlers) deleteMessage(w http.ResponseWriter, r *http.Request) error {
	if _, err := h.t.db.Q().DeleteMessage(r.Context(), db.DeleteMessageParams{Locale: r.PathValue("locale"), Key: r.PathValue("key")}); err != nil {
		return httpx.Internal(err)
	}
	return h.reloadCatalog(w, r)
}

func (h *handlers) reloadCatalog(w http.ResponseWriter, r *http.Request) error {
	if err := h.app.Deps.Catalog.Reload(r.Context()); err != nil {
		return httpx.Internal(err)
	}
	bundle, _ := h.app.Deps.Catalog.Bundle(r.PathValue("locale"))
	httpx.JSON(w, http.StatusOK, map[string]any{"locale": r.PathValue("locale"), "version": bundle.Version})
	return nil
}
