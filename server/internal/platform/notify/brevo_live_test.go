//go:build brevolive

package notify

import (
	"context"
	"os"
	"testing"
)

// Checks a Brevo account without mailing anyone: the request goes to the real API in
// sandbox mode, where Brevo validates key, sender and message and then drops it.
//
//	BREVO_API_KEY=... MAIL_FROM='plantemoji <noreply@plart.art>' go test -tags brevolive -run TestBrevoAccount ./internal/platform/notify/
func TestBrevoAccount(t *testing.T) {
	key, from := os.Getenv("BREVO_API_KEY"), os.Getenv("MAIL_FROM")
	if key == "" || from == "" {
		t.Skip("BREVO_API_KEY and MAIL_FROM are not set")
	}
	driver := Brevo{APIKey: key, From: from, Sandbox: true}
	err := driver.Send(context.Background(), Message{
		Channel: ChannelEmail, To: "sandbox@example.com", Subject: "plantemoji sandbox check", Body: "Nothing is delivered.",
	})
	if err != nil {
		t.Fatalf("Brevo refused the sandbox request: %v", err)
	}
}
