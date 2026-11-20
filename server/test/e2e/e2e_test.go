//go:build e2e

// Package e2e walks the PRD's key user journeys (section 9) against a running server,
// over HTTP only, the way the iOS app and the simulator do. Nothing here reaches into the
// database or the server's packages: sign-in codes, virtual devices, membership grants and
// the passage of time all go through the developer endpoints under /dev/v1.
//
// Run with `make e2e`, which builds the server with developer tools, starts it against a
// fresh database and points these tests at it. Every response is checked against the
// OpenAPI contract.
package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/testkit"
)

var (
	baseURL  = strings.TrimRight(os.Getenv("E2E_BASE_URL"), "/")
	devToken = os.Getenv("E2E_DEV_TOKEN")
	contract *testkit.Contract
)

func TestMain(m *testing.M) {
	if baseURL == "" || devToken == "" {
		fmt.Fprintln(os.Stderr, "E2E_BASE_URL and E2E_DEV_TOKEN are not set: run `make e2e`")
		os.Exit(1)
	}
	var err error
	if contract, err = testkit.NewContract(); err != nil {
		fmt.Fprintln(os.Stderr, "load contract:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// ---- a minimal app client ----------------------------------------------------------------

type client struct {
	t            *testing.T
	token        string
	refreshToken string
	lang         string
	installation string
	email        string
	userID       uuid.UUID
}

type response struct {
	t      *testing.T
	status int
	body   []byte
	what   string
}

func (c *client) call(method, path string, body any, headers ...string) *response {
	c.t.Helper()
	res := c.send(method, path, body, headers...)
	// What the app does: an expired access token is refreshed once and the call repeated.
	if res.status == http.StatusUnauthorized && res.code() == "token_expired" && c.refreshToken != "" {
		var tokens apigen.Tokens
		c.send(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": c.refreshToken}).ok(200).into(&tokens)
		c.token, c.refreshToken = tokens.AccessToken, tokens.RefreshToken
		res = c.send(method, path, body, headers...)
	}
	return res
}

func (c *client) send(method, path string, body any, headers ...string) *response {
	c.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, baseURL+"/api/v1"+path, reader)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	req.Header.Set("Accept-Language", c.lang)
	req.Header.Set("X-Installation-Id", c.installation)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	what := method + " " + path
	if err := contract.Check(req, res.StatusCode, res.Header, raw); err != nil {
		c.t.Fatalf("%s (status %d): %v\nbody: %.600s", what, res.StatusCode, err, raw)
	}
	return &response{t: c.t, status: res.StatusCode, body: raw, what: what}
}

func (r *response) ok(status int) *response {
	r.t.Helper()
	if r.status != status {
		r.t.Fatalf("%s: status %d, want %d\nbody: %.600s", r.what, r.status, status, r.body)
	}
	return r
}

func (r *response) into(v any) *response {
	r.t.Helper()
	if err := json.Unmarshal(r.body, v); err != nil {
		r.t.Fatalf("%s: %v\nbody: %.600s", r.what, err, r.body)
	}
	return r
}

func (r *response) code() string {
	var env apigen.Error
	if r.status < 400 || json.Unmarshal(r.body, &env) != nil {
		return ""
	}
	return env.Code
}

func (r *response) fails(status int, code string) apigen.Error {
	r.t.Helper()
	var env apigen.Error
	if r.status != status || json.Unmarshal(r.body, &env) != nil || env.Code != code {
		r.t.Fatalf("%s: got %d %s, want %d %s\nbody: %.600s", r.what, r.status, env.Code, status, code, r.body)
	}
	return env
}

// ---- developer endpoints -----------------------------------------------------------------

func dev(t *testing.T, method, path string, body any) map[string]any {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, baseURL+"/dev/v1"+path, reader)
	req.Header.Set("X-Dev-Token", devToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("dev %s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("dev %s %s: status %d: %.400s", method, path, res.StatusCode, raw)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("dev %s %s: %v", method, path, err)
	}
	return out
}

func serverNow(t *testing.T) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, dev(t, http.MethodGet, "/state", nil)["server_time"].(string))
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// advance moves the server's business clock forward.
func advance(t *testing.T, d time.Duration) {
	t.Helper()
	dev(t, http.MethodPost, "/clock/advance", map[string]any{"seconds": int(d.Seconds())})
}

func sweep(t *testing.T, name string) string {
	t.Helper()
	return dev(t, http.MethodPost, "/sweeps/"+name+"/run", nil)["summary"].(string)
}

// monitor is the hardware as far as the server can tell: an id, and the messages the unit
// publishes through AWS IoT (the device protocol of the older plantie system, see
// doc/PROTOCOL.device.md). The developer endpoint /dev/v1/iot/publish stands in for AWS IoT,
// its rule and the queue; behind it runs the code that reads the real queue.
type monitor struct {
	serial string
	seq    int
	// face is the small screen attached to the unit ("" for none), power how the unit is
	// supplied: "active" (plugged in, connected) or "battery" (asleep between reports).
	face  string
	power string
	// inbox is the last display message the unit has seen.
	inbox int
}

// Ids for this run's monitors: a starting point that differs from run to run, then
// counting up, so no two monitors of one run share an id.
var (
	firstMonitor = time.Now().UnixNano()%800000 + 100000
	monitors     int64
)

// newMonitor is a unit fresh from the factory: it has an id and has never been switched on.
func newMonitor() *monitor {
	monitors++
	id := firstMonitor + monitors
	return &monitor{serial: fmt.Sprintf("Plantiemoji-%06d", id), seq: 1, face: fmt.Sprintf("PE-%08X", id), power: "active"}
}

// state is the unit's own view of what the server sent it (the developer tools' stand-in
// for AWS IoT keeps it), together with where the server stands.
func (m *monitor) state(t *testing.T) map[string]any {
	t.Helper()
	return dev(t, http.MethodGet, fmt.Sprintf("/iot/monitors/%s?after=%d", m.serial, m.inbox), nil)
}

// awaitCommand waits for the next display message, as a connected unit receives it.
func (m *monitor) awaitCommand(t *testing.T) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if messages := m.state(t)["messages"].([]any); len(messages) > 0 {
			next := messages[0].(map[string]any)
			m.inbox = int(next["seq"].(float64))
			return next["payload"].(map[string]any)
		}
	}
	t.Fatalf("no display message reached %s", m.serial)
	return nil
}

// expectSilence makes sure nothing is sent to the unit for a moment.
func (m *monitor) expectSilence(t *testing.T) {
	t.Helper()
	time.Sleep(1200 * time.Millisecond)
	if messages := m.state(t)["messages"].([]any); len(messages) > 0 {
		t.Fatalf("a display message reached %s: %v", m.serial, messages[0])
	}
}

// acknowledge is what the unit publishes after it wrote a command to its face, or failed to.
func (m *monitor) acknowledge(t *testing.T, cmd map[string]any, status string, code any) map[string]any {
	t.Helper()
	return dev(t, http.MethodPost, "/iot/display-ack", map[string]any{
		"schema_version": "t5.display-ack.v1", "type": "display_ack", "id": m.serial, "binding_epoch": cmd["binding_epoch"],
		"revision": cmd["revision"], "sub_device_id": cmd["sub_device_id"], "status": status, "ts": serverNow(t).Unix(), "error_code": code,
	})
}

// awaitState polls the unit's state until the test is satisfied with it.
func (m *monitor) awaitState(t *testing.T, what string, ok func(state map[string]any) bool) map[string]any {
	t.Helper()
	var state map[string]any
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if state = m.state(t); ok(state) {
			return state
		}
	}
	t.Fatalf("%s: %v", what, state)
	return nil
}

// shadowDocument is what a unit on battery reads when it wakes up.
func shadowDocument(state map[string]any) map[string]any {
	shadow, _ := state["shadow"].(map[string]any)
	desired, _ := shadow["desired"].(map[string]any)
	doc, _ := desired["display"].(map[string]any)
	return doc
}

func at(state map[string]any, key, field string) any {
	inner, _ := state[key].(map[string]any)
	return inner[field]
}

// answerShadow is the unit writing back what it did with the document. A shadow merges, so
// it names every field, with null for the ones the document does not have.
func (m *monitor) answerShadow(t *testing.T, doc map[string]any, status, code string) {
	t.Helper()
	result := map[string]any{"status": status, "error_code": code}
	for _, key := range []string{"revision", "device_id", "binding_id", "binding_epoch", "sub_device_id", "evaluated_ts"} {
		result[key] = doc[key]
	}
	echo := map[string]any{}
	for _, key := range []string{"schema_version", "device_id", "binding_id", "binding_epoch", "sub_device_id", "status", "emoji",
		"ble_command", "source_ts", "evaluated_ts", "evaluation_id", "result_kind", "revision"} {
		echo[key] = doc[key]
	}
	dev(t, http.MethodPost, "/iot/monitors/"+m.serial+"/shadow", map[string]any{"reported": map[string]any{"display": echo, "apply_result": result}})
}

func (m *monitor) publish(t *testing.T, payload map[string]any) map[string]any {
	t.Helper()
	payload["id"] = m.serial
	out := dev(t, http.MethodPost, "/iot/publish", payload)
	if out["result"] == "invalid" {
		t.Fatalf("the server refused a device message: %v", out["reason"])
	}
	return out
}

// powerOn is the message a unit sends when it has joined Wi-Fi.
func (m *monitor) powerOn(t *testing.T) {
	t.Helper()
	m.publish(t, map[string]any{"type": "state_sync", "ts": serverNow(t).Unix(), "boot_id": "e2e", "communication_mode": "NORMAL_5M",
		"power_mode": "active", "reason": "startup"})
}

// report sends one sample taken at the given moment.
func (m *monitor) report(t *testing.T, at time.Time, temp, hum, soil float64) map[string]any {
	t.Helper()
	m.seq++
	return m.publish(t, m.packet(at, temp, hum, soil))
}

func (m *monitor) packet(at time.Time, temp, hum, soil float64) map[string]any {
	p := map[string]any{"type": "telemetry_batch", "ts": at.Unix(), "boot_id": "e2e", "packet_id": fmt.Sprintf("e2e-%d", m.seq), "packet_seq": m.seq,
		"communication_mode": "NORMAL_5M", "power_mode": m.power, "battery": 86, "hardware_version": "T5-1.2", "software_version": "2.1.4",
		"records": []any{map[string]any{"sample_seq": m.seq, "sampled_at": at.Unix(),
			"params":  map[string]any{"temperature": temp, "humidity": hum, "light": 1200.5, "soil": map[string]any{"humidity": soil}},
			"quality": map[string]any{"temperature": "ok", "humidity": "ok", "light": "ok", "soil": "ok"}}}}
	if m.face != "" {
		p["sub_device"] = map[string]any{"id": m.face, "mac": "AA:BB:CC:DD:EE:FF", "battery": 80, "software_version": "1.0.3"}
	}
	return p
}

// ---- flows shared by the tests -----------------------------------------------------------

func newClient(t *testing.T) *client {
	return &client{t: t, lang: "en", installation: uuid.NewString()}
}

// signIn requests a code, reads it the way a tester would (from the developer outbox
// instead of a mailbox) and verifies it.
func (c *client) signIn(email string) apigen.Session {
	c.t.Helper()
	var challenge apigen.CodeChallenge
	c.call(http.MethodPost, "/auth/code", map[string]any{"channel": "email", "identifier": email}).ok(200).into(&challenge)
	items := dev(c.t, http.MethodGet, "/outbox?to="+email, nil)["items"].([]any)
	if len(items) == 0 {
		c.t.Fatalf("no code was sent to %s", email)
	}
	code := items[0].(map[string]any)["code"].(string)
	var session apigen.Session
	c.call(http.MethodPost, "/auth/verify", map[string]any{"challenge_id": challenge.ChallengeId, "code": code}).ok(200).into(&session)
	c.token, c.refreshToken = session.Tokens.AccessToken, session.Tokens.RefreshToken
	c.email, c.userID = email, session.User.Id
	return session
}

func freshEmail() string { return "e2e-" + uuid.NewString()[:13] + "@example.test" }

// tryBind binds a monitor the way the app does: by its id, which the app learned while
// setting the unit up over Bluetooth.
func (c *client) tryBind(m *monitor) *response {
	c.t.Helper()
	return c.call(http.MethodPost, "/devices", map[string]any{"serial": m.serial})
}

func (c *client) bind(m *monitor) apigen.BindResult {
	c.t.Helper()
	var res apigen.BindResult
	c.tryBind(m).ok(200).into(&res)
	return res
}

func (c *client) home() apigen.Home {
	c.t.Helper()
	var h apigen.Home
	c.call(http.MethodGet, "/home", nil).ok(200).into(&h)
	return h
}

func (c *client) diagnose(plantID uuid.UUID) *response {
	c.t.Helper()
	return c.call(http.MethodPost, "/diagnoses", map[string]any{"plant_id": plantID}, "Idempotency-Key", uuid.NewString())
}

// owner is a signed-in account with a bound monitor that has just reported.
func owner(t *testing.T) (*client, apigen.BindResult, *monitor) {
	t.Helper()
	c := newClient(t)
	c.signIn(freshEmail())
	m := newMonitor()
	m.powerOn(t)
	b := c.bind(m)
	m.report(t, serverNow(t), 23, 55, 45)
	return c, b, m
}

// ---- PRD section 9 -----------------------------------------------------------------------

// Acceptance 1: fresh installation -> onboarding -> bind device -> +100 points -> data on
// the home screen.
func TestFreshInstallToHome(t *testing.T) {
	c := newClient(t)

	// Before sign-in: configuration, languages, texts, and the install registers itself.
	var cfg apigen.AppConfig
	c.call(http.MethodGet, "/app/config", nil).ok(200).into(&cfg)
	if len(cfg.Locales) != 5 || !cfg.Auth.Email || cfg.Limits.FreeDiagnosesPerMonth != 5 {
		t.Fatalf("app config = %+v", cfg)
	}
	c.call(http.MethodPut, "/installations/"+c.installation, map[string]any{"platform": "ios", "locale": "en-GB", "timezone": "Europe/London", "app_version": "1.0.0"}).ok(200)

	// Registration happens inside the bind flow: code by e-mail, resend only after 60 s.
	email := freshEmail()
	session := c.signIn(email)
	if !session.IsNewUser || session.User.Timezone != "Europe/London" {
		t.Fatalf("session = %+v", session.User)
	}
	c.call(http.MethodPost, "/auth/code", map[string]any{"channel": "email", "identifier": email}).fails(429, "otp_cooldown")

	// No device yet: the Monitor tab shows onboarding.
	if h := c.home(); h.BindingState != "unbound" {
		t.Fatalf("home before binding: %s", h.BindingState)
	}

	// A monitor that has never been switched on cannot be bound: its id is all there is to
	// know about it, and ids can be guessed.
	m := newMonitor()
	c.tryBind(m).fails(403, "bind_proof_invalid")

	// The user sets it up; it joins Wi-Fi and reports to the cloud. Now the app binds it.
	m.powerOn(t)
	b := c.bind(m)
	if b.PointsAwarded != 100 || b.PointsBalance != 100 || b.AlreadyBound || b.Device.Serial != m.serial {
		t.Fatalf("bind = %+v", b)
	}
	if again := c.bind(m); !again.AlreadyBound || again.PointsAwarded != 0 {
		t.Errorf("second bind = %+v", again)
	}

	// Its first sample shows up on the home screen with a status. Nothing is wrong with the
	// plant; which contented face that gives (happy, dozing, asleep) depends on the hour
	// in London at the time this runs, so the journey checks the severity, not the face.
	now := serverNow(t)
	first := m.packet(now, 24.1, 60, 38)
	if out := m.publish(t, first); out["result"] != "stored" || out["accepted"] != float64(1) {
		t.Fatalf("first sample = %v", out)
	}
	h := c.home()
	if h.BindingState != "bound" || h.LatestReading == nil || *h.LatestReading.TemperatureC != 24.1 ||
		h.Device == nil || !h.Device.Online || h.Mood == nil || h.Mood.Severity != "ok" || len(h.Metrics) != 3 || h.PointsBalance != 100 {
		t.Fatalf("home = %+v", h)
	}
	if h.DiagnosisQuota.Remaining != 5 {
		t.Errorf("allowance = %+v", h.DiagnosisQuota)
	}

	if h.Device.BatteryPct == nil || *h.Device.BatteryPct != 86 || h.Device.FirmwareVersion == nil || *h.Device.FirmwareVersion != "2.1.4" ||
		h.Device.ReportedIntervalMin == nil || *h.Device.ReportedIntervalMin != 5 {
		t.Errorf("what the monitor said about itself = %+v", h.Device)
	}

	// The queue delivers a message at least once: the same packet again stores nothing new.
	if out := m.publish(t, first); out["result"] != "nothing" || out["duplicates"] != float64(1) {
		t.Errorf("the same packet again = %v", out)
	}
	// A message that claims to come from another unit is refused.
	forged := dev(t, http.MethodPost, "/iot/queue", map[string]any{"id": m.serial, "type": "telemetry", "ts": now.Unix(),
		"params": map[string]any{"temperature": 99}, "topic_device_id": m.serial, "mqtt_client_id": "Plantiemoji-000001",
		"mqtt_topic": "plantie-e2e/data/" + m.serial})
	if forged["result"] != "invalid" {
		t.Errorf("a forged message = %v", forged)
	}

	// A device belongs to one account at a time.
	other := newClient(t)
	other.signIn(freshEmail())
	other.tryBind(m).fails(409, "device_bound_elsewhere")

	// History and device management are reachable from home.
	var hist apigen.History
	c.call(http.MethodGet, "/plants/"+b.Plant.Id.String()+"/history?range=24h", nil).ok(200).into(&hist)
	if hist.Stats.Samples != 1 {
		t.Errorf("history samples = %d", hist.Stats.Samples)
	}
	var renamed apigen.Device
	c.call(http.MethodPatch, "/devices/"+b.Device.Id.String(), map[string]any{"name": "Living Room Monitor", "report_interval_min": 30}).ok(200).into(&renamed)
	if renamed.Name != "Living Room Monitor" || renamed.ReportIntervalMin != 30 {
		t.Errorf("renamed device = %+v", renamed)
	}
}

// Acceptance 2: a free user's sixth diagnosis is blocked; membership unlocks at once.
// (Until the Apple subscription milestone a developer grant stands in for the purchase.)
func TestSixthDiagnosisBlockedThenVIP(t *testing.T) {
	c, b, _ := owner(t)

	var first apigen.Diagnosis
	for i := 0; i < 5; i++ {
		var d apigen.Diagnosis
		c.diagnose(b.Plant.Id).ok(200).into(&d)
		if !d.Expert.Locked || !d.Charged {
			t.Fatalf("free diagnosis %d = locked %v charged %v", i+1, d.Expert.Locked, d.Charged)
		}
		if i == 0 {
			first = d
		}
	}
	env := c.diagnose(b.Plant.Id).fails(402, "diagnosis_quota_exhausted")
	if env.Params == nil || (*env.Params)["limit"] != float64(5) || (*env.Params)["resets_at"] == nil {
		t.Errorf("quota error = %+v", env.Params)
	}
	if h := c.home(); h.DiagnosisQuota.Remaining != 0 || h.DiagnosisQuota.Used != 5 {
		t.Errorf("allowance on home = %+v", h.DiagnosisQuota)
	}

	dev(t, http.MethodPost, "/entitlements", map[string]any{"user_id": c.userID, "days": 30})

	var vip apigen.Diagnosis
	c.diagnose(b.Plant.Id).ok(200).into(&vip)
	if vip.Expert.Locked || len(vip.Expert.Sections) != 3 || vip.Charged {
		t.Fatalf("VIP diagnosis = %+v", vip.Expert)
	}
	var unlocked apigen.Diagnosis
	c.call(http.MethodGet, "/diagnoses/"+first.Id.String(), nil).ok(200).into(&unlocked)
	if unlocked.Expert.Locked {
		t.Error("a report made before subscribing stayed locked")
	}
	if h := c.home(); !h.Membership.IsVip || !h.DiagnosisQuota.Unlimited {
		t.Errorf("home membership = %+v quota = %+v", h.Membership, h.DiagnosisQuota)
	}

	// Membership taken away: blocked again, immediately.
	dev(t, http.MethodDelete, "/entitlements?user_id="+c.userID.String(), nil)
	c.diagnose(b.Plant.Id).fails(402, "diagnosis_quota_exhausted")
}

// Acceptance 6: all five languages, no missing keys, English as the fallback.
func TestFiveLanguagesWithEnglishFallback(t *testing.T) {
	c, b, _ := owner(t)

	var locales apigen.LocaleList
	c.call(http.MethodGet, "/i18n/locales", nil).ok(200).into(&locales)
	if len(locales.Items) != 5 || locales.Items[0].Code != "en" {
		t.Fatalf("locales = %+v", locales.Items)
	}
	bundles := map[string]apigen.Bundle{}
	for _, l := range locales.Items {
		var bundle apigen.Bundle
		c.call(http.MethodGet, "/i18n/bundles/"+l.Code, nil).ok(200).into(&bundle)
		bundles[l.Code] = bundle
	}
	for code, bundle := range bundles {
		if len(bundle.Messages) != len(bundles["en"].Messages) {
			t.Errorf("%s has %d keys, English has %d", code, len(bundle.Messages), len(bundles["en"].Messages))
		}
		for key := range bundles["en"].Messages {
			if bundle.Messages[key] == "" {
				t.Errorf("%s: key %q is empty or missing", code, key)
			}
		}
	}
	if bundles["de"].Messages["g_save"] == bundles["en"].Messages["g_save"] {
		t.Error("German g_save equals the English text")
	}

	// Operations removes a German text: the bundle carries the English one, and its version changes.
	dev(t, http.MethodDelete, "/i18n/de/g_save", nil)
	var german apigen.Bundle
	c.call(http.MethodGet, "/i18n/bundles/de", nil).ok(200).into(&german)
	if german.Messages["g_save"] != bundles["en"].Messages["g_save"] || german.Version == bundles["de"].Version {
		t.Errorf("fallback: g_save=%q, version changed=%v", german.Messages["g_save"], german.Version != bundles["de"].Version)
	}
	// ... and edits it back, the way the admin console will.
	dev(t, http.MethodPut, "/i18n/de/g_save", map[string]any{"value": bundles["de"].Messages["g_save"]})

	// Switching the language applies to server-made text at once: errors, statuses, reports.
	var report apigen.Diagnosis
	c.diagnose(b.Plant.Id).ok(200).into(&report)
	texts := map[string]string{}
	for _, lang := range []string{"en", "de", "fr", "es", "zh"} {
		c.lang = lang
		var d apigen.Diagnosis
		c.call(http.MethodGet, "/diagnoses/"+report.Id.String(), nil).ok(200).into(&d)
		texts[lang] = d.VerdictText + "|" + d.Dimensions[0].Name + "|" + c.home().Mood.Title
		if strings.Contains(texts[lang], "srv.") {
			t.Errorf("%s: an untranslated key leaked: %s", lang, texts[lang])
		}
	}
	for _, lang := range []string{"de", "fr", "es", "zh"} {
		if texts[lang] == texts["en"] {
			t.Errorf("%s texts equal the English ones: %s", lang, texts[lang])
		}
	}
	// The preference is stored with the account as well.
	c.lang = "fr"
	var me apigen.Me
	c.call(http.MethodPatch, "/me", map[string]any{"language": "fr"}).ok(200).into(&me)
	if me.User.Language != "fr" {
		t.Errorf("account language = %s", me.User.Language)
	}
}

// Acceptance 7 (data part): after unbinding a device or deleting an account, the data is gone.
func TestUnbindAndDeleteAccountClearData(t *testing.T) {
	c, b, m := owner(t)
	plant := "/plants/" + b.Plant.Id.String()
	c.diagnose(b.Plant.Id).ok(200)

	c.call(http.MethodDelete, "/devices/"+b.Device.Id.String(), nil).ok(204)
	if h := c.home(); h.BindingState != "unbound" || h.LatestReading != nil || h.LatestDiagnosis != nil {
		t.Fatalf("home after unbinding = %+v", h)
	}
	c.call(http.MethodGet, plant+"/history?range=24h", nil).fails(404, "not_found")
	c.call(http.MethodGet, plant+"/readings", nil).fails(404, "not_found")
	var reports apigen.DiagnosisPage
	c.call(http.MethodGet, "/diagnoses", nil).ok(200).into(&reports)
	if len(reports.Items) != 0 {
		t.Errorf("%d reports still listed", len(reports.Items))
	}

	// The retention period passes and the sweep runs: binding again starts from nothing.
	retention := int(dev(t, http.MethodGet, "/state", nil)["unbind_retention_days"].(float64))
	advance(t, time.Duration(retention+1)*24*time.Hour)
	if got := sweep(t, "purge_plants"); got == "plants=0" {
		t.Errorf("purge_plants removed nothing: %s", got)
	}
	// (A monitor that has been silent that long must first report in again: only a unit
	// that is switched on and connected can be bound.)
	c.tryBind(m).fails(409, "device_not_seen")
	m.powerOn(t)
	again := c.bind(m)
	if again.Plant.Id == b.Plant.Id || again.PointsAwarded != 0 {
		t.Errorf("after the purge: same plant %v, points %d", again.Plant.Id == b.Plant.Id, again.PointsAwarded)
	}
	var page apigen.ReadingPage
	c.call(http.MethodGet, "/plants/"+again.Plant.Id.String()+"/readings", nil).ok(200).into(&page)
	if len(page.Items) != 0 {
		t.Errorf("%d readings came back after the purge", len(page.Items))
	}

	// Account deletion: sessions end at once, the device is free for the next owner.
	var status apigen.DeletionStatus
	c.call(http.MethodPost, "/me/deletion", nil).ok(200).into(&status)
	stale := *c
	stale.refreshToken = ""
	stale.call(http.MethodGet, "/home", nil).fails(401, "session_revoked")
	next := newClient(t)
	next.signIn(freshEmail())
	if res := next.bind(m); res.PointsAwarded != 0 { // the monitor has already earned its bonus
		t.Errorf("next owner got %d points for a used monitor", res.PointsAwarded)
	}

	// Within seven days the owner can sign in and withdraw ...
	advance(t, 61*time.Second)
	back := newClient(t)
	if s := back.signIn(c.email); s.IsNewUser || s.User.Status != "pending_deletion" || s.User.Deletion == nil {
		t.Fatalf("sign-in during the window = %+v", s.User)
	}
	back.call(http.MethodGet, "/home", nil).fails(403, "account_pending_deletion")
	back.call(http.MethodDelete, "/me/deletion", nil).ok(200)
	if h := back.home(); h.PointsBalance != 100 {
		t.Errorf("points after withdrawing = %d", h.PointsBalance)
	}

	// ... or leave it: after the window the account is erased and the address is free.
	back.call(http.MethodPost, "/me/deletion", nil).ok(200)
	grace := int(dev(t, http.MethodGet, "/state", nil)["deletion_grace_days"].(float64))
	advance(t, time.Duration(grace)*24*time.Hour+time.Minute)
	if got := sweep(t, "purge_accounts"); got == "accounts=0" {
		t.Errorf("purge_accounts erased nothing: %s", got)
	}
	fresh := newClient(t)
	session := fresh.signIn(c.email)
	if !session.IsNewUser || session.User.Id == c.userID {
		t.Errorf("after the purge the address did not start a new account: new=%v", session.IsNewUser)
	}
	if h := fresh.home(); h.PointsBalance != 0 || h.BindingState != "unbound" {
		t.Errorf("the new account inherited something: %+v", h)
	}
}

// The monitor carries a face, a small screen. It shows what the app shows, whether the
// monitor is plugged in (the server sends a message and waits for the acknowledgement) or
// on battery (the monitor reads a shadow document when it wakes up), and it never shows
// one owner's plant to the next.
func TestTheMonitorsFaceFollowsThePlant(t *testing.T) {
	c := newClient(t)
	c.signIn(freshEmail())
	m := newMonitor()
	m.powerOn(t)
	b := c.bind(m)
	if c.home().Device.Display != nil {
		t.Fatal("a face before the monitor reported a reading")
	}

	// Plugged in. A dry pot: the app and the face say the same.
	m.report(t, serverNow(t), 24.1, 60, 9)
	h := c.home()
	shown := h.Device.Display
	if shown == nil || shown.Code != "thirsty" || shown.Code != h.Mood.Code || shown.FaceId != m.face || shown.Revision != 1 ||
		shown.BleCommand != "emoji-thirsty.gif" || shown.PowerMode != "active" {
		t.Fatalf("display = %+v, mood = %+v", shown, h.Mood)
	}
	cmd := m.awaitCommand(t)
	if cmd["schema_version"] != "t5.display.v1" || cmd["type"] != "display" || cmd["device_id"] != m.serial || cmd["sub_device_id"] != m.face ||
		cmd["emoji"] != "thirsty" || cmd["ble_command"] != "emoji-thirsty.gif" || cmd["revision"] != float64(1) ||
		cmd["binding_epoch"] != shown.Epoch.String() {
		t.Fatalf("display message = %v", cmd)
	}
	if state := m.state(t); at(state, "delivery", "status") != "waiting_ack" {
		t.Errorf("before the acknowledgement: %v", state["delivery"])
	}
	if out := m.acknowledge(t, cmd, "gatt_written", nil); out["result"] != "succeeded" {
		t.Fatalf("acknowledgement = %v", out)
	}
	if out := m.acknowledge(t, cmd, "gatt_written", nil); out["result"] != "duplicate" {
		t.Errorf("the same acknowledgement again = %v", out)
	}
	if state := m.state(t); at(state, "delivery", "status") != "succeeded" {
		t.Errorf("after the acknowledgement: %v", state["delivery"])
	}
	// An acknowledgement that is not one is refused, and says why.
	if out := dev(t, http.MethodPost, "/iot/display-ack", map[string]any{"id": m.serial, "type": "display_ack"}); out["result"] != "invalid" {
		t.Errorf("a broken acknowledgement = %v", out)
	}

	// Watered: another emoji is another revision, and this time the monitor cannot reach its face.
	advance(t, 5*time.Minute)
	m.report(t, serverNow(t), 24.1, 60, 45)
	cmd = m.awaitCommand(t)
	if cmd["emoji"] == "thirsty" || cmd["revision"] != float64(2) {
		t.Fatalf("after watering: %v", cmd)
	}
	if out := m.acknowledge(t, cmd, "failed", "BLE_TIMEOUT"); out["result"] != "failed" {
		t.Fatalf("failed acknowledgement = %v", out)
	}
	if state := m.state(t); at(state, "delivery", "status") != "failed" || !strings.Contains(fmt.Sprint(at(state, "delivery", "last_error")), "BLE_TIMEOUT") {
		t.Errorf("after a failed write: %v", state["delivery"])
	}

	// Unplugged. Now it sleeps between reports: nothing is sent, and what it should show
	// waits in its shadow.
	advance(t, 5*time.Minute)
	m.power = "battery"
	sentAt := serverNow(t)
	m.report(t, sentAt, 24.1, 60, 9)
	state := m.awaitState(t, "no shadow document for the monitor on battery", func(s map[string]any) bool {
		return shadowDocument(s)["status"] == "ready" && shadowDocument(s)["evaluated_ts"] == float64(sentAt.Unix())
	})
	doc := shadowDocument(state)
	if doc["schema_version"] != "t5.display-shadow.v1" || doc["emoji"] != "thirsty" || doc["ble_command"] != "emoji-thirsty.gif" ||
		doc["sub_device_id"] != m.face || doc["result_kind"] != "calculated" || doc["binding_id"] == nil {
		t.Fatalf("shadow document = %v", doc)
	}
	m.expectSilence(t)
	if d := c.home().Device.Display; d == nil || d.PowerMode != "battery" || d.Code != "thirsty" {
		t.Errorf("display for the app (which may write it over Bluetooth) = %+v", d)
	}
	m.answerShadow(t, doc, "written", "")
	m.awaitState(t, "the server did not notice the monitor's answer", func(s map[string]any) bool {
		return at(s, "shadow_sync", "status") == "device_written"
	})

	// Unbound: the app has no face to show, nothing is sent, and the shadow says so.
	c.call(http.MethodDelete, "/devices/"+b.Device.Id.String(), nil).ok(204)
	state = m.awaitState(t, "the shadow still shows the former owner's plant", func(s map[string]any) bool {
		d := shadowDocument(s)
		return d["status"] == "inactive" && d["emoji"] == nil && d["binding_id"] == nil
	})
	m.answerShadow(t, shadowDocument(state), "inactive", "")

	// The next owner starts from nothing, and gets their own plant's face with a revision
	// the monitor has not seen.
	next := newClient(t)
	next.signIn(freshEmail())
	m.powerOn(t)
	next.bind(m)
	if d := next.home().Device.Display; d != nil {
		t.Fatalf("the next owner sees a face left over: %+v", d)
	}
	advance(t, 5*time.Minute)
	m.power = "active"
	m.report(t, serverNow(t), 24.1, 60, 45)
	cmd = m.awaitCommand(t)
	if d := next.home().Device.Display; d == nil || d.Code == "thirsty" || d.Revision <= 2 || cmd["revision"] != float64(d.Revision) || cmd["emoji"] != d.Code {
		t.Errorf("the next owner's face: display %+v, message %v", d, cmd)
	}
	if out := m.acknowledge(t, cmd, "gatt_written", nil); out["result"] != "succeeded" {
		t.Errorf("acknowledgement for the next owner = %v", out)
	}
}
