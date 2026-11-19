// Package auth is passwordless sign-in: a one-time code sent by e-mail or SMS, then a
// session with a short-lived access token and a rotating refresh token.
//
// Deliberate differences from the older plantie backend, where tokens never expired and
// the code was verified against an unsalted hash inside a client-held token:
// codes are stored server-side as an HMAC with an attempt counter; resend cooldown, lock
// and daily cap are enforced in single SQL statements; access tokens expire; refresh
// tokens rotate and a stolen one ends the session; sign-out revokes.
package auth

import (
	"net/http"
	"net/mail"
	"regexp"
	"slices"
	"strings"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
)

// Channels of an identifier.
const (
	ChannelEmail = "email"
	ChannelPhone = "phone"
)

// Error codes.
const (
	CodeAuthMethodDisabled  = "auth_method_disabled"
	CodeIdentifierInvalid   = "identifier_invalid"
	CodeOTPCooldown         = "otp_cooldown"
	CodeOTPLocked           = "otp_locked"
	CodeOTPDailyLimit       = "otp_daily_limit"
	CodeOTPInvalidOrExpired = "otp_invalid_or_expired"
	CodeOTPIncorrect        = "otp_incorrect"
	CodeDeliveryFailed      = "delivery_failed"
	CodeSessionRevoked      = "session_revoked"
	CodeRefreshTokenInvalid = "refresh_token_invalid"
	CodeDeviceKeyInvalid    = "device_key_invalid"
)

// Identifier is a normalised sign-in identifier.
type Identifier struct {
	Channel string
	Value   string // lower-cased e-mail address, or phone number in E.164
}

// Key is the form stored in auth_otps.identifier.
func (i Identifier) Key() string { return i.Channel + ":" + i.Value }

var e164 = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)

// Normalise validates and canonicalises what the user typed.
func Normalise(cfg *config.Config, channel, raw string) (Identifier, error) {
	raw = strings.TrimSpace(raw)
	switch channel {
	case ChannelEmail:
		if !cfg.AuthEmailEnabled {
			return Identifier{}, httpx.Err(http.StatusBadRequest, CodeAuthMethodDisabled)
		}
		addr, err := mail.ParseAddress(raw)
		if err != nil || addr.Address != raw || len(raw) > 254 || strings.ContainsAny(raw, " \t\r\n") {
			return Identifier{}, httpx.Err(http.StatusUnprocessableEntity, CodeIdentifierInvalid)
		}
		at := strings.LastIndexByte(raw, '@')
		domain := raw[at+1:]
		if at < 1 || at > 64 || !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
			return Identifier{}, httpx.Err(http.StatusUnprocessableEntity, CodeIdentifierInvalid)
		}
		return Identifier{Channel: ChannelEmail, Value: strings.ToLower(raw)}, nil

	case ChannelPhone:
		if !cfg.AuthPhoneEnabled {
			return Identifier{}, httpx.Err(http.StatusBadRequest, CodeAuthMethodDisabled)
		}
		number := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "", ".", "").Replace(raw)
		if !e164.MatchString(number) {
			return Identifier{}, httpx.Err(http.StatusUnprocessableEntity, CodeIdentifierInvalid)
		}
		// Only countries on the allow-list: unbounded SMS destinations are how
		// "SMS pumping" fraud runs up a bill.
		allowed := slices.ContainsFunc(cfg.SMSAllowedCountryCodes, func(code string) bool {
			return strings.HasPrefix(number, "+"+strings.TrimPrefix(code, "+"))
		})
		if !allowed {
			return Identifier{}, httpx.Err(http.StatusBadRequest, CodeAuthMethodDisabled)
		}
		return Identifier{Channel: ChannelPhone, Value: number}, nil
	}
	return Identifier{}, httpx.Err(http.StatusUnprocessableEntity, CodeIdentifierInvalid)
}
