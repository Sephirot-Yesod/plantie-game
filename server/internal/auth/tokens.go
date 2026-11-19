package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// accessClaims is the access token's payload. Nothing that can change (role, membership,
// language) is in the token: it only names the session, and the session is looked up on
// every request.
type accessClaims struct {
	SessionID string `json:"sid"`
	jwt.RegisteredClaims
}

var (
	errTokenExpired = errors.New("access token expired")
	errTokenInvalid = errors.New("access token invalid")
)

// newAccessToken signs a short-lived HS256 token for a session.
func (s *Service) newAccessToken(userID, sessionID uuid.UUID, now time.Time) (string, error) {
	claims := accessClaims{
		SessionID: sessionID.String(),
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(s.Cfg.AccessTokenTTL)),
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(s.Cfg.JWTSecretKey)
}

// parseAccessToken verifies signature, algorithm and expiry against the business clock.
func (s *Service) parseAccessToken(token string) (userID, sessionID uuid.UUID, err error) {
	var claims accessClaims
	_, err = jwt.ParseWithClaims(token, &claims,
		func(*jwt.Token) (any, error) { return s.Cfg.JWTSecretKey, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(s.Clock.Now),
	)
	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return uuid.Nil, uuid.Nil, errTokenExpired
		}
		return uuid.Nil, uuid.Nil, errTokenInvalid
	}
	userID, err1 := uuid.Parse(claims.Subject)
	sessionID, err2 := uuid.Parse(claims.SessionID)
	if err1 != nil || err2 != nil {
		return uuid.Nil, uuid.Nil, errTokenInvalid
	}
	return userID, sessionID, nil
}

// Refresh tokens look like "rt_<session id>.<secret>". Only sha256(secret) is stored.
const refreshPrefix = "rt_"

func newRefreshSecret() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func formatRefreshToken(sessionID uuid.UUID, secret string) string {
	return refreshPrefix + sessionID.String() + "." + secret
}

func parseRefreshToken(token string) (sessionID uuid.UUID, secret string, ok bool) {
	rest, found := strings.CutPrefix(token, refreshPrefix)
	if !found {
		return uuid.Nil, "", false
	}
	id, secret, found := strings.Cut(rest, ".")
	if !found || secret == "" {
		return uuid.Nil, "", false
	}
	sessionID, err := uuid.Parse(id)
	if err != nil {
		return uuid.Nil, "", false
	}
	return sessionID, secret, true
}

func hashSecret(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// nextRefreshSecret derives the successor of a refresh secret. Because it is a function of
// the current one, a client that retries a refresh whose response was lost (or two
// refreshes racing) gets the same new token instead of being signed out.
func (s *Service) nextRefreshSecret(sessionID uuid.UUID, currentHash []byte) string {
	mac := hmac.New(sha256.New, s.Cfg.AppSecret)
	mac.Write([]byte("refresh\x00"))
	mac.Write([]byte(sessionID.String()))
	mac.Write([]byte{0})
	mac.Write(currentHash)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// codeHMAC binds a code to its challenge and identifier.
func (s *Service) codeHMAC(challengeID uuid.UUID, identifier, code string) []byte {
	mac := hmac.New(sha256.New, s.Cfg.AppSecret)
	mac.Write([]byte("otp\x00"))
	mac.Write([]byte(challengeID.String()))
	mac.Write([]byte{0})
	mac.Write([]byte(identifier))
	mac.Write([]byte{0})
	mac.Write([]byte(code))
	return mac.Sum(nil)
}
