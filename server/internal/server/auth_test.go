package server_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/notify"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/testkit"
)

func requestCode(c *testkit.Client, email string) *testkit.Response {
	return c.Do(http.MethodPost, "/auth/code", map[string]any{"channel": "email", "identifier": email})
}

func verify(c *testkit.Client, challenge apigen.CodeChallenge, code string) *testkit.Response {
	return c.Do(http.MethodPost, "/auth/verify", map[string]any{"challenge_id": challenge.ChallengeId, "code": code})
}

func TestSignInCreatesAccountOnce(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()

	// The install registers itself first, with a language and time zone.
	c.Do(http.MethodPut, "/installations/"+c.InstallationID, map[string]any{
		"platform": "ios", "app_version": "1.0.0", "locale": "de-DE", "timezone": "Europe/Berlin",
	}).OK(200)

	var challenge apigen.CodeChallenge
	requestCode(c, "  Anna@Example.Test ").OK(200).Into(&challenge)
	if challenge.ResendAfterS != 60 || challenge.ExpiresInS != 600 || challenge.Channel != "email" {
		t.Errorf("challenge = %+v", challenge)
	}
	sent, ok := app.Outbox.Last("anna@example.test")
	if !ok || len(sent.Code) != 6 {
		t.Fatalf("no code recorded for the normalised address: %+v", sent)
	}

	var session apigen.Session
	verify(c, challenge, sent.Code).OK(200).Into(&session)
	if !session.IsNewUser {
		t.Error("first sign-in should create the account")
	}
	u := session.User
	if u.Email == nil || *u.Email != "anna@example.test" || u.Language != "de" || u.Timezone != "Europe/Berlin" || u.Status != "active" {
		t.Errorf("new user = %+v (email %v)", u, u.Email)
	}
	if session.Tokens.TokenType != "Bearer" || session.Tokens.ExpiresInS != 1800 {
		t.Errorf("tokens = %+v", session.Tokens)
	}

	// The code cannot be used twice.
	verify(c, challenge, sent.Code).Fails(400, "otp_invalid_or_expired")

	c.Token = session.Tokens.AccessToken
	var me apigen.Me
	c.Do(http.MethodGet, "/me", nil).OK(200).Into(&me)
	if me.User.Id != u.Id || me.Membership.IsVip || me.Membership.Tier != "free" || me.PointsBalance != 0 {
		t.Errorf("me = %+v", me)
	}
	if q := me.DiagnosisQuota; q.Limit != 5 || q.Remaining != 5 || q.Unlimited || q.Period != "2026-11" {
		t.Errorf("quota = %+v", q)
	}

	// Signing in again later finds the same account.
	app.Clock.Advance(2 * time.Minute)
	other := app.Client()
	if other.SignIn("anna@example.test") {
		t.Error("second sign-in must not create another account")
	}
	if other.UserID != u.Id {
		t.Errorf("second sign-in returned user %s, want %s", other.UserID, u.Id)
	}
}

func TestCodeResendCooldownAndExpiry(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()
	const email = "cooldown@example.test"

	var first apigen.CodeChallenge
	requestCode(c, email).OK(200).Into(&first)
	firstCode := app.CodeFor(email)

	// PRD FR-1: a new code only after 60 seconds.
	app.Clock.Advance(59 * time.Second)
	env := requestCode(c, email).Fails(429, "otp_cooldown")
	if testkit.Param(env, "retry_after_s") != float64(1) {
		t.Errorf("retry_after_s = %v, want 1", testkit.Param(env, "retry_after_s"))
	}
	if app.Outbox.Count(email) != 1 {
		t.Errorf("a refused request must not send anything; sent %d", app.Outbox.Count(email))
	}

	app.Clock.Advance(time.Second)
	var second apigen.CodeChallenge
	requestCode(c, email).OK(200).Into(&second)

	// The earlier code died with the resend.
	verify(c, first, firstCode).Fails(400, "otp_invalid_or_expired")

	// A code expires after ten minutes.
	app.Clock.Advance(10*time.Minute + time.Second)
	verify(c, second, app.CodeFor(email)).Fails(400, "otp_invalid_or_expired")
}

// PRD FR-1: lockout after five incorrect attempts, and it must hold under parallel guessing.
func TestFiveWrongCodesLockEvenInParallel(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()
	const email = "locked@example.test"

	var challenge apigen.CodeChallenge
	requestCode(c, email).OK(200).Into(&challenge)
	right := app.CodeFor(email)
	wrong := testkit.WrongCode(right)

	results := testkit.Parallel(20, func(int) *testkit.Response {
		res, err := c.Try(http.MethodPost, "/auth/verify", map[string]any{"challenge_id": challenge.ChallengeId, "code": wrong})
		if err != nil {
			return nil
		}
		return res
	})
	counts := map[string]int{}
	for _, r := range results {
		counts[r.Code()]++
	}
	// Exactly five guesses were compared: four "incorrect", the fifth triggers the lock.
	if counts["otp_incorrect"] != 4 || counts["otp_incorrect"]+counts["otp_locked"]+counts["otp_invalid_or_expired"] != 20 {
		t.Fatalf("outcomes of 20 parallel wrong guesses: %v", counts)
	}
	var attempts int
	if err := app.DB.Pool.QueryRow(t.Context(), `SELECT attempts FROM auth_otps WHERE identifier = $1`, "email:"+email).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 5 {
		t.Errorf("attempts = %d, want exactly 5", attempts)
	}

	// Locked: neither the right code nor a new code helps.
	env := verify(c, challenge, right).Fails(429, "otp_locked")
	if testkit.Param(env, "minutes") != float64(15) {
		t.Errorf("minutes = %v", testkit.Param(env, "minutes"))
	}
	app.Clock.Advance(2 * time.Minute)
	requestCode(c, email).Fails(429, "otp_locked")

	// After the lock a fresh code works.
	app.Clock.Advance(13*time.Minute + time.Second)
	var again apigen.CodeChallenge
	requestCode(c, email).OK(200).Into(&again)
	verify(c, again, app.CodeFor(email)).OK(200)
}

func TestWrongCodeReportsAttemptsLeft(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()
	const email = "typo@example.test"

	var challenge apigen.CodeChallenge
	requestCode(c, email).OK(200).Into(&challenge)
	right := app.CodeFor(email)
	env := verify(c, challenge, testkit.WrongCode(right)).Fails(400, "otp_incorrect")
	if testkit.Param(env, "attempts_left") != float64(4) {
		t.Errorf("attempts_left = %v", testkit.Param(env, "attempts_left"))
	}
	verify(c, challenge, right).OK(200)
}

func TestDailySendCap(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()
	c.InstallationID = "" // keep the per-install limiter out of this test
	const email = "many@example.test"

	for i := 0; i < 10; i++ {
		requestCode(c, email).OK(200)
		app.Clock.Advance(61 * time.Second)
	}
	requestCode(c, email).Fails(429, "otp_daily_limit")
	if app.Outbox.Count(email) != 10 {
		t.Errorf("sent %d codes, want 10", app.Outbox.Count(email))
	}
	app.Clock.Advance(24 * time.Hour)
	requestCode(c, email).OK(200)
}

func TestFailedDeliveryDoesNotBurnTheCooldown(t *testing.T) {
	app := testkit.NewApp(t, testkit.WithNotifier(notify.Failing{Err: errors.New("smtp down")}))
	c := app.Client()

	requestCode(c, "nomail@example.test").Fails(502, "delivery_failed")
	// Immediately retryable: the user never got a code.
	requestCode(c, "nomail@example.test").Fails(502, "delivery_failed")
}

func TestDisabledChannelAndBadIdentifiers(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()

	c.Do(http.MethodPost, "/auth/code", map[string]any{"channel": "phone", "identifier": "+4915112345678"}).Fails(400, "auth_method_disabled")
	for _, bad := range []string{"not-an-email", "a@b", "Name <a@b.co>", "a b@c.de", "a@.de"} {
		requestCode(c, bad).Fails(422, "identifier_invalid")
	}

	phones := testkit.NewApp(t, testkit.WithConfig(func(cfg *config.Config) {
		cfg.AuthPhoneEnabled = true
		cfg.SMSAllowedCountryCodes = []string{"49"}
	}))
	pc := phones.Client()
	pc.Do(http.MethodPost, "/auth/code", map[string]any{"channel": "phone", "identifier": "+49 151 1234-5678"}).OK(200)
	if m, ok := phones.Outbox.Last("+4915112345678"); !ok || m.Channel != notify.ChannelSMS {
		t.Errorf("SMS not recorded for the normalised number: %+v", m)
	}
	// Countries outside the allow-list are refused (SMS pumping).
	pc.Do(http.MethodPost, "/auth/code", map[string]any{"channel": "phone", "identifier": "+8613800138000"}).Fails(400, "auth_method_disabled")
	pc.Do(http.MethodPost, "/auth/code", map[string]any{"channel": "phone", "identifier": "0151 1234"}).Fails(422, "identifier_invalid")
}

func TestRefreshRotationToleratesRetriesAndDetectsReplay(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()
	c.SignIn("")
	r0 := c.RefreshToken

	refresh := func(token string) *testkit.Response {
		return c.Do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": token})
	}

	c.NoAutoRefresh = true
	app.Clock.Advance(10 * time.Minute)
	var t1 apigen.Tokens
	refresh(r0).OK(200).Into(&t1)
	if t1.RefreshToken == r0 {
		t.Fatal("refresh token did not rotate")
	}

	// A retry with the old token inside the grace period (lost response, two racing
	// refreshes) yields the same successor and keeps the session alive.
	app.Clock.Advance(30 * time.Second)
	var retry apigen.Tokens
	refresh(r0).OK(200).Into(&retry)
	if retry.RefreshToken != t1.RefreshToken {
		t.Errorf("retry returned a different refresh token")
	}
	c.Token = retry.AccessToken
	c.Do(http.MethodGet, "/me", nil).OK(200)

	// Parallel refreshes with the current token all end up with one and the same successor.
	results := testkit.Parallel(8, func(int) *testkit.Response {
		res, _ := c.Try(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": t1.RefreshToken})
		return res
	})
	successors := map[string]bool{}
	for _, r := range results {
		if r == nil || r.Status != 200 {
			t.Fatalf("parallel refresh failed: %+v", r)
		}
		var tk apigen.Tokens
		r.Into(&tk)
		successors[tk.RefreshToken] = true
	}
	if len(successors) != 1 {
		t.Fatalf("parallel refreshes produced %d different tokens", len(successors))
	}
	var t2 string
	for k := range successors {
		t2 = k
	}

	// After the grace period an old token is a replay: the session ends for everyone.
	app.Clock.Advance(2 * time.Minute)
	refresh(r0).Fails(401, "session_revoked")
	refresh(t2).Fails(401, "session_revoked")
	c.Do(http.MethodGet, "/me", nil).Fails(401, "session_revoked")

	refresh("garbage-token-that-is-long-enough").Fails(401, "refresh_token_invalid")
}

func TestAccessTokenExpiresAndLogoutRevokes(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()
	c.NoAutoRefresh = true
	c.SignIn("")

	app.Clock.Advance(29 * time.Minute)
	c.Do(http.MethodGet, "/me", nil).OK(200)
	app.Clock.Advance(2 * time.Minute)
	c.Do(http.MethodGet, "/me", nil).Fails(401, "token_expired")

	var tokens apigen.Tokens
	c.Do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": c.RefreshToken}).OK(200).Into(&tokens)
	c.Token, c.RefreshToken = tokens.AccessToken, tokens.RefreshToken
	c.Do(http.MethodGet, "/me", nil).OK(200)

	c.Do(http.MethodPost, "/auth/logout", nil).OK(204)
	c.Do(http.MethodGet, "/me", nil).Fails(401, "session_revoked")
	c.Do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": c.RefreshToken}).Fails(401, "session_revoked")

	// A token signed with another key, or mangled, is simply unauthorised.
	c.Token = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ4In0.invalid"
	c.Do(http.MethodGet, "/me", nil).Fails(401, "unauthorized")
}

func TestInstallationLinksOnSignInAndUnlinksOnLogout(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()

	var inst apigen.Installation
	c.Do(http.MethodPut, "/installations/"+c.InstallationID, map[string]any{"platform": "ios", "push_token": "abc123", "push_environment": "sandbox"}).OK(200).Into(&inst)
	if inst.Linked {
		t.Error("an anonymous install must not be linked")
	}
	c.SignIn("")
	c.Do(http.MethodPut, "/installations/"+c.InstallationID, map[string]any{"platform": "ios"}).OK(200).Into(&inst)
	if !inst.Linked {
		t.Error("install should be linked after sign-in")
	}

	// The same push token reported by a new install moves to it.
	second := app.Client()
	second.Do(http.MethodPut, "/installations/"+second.InstallationID, map[string]any{"platform": "ios", "push_token": "abc123"}).OK(200)
	var holders int
	if err := app.DB.Pool.QueryRow(t.Context(), `SELECT count(*) FROM installations WHERE push_token = 'abc123'`).Scan(&holders); err != nil || holders != 1 {
		t.Errorf("push token held by %d installs (err %v), want 1", holders, err)
	}

	c.Do(http.MethodPost, "/auth/logout", nil).OK(204)
	var linked bool
	if err := app.DB.Pool.QueryRow(t.Context(), `SELECT user_id IS NOT NULL FROM installations WHERE id = $1`, c.InstallationID).Scan(&linked); err != nil || linked {
		t.Errorf("install still linked after logout (err %v)", err)
	}

	c.Do(http.MethodPut, "/installations/not-a-uuid", map[string]any{"platform": "ios"}).Fails(422, "invalid_request")
}

func TestPerIPRateLimitOnCodes(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()
	c.InstallationID = ""

	for i := 0; i < 20; i++ {
		requestCode(c, "spray-"+string(rune('a'+i))+"@example.test").OK(200)
	}
	env := requestCode(c, "spray-z@example.test").Fails(429, "rate_limited")
	if testkit.Param(env, "retry_after_s") == nil {
		t.Error("retry_after_s missing")
	}
}
