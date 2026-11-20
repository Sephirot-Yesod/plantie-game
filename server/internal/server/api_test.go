package server_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/testkit"
)

func TestAppConfigAndHealth(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()

	c.Raw(http.MethodGet, "/healthz", nil).OK(200)
	var ready map[string]string
	c.Raw(http.MethodGet, "/readyz", nil).OK(200).Into(&ready)
	if ready["status"] != "ready" || ready["version"] != "test" {
		t.Errorf("/readyz = %v", ready)
	}

	var cfg apigen.AppConfig
	c.Do(http.MethodGet, "/app/config", nil).OK(200).Into(&cfg)
	if got := strings.Join(cfg.Locales, ","); got != "en,de,fr,es,zh" {
		t.Errorf("locales = %s", got)
	}
	if cfg.Limits.UnbindRetentionDays != 30 || cfg.Limits.AccountDeletionGraceDays != 7 || cfg.Limits.AvatarMaxBytes != 5<<20 {
		t.Errorf("windows and sizes the app shows in its texts = %+v", cfg.Limits)
	}
	if cfg.Limits.FreeDiagnosesPerMonth != 5 || cfg.Limits.DeviceNameMaxLength != 20 || cfg.Auth.ResendAfterS != 60 {
		t.Errorf("unexpected limits: %+v %+v", cfg.Limits, cfg.Auth)
	}
	if !cfg.ServerTime.Equal(testkit.Start) {
		t.Errorf("server_time = %s, want the business clock %s", cfg.ServerTime, testkit.Start)
	}
}

// Every failure, including ones no handler sees, uses the same envelope.
func TestErrorEnvelope(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()

	c.Do(http.MethodGet, "/no-such-thing", nil).Fails(404, "not_found")
	c.Do(http.MethodPost, "/app/config", nil).Fails(405, "method_not_allowed")
	c.Raw(http.MethodGet, "/outside-the-api", nil).Fails(404, "not_found")

	// Protected operation without credentials.
	env := c.Do(http.MethodGet, "/me", nil).Fails(401, "unauthorized")
	if env.RequestId == "" {
		t.Error("request_id missing")
	}

	// Detail follows the request language; the code does not.
	c.Lang = "de-DE,de;q=0.9,en;q=0.5"
	env = c.Do(http.MethodGet, "/me", nil).Fails(401, "unauthorized")
	if env.Detail != "Bitte melde dich an, um fortzufahren." {
		t.Errorf("German detail = %q", env.Detail)
	}
	// ?lang beats Accept-Language.
	env = c.Do(http.MethodGet, "/me?lang=zh", nil).Fails(401, "unauthorized")
	if env.Detail != "请先登录。" {
		t.Errorf("Chinese detail = %q", env.Detail)
	}
}

func TestValidationErrorsListFields(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()

	env := c.Do(http.MethodPost, "/auth/code", map[string]any{"channel": "pigeon"}).Fails(422, "invalid_request")
	fields, _ := testkit.Param(env, "fields").([]any)
	seen := map[string]bool{}
	for _, f := range fields {
		seen[f.(map[string]any)["field"].(string)] = true
	}
	if !seen["channel"] || !seen["identifier"] {
		t.Errorf("fields = %v, want channel and identifier", fields)
	}

	c.Do(http.MethodPost, "/auth/code", `{"channel": "email", `).Fails(400, "malformed_request")
	c.Do(http.MethodPost, "/auth/code", []byte("channel=email")).Fails(415, "unsupported_media_type")
	c.Do(http.MethodPost, "/auth/verify", map[string]any{"challenge_id": "not-a-uuid", "code": "12"}).Fails(422, "invalid_request")

	big := `{"channel":"email","identifier":"` + strings.Repeat("a", 2<<20) + `"}`
	c.Do(http.MethodPost, "/auth/code", big).Fails(413, "payload_too_large")
}

func TestBundlesFallBackToEnglish(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()

	var locales apigen.LocaleList
	c.Do(http.MethodGet, "/i18n/locales", nil).OK(200).Into(&locales)
	if len(locales.Items) != 5 || !locales.Items[0].IsDefault || locales.Items[0].Code != "en" {
		t.Fatalf("locales = %+v", locales.Items)
	}

	var en, de apigen.Bundle
	c.Do(http.MethodGet, "/i18n/bundles/en", nil).OK(200).Into(&en)
	res := c.Do(http.MethodGet, "/i18n/bundles/de", nil).OK(200).Into(&de)
	if len(en.Messages) < 400 || len(de.Messages) != len(en.Messages) {
		t.Fatalf("bundle sizes: en=%d de=%d", len(en.Messages), len(de.Messages))
	}
	for key := range en.Messages {
		if strings.HasPrefix(key, "srv.") {
			t.Fatalf("server-side key %q leaked into the client bundle", key)
		}
	}
	if de.Messages["g_back"] != "Zurück" || en.Messages["g_back"] != "Back" {
		t.Errorf("g_back: en=%q de=%q", en.Messages["g_back"], de.Messages["g_back"])
	}

	// Conditional request.
	etag := res.Header.Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	c.Header.Set("If-None-Match", etag)
	c.Do(http.MethodGet, "/i18n/bundles/de", nil).OK(304)
	c.Header.Del("If-None-Match")

	// Regional variants resolve to the language.
	var at apigen.Bundle
	c.Do(http.MethodGet, "/i18n/bundles/de-AT", nil).OK(200).Into(&at)
	if at.Locale != "de" {
		t.Errorf("de-AT resolved to %q", at.Locale)
	}
	c.Do(http.MethodGet, "/i18n/bundles/ja", nil).Fails(404, "locale_not_found")

	// A key missing in German carries the English text (PRD FR-11), and the version changes.
	if _, err := app.DB.Pool.Exec(t.Context(), `DELETE FROM i18n_messages WHERE locale = 'de' AND key = 'g_back'`); err != nil {
		t.Fatal(err)
	}
	if err := app.Catalog.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	var de2 apigen.Bundle
	res2 := c.Do(http.MethodGet, "/i18n/bundles/de", nil).OK(200).Into(&de2)
	if de2.Messages["g_back"] != "Back" {
		t.Errorf("missing key did not fall back to English: %q", de2.Messages["g_back"])
	}
	if len(de2.Messages) != len(en.Messages) || res2.Header.Get("ETag") == etag {
		t.Errorf("after deleting a key: %d keys, etag changed=%v", len(de2.Messages), res2.Header.Get("ETag") != etag)
	}
}
