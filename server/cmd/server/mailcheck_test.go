package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
)

func TestCheckMailNeverDeliversAndSaysWhyItFailed(t *testing.T) {
	var request map[string]any
	status, answer := http.StatusCreated, `{"messageId":"<1@smtp-relay.mailin.fr>"}`
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		request = nil
		_ = json.Unmarshal(raw, &request)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer provider.Close()
	// BREVO_SANDBOX is off, as on a server that really sends: the check uses the sandbox anyway.
	cfg := &config.Config{MailDriver: "brevo", BrevoAPIKey: "key", BrevoAPIURL: provider.URL, MailFrom: "plantemoji <noreply@plart.art>"}

	summary, err := checkMail(context.Background(), cfg)
	if err != nil || !strings.Contains(summary, "passed") || !strings.Contains(summary, "noreply@plart.art") {
		t.Fatalf("check = %q, %v", summary, err)
	}
	headers, _ := request["headers"].(map[string]any)
	to, _ := request["to"].([]any)
	if headers["X-Sib-Sandbox"] != "drop" || len(to) != 1 || to[0].(map[string]any)["email"] != "mail-check@example.com" {
		t.Errorf("the check could have mailed someone: %v", request)
	}

	// A provider that knows the key but not the network it is used from.
	status, answer = http.StatusUnauthorized, `{"code":"unauthorized","message":"We have detected you are using an unrecognised IP address 203.0.113.7."}`
	if _, err := checkMail(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "unrecognised IP address") {
		t.Errorf("a refusal should carry the provider's reason: %v", err)
	}
	provider.Close()
	if _, err := checkMail(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "could not be asked") {
		t.Errorf("an unreachable provider: %v", err)
	}
	// Other drivers have no way to validate without sending.
	for _, driver := range []string{"smtp", "log"} {
		if _, err := checkMail(context.Background(), &config.Config{MailDriver: driver}); err == nil {
			t.Errorf("MAIL_DRIVER=%s was reported as checked", driver)
		}
	}
}
