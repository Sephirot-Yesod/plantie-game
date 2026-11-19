package auth

import (
	"testing"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
)

func TestNormalise(t *testing.T) {
	cfg := &config.Config{AuthEmailEnabled: true, AuthPhoneEnabled: true, SMSAllowedCountryCodes: []string{"49", "+1"}}
	ok := []struct{ channel, in, want string }{
		{ChannelEmail, " Anna.Müller@Example.COM ", "email:anna.müller@example.com"},
		{ChannelEmail, "a+tag@sub.example.co.uk", "email:a+tag@sub.example.co.uk"},
		{ChannelPhone, "+49 (151) 1234-5678", "phone:+4915112345678"},
		{ChannelPhone, "+1.415.555.2671", "phone:+14155552671"},
	}
	for _, c := range ok {
		id, err := Normalise(cfg, c.channel, c.in)
		if err != nil || id.Key() != c.want {
			t.Errorf("Normalise(%s, %q) = %q, %v; want %q", c.channel, c.in, id.Key(), err, c.want)
		}
	}
	bad := []struct{ channel, in, code string }{
		{ChannelEmail, "no-at-sign", CodeIdentifierInvalid},
		{ChannelEmail, "a@localhost", CodeIdentifierInvalid},
		{ChannelEmail, "Anna <a@b.de>", CodeIdentifierInvalid},
		{ChannelEmail, "a@b.de, c@d.de", CodeIdentifierInvalid},
		{ChannelPhone, "015112345678", CodeIdentifierInvalid},    // not international
		{ChannelPhone, "+4915", CodeIdentifierInvalid},           // too short
		{ChannelPhone, "+8613800138000", CodeAuthMethodDisabled}, // country not on the allow-list
		{"fax", "+4915112345678", CodeIdentifierInvalid},
	}
	for _, c := range bad {
		_, err := Normalise(cfg, c.channel, c.in)
		if ae := httpx.AsAPIError(err); err == nil || ae.Code != c.code {
			t.Errorf("Normalise(%s, %q): got %v, want %s", c.channel, c.in, err, c.code)
		}
	}
	off := &config.Config{AuthEmailEnabled: false}
	if _, err := Normalise(off, ChannelEmail, "a@b.de"); httpx.AsAPIError(err).Code != CodeAuthMethodDisabled {
		t.Errorf("disabled e-mail sign-in: %v", err)
	}
}

func TestRefreshTokenFormat(t *testing.T) {
	secret, err := newRefreshSecret()
	if err != nil || len(secret) < 40 {
		t.Fatalf("secret %q, %v", secret, err)
	}
	other, _ := newRefreshSecret()
	if secret == other {
		t.Fatal("two refresh secrets are equal")
	}
	for _, bad := range []string{"", "rt_", "rt_not-a-uuid.secret", "xx_0193e7a4-0000-7000-8000-000000000000.s", "rt_0193e7a4-0000-7000-8000-000000000000."} {
		if _, _, ok := parseRefreshToken(bad); ok {
			t.Errorf("parseRefreshToken(%q) accepted", bad)
		}
	}
}
