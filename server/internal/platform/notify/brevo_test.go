package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBrevoSendsWhatTheProviderExpects(t *testing.T) {
	var got struct {
		Key  string
		Body map[string]any
	}
	status, answer := http.StatusCreated, `{"messageId":"<1@smtp-relay.mailin.fr>"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Key = r.Header.Get("api-key")
		raw, _ := io.ReadAll(r.Body)
		got.Body = nil
		_ = json.Unmarshal(raw, &got.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer server.Close()
	driver := Brevo{APIKey: "key-under-test", From: "plantemoji <noreply@plart.art>", URL: server.URL}
	message := Message{Channel: ChannelEmail, To: "ada@plantalk.ai", Subject: "Your plantemoji code", Body: "Your code is 123456.", Code: "123456"}

	if err := driver.Send(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	sender, _ := got.Body["sender"].(map[string]any)
	to, _ := got.Body["to"].([]any)
	if got.Key != "key-under-test" || sender["email"] != "noreply@plart.art" || sender["name"] != "plantemoji" || len(to) != 1 ||
		to[0].(map[string]any)["email"] != "ada@plantalk.ai" || got.Body["subject"] != message.Subject || got.Body["textContent"] != message.Body {
		t.Errorf("request = %+v", got)
	}
	if _, has := got.Body["headers"]; has {
		t.Error("a normal message carries the sandbox header")
	}
	// Trying an account out without mailing anyone.
	driver.Sandbox = true
	if err := driver.Send(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if headers, _ := got.Body["headers"].(map[string]any); headers["X-Sib-Sandbox"] != "drop" {
		t.Errorf("sandbox request = %+v", got.Body)
	}

	// A refusal is an error that names the provider's code, not its text or the recipient.
	status, answer = http.StatusUnauthorized, `{"code":"unauthorized","message":"Key not found for ada@plantalk.ai"}`
	err := driver.Send(context.Background(), message)
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "unauthorized") || strings.Contains(err.Error(), "ada@") {
		t.Errorf("a refused message: %v", err)
	}
	// The provider's explanation is kept apart, for where it can be shown.
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.Status != 401 || refused.Code != "unauthorized" || !strings.Contains(refused.Detail, "Key not found") {
		t.Errorf("the refusal as a value: %+v", refused)
	}
	if err := (Brevo{APIKey: "k", From: "not an address", URL: server.URL}).Send(context.Background(), message); err == nil {
		t.Error("a sender that is no address was accepted")
	}
}

func TestReservedAddressesAreNeverMailed(t *testing.T) {
	for address, want := range map[string]bool{
		"ada@example.com": true, "ada@mail.example.org": true, "ada@EXAMPLE.NET": true, "smoke-1@example.test": true,
		"ada@something.invalid": true, "ada@localhost": true, "ada@dev.localhost": true, "ada@host.example": true,
		"ada@plantalk.ai": false, "ada@gmail.com": false, "ada@myexample.com": false, "ada@example.com.cn": false,
		"ada@testing.io": false, "not-an-address": false,
	} {
		if Reserved(address) != want {
			t.Errorf("Reserved(%q) = %v, want %v", address, !want, want)
		}
	}

	real := &Recorder{}
	guard := SkipReserved{Next: real}
	ctx := context.Background()
	_ = guard.Send(ctx, Message{Channel: ChannelEmail, To: "smoke-1@example.test", Code: "111111"})
	_ = guard.Send(ctx, Message{Channel: ChannelEmail, To: "ada@plantalk.ai", Code: "222222"})
	// A phone number is not an e-mail address, whatever it looks like.
	_ = guard.Send(ctx, Message{Channel: ChannelSMS, To: "+4915112345678", Code: "333333"})
	if real.Count("smoke-1@example.test") != 0 || real.Count("ada@plantalk.ai") != 1 || real.Count("+4915112345678") != 1 {
		t.Errorf("passed on: test address %d, real address %d, phone %d",
			real.Count("smoke-1@example.test"), real.Count("ada@plantalk.ai"), real.Count("+4915112345678"))
	}
}

func TestLimitedStopsSendingWhenTheCeilingIsReached(t *testing.T) {
	real := &Recorder{}
	left := 2
	limited := Limited{Next: real, Allow: func(context.Context) error {
		if left == 0 {
			return errors.New("200 a day")
		}
		left--
		return nil
	}}
	ctx := context.Background()
	message := Message{Channel: ChannelEmail, To: "ada@plantalk.ai"}
	if err := limited.Send(ctx, message); err != nil {
		t.Fatal(err)
	}
	if err := limited.Send(ctx, message); err != nil {
		t.Fatal(err)
	}
	if err := limited.Send(ctx, message); err == nil || real.Count("ada@plantalk.ai") != 2 {
		t.Errorf("the third message: %v, %d sent", err, real.Count("ada@plantalk.ai"))
	}
}
