package server_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/server"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/testkit"
)

// countingBody reports how much of a request body the server consumed.
type countingBody struct {
	r    io.Reader
	read int
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.read += n
	return n, err
}
func (b *countingBody) Close() error { return nil }

// A protected operation finds out who is calling before it reads what they send: no
// credentials means no byte of the body is consumed, and with credentials a body over the
// limit is "too large", not "sign in".
func TestAuthenticationComesBeforeTheBody(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, dev := app.Owner()
	c.NoAutoRefresh = true

	call := func(method, path, contentType string, size int, header ...string) (status int, code string, read int) {
		body := &countingBody{r: bytes.NewReader(bytes.Repeat([]byte(" "), size))}
		req := httptest.NewRequest(method, server.APIPrefix+path, body)
		req.Header.Set("Content-Type", contentType)
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		rec := httptest.NewRecorder()
		app.Server.Handler.ServeHTTP(rec, req)
		var env apigen.Error
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		return rec.Code, env.Code, body.read
	}
	avatar := "/me/avatar"
	readings := "/devices/" + bind.Device.Id.String() + "/readings"
	ingest := "/ingest/devices/" + dev.Device.Serial + "/readings"
	bearer := func() []string { return []string{"Authorization", "Bearer " + c.Token} }

	// Nobody: refused unread, whatever the size.
	for _, tc := range []struct{ method, path, contentType, want string }{
		{http.MethodPut, avatar, "image/png", "unauthorized"},
		{http.MethodPost, readings, "application/json", "unauthorized"},
		{http.MethodPost, ingest, "application/json", "device_key_invalid"},
	} {
		if status, code, read := call(tc.method, tc.path, tc.contentType, 3<<20); status != 401 || code != tc.want || read != 0 {
			t.Errorf("%s %s without credentials: %d %s after reading %d bytes, want 401 %s and 0", tc.method, tc.path, status, code, read, tc.want)
		}
	}
	if status, code, read := call(http.MethodPost, ingest, "application/json", 3<<20, "X-Device-Key", "wrong-key"); status != 401 || code != "device_key_invalid" || read != 0 {
		t.Errorf("wrong device key: %d %s after reading %d bytes", status, code, read)
	}

	// An expired token must be reported as such (the app then refreshes and repeats the
	// upload), not as a picture that is too large.
	app.Clock.Advance(31 * time.Minute)
	if status, code, read := call(http.MethodPut, avatar, "image/png", 3<<20, bearer()...); status != 401 || code != "token_expired" || read != 0 {
		t.Errorf("expired token: %d %s after reading %d bytes, want 401 token_expired and 0", status, code, read)
	}
	c.Refresh()

	// Signed in: the size limit applies, and reading stops at it.
	if status, code, read := call(http.MethodPost, readings, "application/json", 3<<20, bearer()...); status != 413 || code != "payload_too_large" || read > 1<<20+4096 {
		t.Errorf("3 MB of JSON: %d %s after reading %d bytes, want 413 payload_too_large", status, code, read)
	}
	if status, code, read := call(http.MethodPut, avatar, "image/png", 9<<20, bearer()...); status != 413 || code != "payload_too_large" || read > 6<<20+4096 {
		t.Errorf("9 MB picture: %d %s after reading %d bytes, want 413 payload_too_large", status, code, read)
	}
	if status, code, _ := call(http.MethodPost, ingest, "application/json", 3<<20, "X-Device-Key", dev.IngestKey); status != 413 || code != "payload_too_large" {
		t.Errorf("3 MB from the device: %d %s, want 413 payload_too_large", status, code)
	}
	// A picture between the two limits gets as far as being looked at.
	if status, code, _ := call(http.MethodPut, avatar, "image/png", 3<<20, bearer()...); status != 422 || code != "image_invalid" {
		t.Errorf("3 MB of blanks as a picture: %d %s, want 422 image_invalid", status, code)
	}
	// Public operations still limit what they read.
	if status, code, read := call(http.MethodPost, "/auth/code", "application/json", 3<<20); status != 413 || code != "payload_too_large" || read > 1<<20+4096 {
		t.Errorf("3 MB to a public operation: %d %s after reading %d bytes", status, code, read)
	}
}

func onlyField(t *testing.T, env apigen.Error) (in, field string) {
	t.Helper()
	fields, _ := testkit.Param(env, "fields").([]any)
	if len(fields) != 1 {
		t.Fatalf("fields = %v, want exactly one", fields)
	}
	f := fields[0].(map[string]any)
	return f["in"].(string), f["field"].(string)
}

// Text the client sends is one line. Control characters are refused at the door with the
// field named; before this rule a NUL reached PostgreSQL, which refuses it, and the caller
// got a server error.
func TestControlCharactersAreRefusedByTheContract(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, _ := app.Owner()
	device, plant := "/devices/"+bind.Device.Id.String(), "/plants/"+bind.Plant.Id.String()
	install := "/installations/" + c.InstallationID

	for _, tc := range []struct {
		method, path string
		body         map[string]any
		field        string
	}{
		{http.MethodPatch, "/me", map[string]any{"nickname": "An\x00na"}, "nickname"},
		{http.MethodPatch, "/me", map[string]any{"nickname": "An\nna"}, "nickname"},
		{http.MethodPatch, "/me", map[string]any{"timezone": "Europe/Ber\x00lin"}, "timezone"},
		{http.MethodPatch, device, map[string]any{"name": "Mon\x00itor"}, "name"},
		{http.MethodPatch, device, map[string]any{"name": "Mon\titor"}, "name"},
		{http.MethodPatch, plant, map[string]any{"name": "Fern\x00"}, "name"},
		{http.MethodPatch, plant, map[string]any{"location": "Living\nroom"}, "location"},
		{http.MethodPatch, plant, map[string]any{"species_key": "Monstera Deliciosa"}, "species_key"},
		{http.MethodPost, device + "/readings", map[string]any{"readings": []any{}, "device": map[string]any{"firmware_version": "2.1\x00"}}, "device.firmware_version"},
		{http.MethodPut, install, map[string]any{"platform": "ios", "device_model": "iPhone\x00"}, "device_model"},
		{http.MethodPut, install, map[string]any{"platform": "ios", "locale": "en\x00"}, "locale"},
		{http.MethodPut, install, map[string]any{"platform": "ios", "push_token": "ab cd"}, "push_token"},
		{http.MethodPost, "/auth/code", map[string]any{"channel": "email", "identifier": "a\x00@example.test"}, "identifier"},
		{http.MethodPost, "/devices", map[string]any{"serial": "PEM-0001", "claim_code": "code\x00code"}, "claim_code"},
	} {
		env := c.Do(tc.method, tc.path, tc.body).Fails(422, "invalid_request")
		if in, field := onlyField(t, env); in != "body" || field != tc.field {
			t.Errorf("%s %s %v: reported %s %q, want body %q", tc.method, tc.path, tc.body, in, field, tc.field)
		}
	}
	if me := c.Me(); me.User.Nickname != nil {
		t.Errorf("a refused nickname was stored: %q", *me.User.Nickname)
	}

	// Text in any script, and what phones really send, is fine.
	var me apigen.Me
	c.Do(http.MethodPatch, "/me", map[string]any{"nickname": "Zoë 植物 🌱"}).OK(200).Into(&me)
	if me.User.Nickname == nil || *me.User.Nickname != "Zoë 植物 🌱" {
		t.Errorf("nickname = %v", me.User.Nickname)
	}
	c.Do(http.MethodPatch, plant, map[string]any{"name": "Fensterbank-Monstera", "location": "Wohnzimmer (Süd)"}).OK(200)
	c.Do(http.MethodPut, install, map[string]any{
		"platform": "ios", "app_version": "1.0.0 (42)", "os_version": "iOS 26.1", "device_model": "iPhone18,2",
		"locale": "en_US@calendar=japanese;numbers=latn", "timezone": "GMT+0100",
	}).OK(200)
}

// Ids and cursors that are not what this API handed out are named as the invalid field.
func TestMalformedIdsAndCursors(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, _ := app.Owner()
	plant := "/plants/" + bind.Plant.Id.String()

	for _, tc := range []struct{ method, path, in, field string }{
		{http.MethodGet, "/plants/not-a-uuid", "path", "plant_id"},
		{http.MethodGet, "/devices/01a1f330e6d57858a2fde639403aa046", "path", "device_id"}, // no dashes: not the canonical form
		{http.MethodGet, "/diagnoses/123", "path", "diagnosis_id"},
		{http.MethodGet, plant + "/readings?cursor=!!!", "query", "cursor"},
		{http.MethodGet, plant + "/readings?cursor=" + base64.RawURLEncoding.EncodeToString([]byte(`{"x":1}`)), "query", "cursor"},
		{http.MethodGet, "/points?cursor=" + base64.RawURLEncoding.EncodeToString([]byte(`{"x":1}`)), "query", "cursor"},
		{http.MethodGet, "/diagnoses?cursor=" + base64.RawURLEncoding.EncodeToString([]byte(`[1,2]`)), "query", "cursor"},
		{http.MethodGet, plant + "/history?range=7d&tz=Europe/Berlin%00", "query", "tz"},
		{http.MethodGet, "/i18n/bundles/..%2F..%2Fetc", "path", "locale"},
	} {
		env := c.Do(tc.method, tc.path, nil).Fails(422, "invalid_request")
		if in, field := onlyField(t, env); in != tc.in || field != tc.field {
			t.Errorf("%s %s: reported %s %q, want %s %q", tc.method, tc.path, in, field, tc.in, tc.field)
		}
	}

	env := c.Do(http.MethodPost, "/auth/verify", map[string]any{"challenge_id": "not-a-uuid", "code": "123456"}).Fails(422, "invalid_request")
	if in, field := onlyField(t, env); in != "body" || field != "challenge_id" {
		t.Errorf("challenge_id: reported %s %q", in, field)
	}
	c.Header.Set("Idempotency-Key", "tap-0001")
	env = c.Do(http.MethodPost, "/diagnoses", map[string]any{"plant_id": "xyz"}).Fails(422, "invalid_request")
	if in, field := onlyField(t, env); in != "body" || field != "plant_id" {
		t.Errorf("plant_id: reported %s %q", in, field)
	}
	c.Header.Set("Idempotency-Key", "tap 0002") // a space is not allowed in the key
	env = c.Do(http.MethodPost, "/diagnoses", map[string]any{"plant_id": bind.Plant.Id}).Fails(422, "invalid_request")
	if in, field := onlyField(t, env); in != "header" || field != "Idempotency-Key" {
		t.Errorf("Idempotency-Key: reported %s %q", in, field)
	}
}
