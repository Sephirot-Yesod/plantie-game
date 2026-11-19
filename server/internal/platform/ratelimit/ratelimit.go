// Package ratelimit is a small fixed-window limiter backed by PostgreSQL, so that limits
// hold across instances without another piece of infrastructure.
package ratelimit

import (
	"context"
	"net/http"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// Limiter counts hits per key and window.
type Limiter struct {
	DB    *pg.DB
	Clock clock.Clock
}

// Rule allows Max hits per Window.
type Rule struct {
	Max    int
	Window time.Duration
}

// Allow counts one hit for key. When the limit is exceeded it returns a 429 APIError with
// the given code and the seconds until the window ends.
func (l *Limiter) Allow(ctx context.Context, key string, rule Rule, code string) error {
	now := l.Clock.Now()
	windowStart := now.Truncate(rule.Window)
	count, err := l.DB.Q().HitRateLimit(ctx, db.HitRateLimitParams{Key: key, WindowStart: windowStart})
	if err != nil {
		return httpx.Internal(err)
	}
	if int(count) > rule.Max {
		retry := int(windowStart.Add(rule.Window).Sub(now).Seconds())
		return httpx.RateLimited(code, retry)
	}
	return nil
}

// Exceeded reports whether err is a rate-limit error.
func Exceeded(err error) bool {
	ae := httpx.AsAPIError(err)
	return ae.Status == http.StatusTooManyRequests
}
