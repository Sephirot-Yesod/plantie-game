package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/account"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/events"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/i18n"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/notify"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/ratelimit"
)

// Abuse limits on top of the per-identifier rules (cooldown, lock, daily cap).
var (
	limitCodePerIP           = ratelimit.Rule{Max: 20, Window: time.Hour}
	limitCodePerInstallation = ratelimit.Rule{Max: 10, Window: time.Hour}
	limitVerifyPerIP         = ratelimit.Rule{Max: 60, Window: time.Hour}
)

// sendWindow is the period of the daily send cap.
const sendWindow = 24 * time.Hour

// Service implements sign-in and sessions.
type Service struct {
	DB       *pg.DB
	Clock    clock.Clock
	Cfg      *config.Config
	Catalog  *i18n.Catalog
	Notifier notify.Notifier
	Limiter  *ratelimit.Limiter
	Log      *slog.Logger
}

// Challenge is what the client needs to submit a code.
type Challenge struct {
	ID          uuid.UUID
	Channel     string
	ExpiresIn   time.Duration
	ResendAfter time.Duration
}

// RequestCode sends a sign-in code. The answer does not depend on whether an account
// exists, so it cannot be used to find out who is registered.
func (s *Service) RequestCode(ctx context.Context, channel, rawIdentifier string) (*Challenge, error) {
	id, err := Normalise(s.Cfg, channel, rawIdentifier)
	if err != nil {
		return nil, err
	}
	info := httpx.Info(ctx)
	if info.ClientIP != "" {
		if err := s.Limiter.Allow(ctx, "otp:ip:"+info.ClientIP, limitCodePerIP, httpx.CodeRateLimited); err != nil {
			return nil, err
		}
	}
	if info.InstallationID != nil {
		if err := s.Limiter.Allow(ctx, "otp:inst:"+info.InstallationID.String(), limitCodePerInstallation, httpx.CodeRateLimited); err != nil {
			return nil, err
		}
	}

	now := s.Clock.Now()
	code, err := randomCode()
	if err != nil {
		return nil, httpx.Internal(err)
	}
	challengeID := uuid.New() // random: a challenge id must not be guessable from the time
	q := s.DB.Q()

	_, err = q.IssueOTP(ctx, db.IssueOTPParams{
		Identifier:     id.Key(),
		ChallengeID:    challengeID,
		CodeHmac:       s.codeHMAC(challengeID, id.Key(), code),
		ExpiresAt:      now.Add(s.Cfg.OTPTTL),
		Now:            now,
		WindowCutoff:   now.Add(-sendWindow),
		CooldownCutoff: now.Add(-s.Cfg.OTPResendAfter),
		MaxSends:       int32(s.Cfg.OTPMaxSendsPerDay),
	})
	if pg.NoRows(err) {
		return nil, s.whyNotIssued(ctx, q, id, now)
	}
	if err != nil {
		return nil, httpx.Internal(err)
	}

	if err := s.Notifier.Send(ctx, s.codeMessage(ctx, id, code)); err != nil {
		// The code never reached the user: void it and do not count the attempt, so they can
		// ask again straight away.
		if expErr := q.ExpireOTP(ctx, db.ExpireOTPParams{
			ChallengeID: challengeID, Now: now, CooldownCutoff: now.Add(-s.Cfg.OTPResendAfter),
		}); expErr != nil {
			s.Log.Error("could not void an undelivered code", "err", expErr)
		}
		return nil, httpx.Err(http.StatusBadGateway, CodeDeliveryFailed).Because(err)
	}

	return &Challenge{ID: challengeID, Channel: id.Channel, ExpiresIn: s.Cfg.OTPTTL, ResendAfter: s.Cfg.OTPResendAfter}, nil
}

// whyNotIssued explains a refused send: lock, cooldown or daily cap, in that order.
func (s *Service) whyNotIssued(ctx context.Context, q *db.Queries, id Identifier, now time.Time) error {
	row, err := q.GetOTP(ctx, id.Key())
	if err != nil {
		return httpx.Internal(fmt.Errorf("code refused but no row found: %w", err))
	}
	if row.LockedUntil != nil && row.LockedUntil.After(now) {
		return lockedError(*row.LockedUntil, now)
	}
	if wait := row.LastSentAt.Add(s.Cfg.OTPResendAfter).Sub(now); wait > 0 {
		return httpx.RateLimited(CodeOTPCooldown, int(wait.Seconds()))
	}
	return httpx.RateLimited(CodeOTPDailyLimit, int(row.WindowStartedAt.Add(sendWindow).Sub(now).Seconds()))
}

func lockedError(until, now time.Time) *httpx.APIError {
	wait := until.Sub(now)
	minutes := int(wait.Minutes())
	if wait%time.Minute != 0 {
		minutes++
	}
	return httpx.RateLimited(CodeOTPLocked, int(wait.Seconds())).With("minutes", minutes)
}

func (s *Service) codeMessage(ctx context.Context, id Identifier, code string) notify.Message {
	locale := httpx.Locale(ctx)
	params := map[string]any{"code": code, "minutes": int(s.Cfg.OTPTTL.Minutes())}
	if id.Channel == ChannelPhone {
		return notify.Message{
			Channel: notify.ChannelSMS, To: id.Value, Code: code,
			Body: s.Catalog.Text(locale, "srv.sms.otp", params),
		}
	}
	return notify.Message{
		Channel: notify.ChannelEmail, To: id.Value, Code: code,
		Subject: s.Catalog.Text(locale, "srv.email.otp.subject", params),
		Body:    s.Catalog.Text(locale, "srv.email.otp.body", params),
	}
}

func randomCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

// SignIn is the result of a successful verification.
type SignIn struct {
	Tokens    Tokens
	User      db.User
	IsNewUser bool
}

// Tokens is an access token with its refresh token.
type Tokens struct {
	AccessToken  string
	ExpiresIn    time.Duration
	RefreshToken string
}

// VerifyCode checks a code and, when it is right, signs the user in, creating the account
// on first use.
func (s *Service) VerifyCode(ctx context.Context, challengeID uuid.UUID, code string) (*SignIn, error) {
	info := httpx.Info(ctx)
	if info.ClientIP != "" {
		if err := s.Limiter.Allow(ctx, "verify:ip:"+info.ClientIP, limitVerifyPerIP, httpx.CodeRateLimited); err != nil {
			return nil, err
		}
	}
	now := s.Clock.Now()
	q := s.DB.Q()

	// Spend one attempt first, atomically; only then compare. Twenty parallel guesses
	// therefore get exactly OTP_MAX_ATTEMPTS comparisons between them.
	attempt, err := q.CountOTPAttempt(ctx, db.CountOTPAttemptParams{
		ChallengeID: challengeID, Now: now, MaxAttempts: int32(s.Cfg.OTPMaxAttempts),
	})
	if pg.NoRows(err) {
		if row, lookupErr := q.GetOTPByChallenge(ctx, challengeID); lookupErr == nil && row.LockedUntil != nil && row.LockedUntil.After(now) {
			return nil, lockedError(*row.LockedUntil, now)
		}
		return nil, httpx.Err(http.StatusBadRequest, CodeOTPInvalidOrExpired)
	}
	if err != nil {
		return nil, httpx.Internal(err)
	}

	if !hmac.Equal(attempt.CodeHmac, s.codeHMAC(challengeID, attempt.Identifier, code)) {
		left := s.Cfg.OTPMaxAttempts - int(attempt.Attempts)
		if left <= 0 {
			until := now.Add(s.Cfg.OTPLockDuration)
			if err := q.LockOTP(ctx, db.LockOTPParams{ChallengeID: challengeID, LockedUntil: until, Now: now}); err != nil {
				return nil, httpx.Internal(err)
			}
			return nil, lockedError(until, now)
		}
		return nil, httpx.Err(http.StatusBadRequest, CodeOTPIncorrect).With("attempts_left", left)
	}

	identifier, err := parseKey(attempt.Identifier)
	if err != nil {
		return nil, httpx.Internal(err)
	}

	result := &SignIn{}
	var sessionID uuid.UUID
	var refreshSecret string
	err = s.DB.InTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		consumed, err := q.ConsumeOTP(ctx, db.ConsumeOTPParams{ChallengeID: challengeID, Now: now})
		if err != nil {
			return err
		}
		if consumed == 0 { // the same right code submitted twice at once
			return httpx.Err(http.StatusBadRequest, CodeOTPInvalidOrExpired)
		}

		user, isNew, err := s.findOrCreateUser(ctx, tx, identifier, info, now)
		if err != nil {
			return err
		}
		result.User, result.IsNewUser = user, isNew

		// Link the install first: the session row refers to it.
		if info.InstallationID != nil {
			if err := q.LinkInstallation(ctx, db.LinkInstallationParams{ID: *info.InstallationID, UserID: user.ID, Now: now}); err != nil {
				return err
			}
		}
		sessionID = uuid.Must(uuid.NewV7())
		if refreshSecret, err = newRefreshSecret(); err != nil {
			return err
		}
		absolute := now.Add(s.Cfg.RefreshAbsoluteTTL)
		var ip *string
		if info.ClientIP != "" {
			ip = &info.ClientIP
		}
		if err := q.CreateSession(ctx, db.CreateSessionParams{
			ID: sessionID, UserID: user.ID, RefreshHash: hashSecret(refreshSecret),
			ExpiresAt: minTime(now.Add(s.Cfg.RefreshIdleTTL), absolute), AbsoluteExpiresAt: absolute,
			InstallationID: info.InstallationID, Ip: ip, Now: now,
		}); err != nil {
			return err
		}
		if err := q.TouchUserSeen(ctx, db.TouchUserSeenParams{ID: user.ID, Now: now}); err != nil {
			return err
		}
		name := events.SignedIn
		if isNew {
			name = events.UserRegistered
		}
		return events.Emit(ctx, q, name, &user.ID, info.InstallationID, map[string]any{"channel": identifier.Channel}, now)
	})
	if err != nil {
		var ae *httpx.APIError
		if errors.As(err, &ae) {
			return nil, ae
		}
		return nil, httpx.Internal(err)
	}

	access, err := s.newAccessToken(result.User.ID, sessionID, now)
	if err != nil {
		return nil, httpx.Internal(err)
	}
	result.Tokens = Tokens{AccessToken: access, ExpiresIn: s.Cfg.AccessTokenTTL, RefreshToken: formatRefreshToken(sessionID, refreshSecret)}
	return result, nil
}

func parseKey(key string) (Identifier, error) {
	for _, channel := range []string{ChannelEmail, ChannelPhone} {
		if len(key) > len(channel)+1 && key[:len(channel)+1] == channel+":" {
			return Identifier{Channel: channel, Value: key[len(channel)+1:]}, nil
		}
	}
	return Identifier{}, fmt.Errorf("unexpected identifier key %q", key)
}

func (s *Service) findOrCreateUser(ctx context.Context, tx pgx.Tx, id Identifier, info *httpx.RequestInfo, now time.Time) (db.User, bool, error) {
	q := db.New(tx)
	var (
		user db.User
		err  error
	)
	if id.Channel == ChannelEmail {
		user, err = q.FindUserByEmailForUpdate(ctx, id.Value)
	} else {
		user, err = q.FindUserByPhoneForUpdate(ctx, id.Value)
	}
	if err == nil {
		return user, false, nil
	}
	if !pg.NoRows(err) {
		return db.User{}, false, err
	}

	// A new account starts with the language and time zone of the install that created it.
	language, timezone := info.Locale(), "UTC"
	if info.InstallationID != nil {
		if inst, err := q.GetInstallation(ctx, *info.InstallationID); err == nil {
			if inst.Locale != nil {
				if code, ok := s.Catalog.Match(*inst.Locale); ok {
					language = code
				}
			}
			if inst.Timezone != nil && account.ValidTimezone(*inst.Timezone) {
				timezone = *inst.Timezone
			}
		}
	}
	params := db.CreateUserParams{ID: uuid.Must(uuid.NewV7()), Language: language, Timezone: timezone, Now: now}
	if id.Channel == ChannelEmail {
		params.Email = &id.Value
	} else {
		params.Phone = &id.Value
	}
	appleToken := uuid.New()
	params.AppleAppAccountToken = &appleToken

	// The invite code is random; on the very rare collision, try another. Each attempt runs
	// in a savepoint so a unique violation does not poison the outer transaction.
	for attempt := 0; ; attempt++ {
		code, err := newInviteCode()
		if err != nil {
			return db.User{}, false, err
		}
		params.InviteCode = &code
		err = pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
			var err error
			user, err = db.New(sp).CreateUser(ctx, params)
			return err
		})
		if err == nil {
			return user, true, nil
		}
		if pg.IsCode(err, pg.CodeUniqueViolation) && pg.ConstraintName(err) == "users_invite_code_key" && attempt < 4 {
			continue
		}
		return db.User{}, false, err
	}
}

// inviteAlphabet leaves out characters that are easy to confuse (0/O, 1/I/L).
const inviteAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

func newInviteCode() (string, error) {
	out := make([]byte, 8)
	max := big.NewInt(int64(len(inviteAlphabet)))
	for i := range out {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		out[i] = inviteAlphabet[n.Int64()]
	}
	return string(out), nil
}

// Refresh rotates the refresh token and returns a new access token.
//
//   - The current token: rotate. The successor is derived from it (see nextRefreshSecret).
//   - The previous token within the grace period: answer with the same successor and change
//     nothing. This is a client retrying after a lost response, or two refreshes racing.
//   - Anything else that names the session: someone is replaying an old token. The session
//     is revoked, which signs out both the thief and the owner.
func (s *Service) Refresh(ctx context.Context, token string) (*Tokens, error) {
	sessionID, secret, ok := parseRefreshToken(token)
	if !ok {
		return nil, httpx.Err(http.StatusUnauthorized, CodeRefreshTokenInvalid)
	}
	presented := hashSecret(secret)
	now := s.Clock.Now()

	var (
		tokens  *Tokens
		apiErr  *httpx.APIError
		session db.Session
	)
	err := s.DB.InTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		var err error
		session, err = q.LockSession(ctx, sessionID)
		if pg.NoRows(err) {
			apiErr = httpx.Err(http.StatusUnauthorized, CodeRefreshTokenInvalid)
			return nil
		}
		if err != nil {
			return err
		}
		user, err := q.GetUser(ctx, session.UserID)
		if err != nil {
			return err
		}
		switch {
		case session.RevokedAt != nil:
			apiErr = httpx.Err(http.StatusUnauthorized, CodeSessionRevoked)
			return nil
		case user.Status == account.StatusDeleted, !now.Before(session.ExpiresAt), !now.Before(session.AbsoluteExpiresAt):
			apiErr = httpx.Err(http.StatusUnauthorized, CodeRefreshTokenInvalid)
			return nil
		}

		next := s.nextRefreshSecret(sessionID, presented)
		switch {
		case hmac.Equal(presented, session.RefreshHash):
			if err := q.RotateSession(ctx, db.RotateSessionParams{
				ID: sessionID, RefreshHash: hashSecret(next), Now: now,
				ExpiresAt: minTime(now.Add(s.Cfg.RefreshIdleTTL), session.AbsoluteExpiresAt),
			}); err != nil {
				return err
			}
			if err := q.TouchUserSeen(ctx, db.TouchUserSeenParams{ID: session.UserID, Now: now}); err != nil {
				return err
			}
		case session.PrevRefreshHash != nil && hmac.Equal(presented, session.PrevRefreshHash) &&
			session.RotatedAt != nil && now.Sub(*session.RotatedAt) <= s.Cfg.RefreshReuseGrace:
			// Same successor as the first time; nothing to write.
		default:
			reason := "refresh_reuse"
			if _, err := q.RevokeSession(ctx, db.RevokeSessionParams{ID: sessionID, Now: now, Reason: reason}); err != nil {
				return err
			}
			s.Log.Warn("refresh token replayed; session revoked", "session_id", sessionID.String(), "user_id", session.UserID.String())
			apiErr = httpx.Err(http.StatusUnauthorized, CodeSessionRevoked)
			return nil
		}

		access, err := s.newAccessToken(session.UserID, sessionID, now)
		if err != nil {
			return err
		}
		tokens = &Tokens{AccessToken: access, ExpiresIn: s.Cfg.AccessTokenTTL, RefreshToken: formatRefreshToken(sessionID, next)}
		return nil
	})
	if err != nil {
		return nil, httpx.Internal(err)
	}
	if apiErr != nil {
		return nil, apiErr
	}
	return tokens, nil
}

// Logout ends the session of the current request and detaches its install from the
// account, so nothing more is pushed to this phone for it.
func (s *Service) Logout(ctx context.Context, p *httpx.Principal) error {
	now := s.Clock.Now()
	reason := "logout"
	err := s.DB.InTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		session, err := q.LockSession(ctx, p.SessionID)
		if err != nil {
			return err
		}
		if _, err := q.RevokeSession(ctx, db.RevokeSessionParams{ID: p.SessionID, Now: now, Reason: reason}); err != nil {
			return err
		}
		if session.InstallationID != nil {
			return q.UnlinkInstallation(ctx, db.UnlinkInstallationParams{ID: *session.InstallationID, UserID: p.UserID})
		}
		return nil
	})
	if err != nil && !pg.NoRows(err) {
		return httpx.Internal(err)
	}
	return nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
