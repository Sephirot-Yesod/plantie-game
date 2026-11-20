package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/notify"
)

// checkMail asks the mail provider to validate a message without delivering it. Run where
// the server runs, it tells whether the key, the sender and the way out to the provider
// work, before a person waits for a sign-in code that never comes. (A provider may accept
// a key from one network and refuse it from another.)
func checkMail(ctx context.Context, cfg *config.Config) (string, error) {
	switch cfg.MailDriver {
	case "brevo":
		// Always in the provider's sandbox, whatever BREVO_SANDBOX says: this command must
		// never mail anyone. The recipient is an address reserved for documentation.
		driver := notify.Brevo{APIKey: cfg.BrevoAPIKey, From: cfg.MailFrom, URL: cfg.BrevoAPIURL, Sandbox: true}
		err := driver.Send(ctx, notify.Message{
			Channel: notify.ChannelEmail, To: "mail-check@example.com", Subject: "plantemoji mail check", Body: "Nothing is delivered.",
		})
		var refused *notify.RefusedError
		if errors.As(err, &refused) {
			// The provider's explanation can be shown here: the recipient is nobody.
			return "", fmt.Errorf("the mail provider refused the check: %w: %s", err, refused.Detail)
		}
		if err != nil {
			return "", fmt.Errorf("the mail provider could not be asked: %w", err)
		}
		return fmt.Sprintf("mail check passed: Brevo accepted the key, the sender %q and a message (sandbox: nothing was delivered)", cfg.MailFrom), nil
	default:
		return "", fmt.Errorf("MAIL_DRIVER=%s has nothing that can be checked without sending a message", cfg.MailDriver)
	}
}
