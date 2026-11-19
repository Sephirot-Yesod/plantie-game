package server

import (
	"context"
	"fmt"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/scheduler"
	"github.com/Sephirot-Yesod/plantie-game/server/migrations"
)

// Sweep names.
const (
	SweepEnsurePartitions = "ensure_partitions"
	SweepCleanupAuth      = "cleanup_auth"
	SweepPurgeAccounts    = "purge_accounts"
	SweepPurgePlants      = "purge_plants"
)

// Sweeps returns the background jobs of this build. They are registered with the
// scheduler by the caller (the server, the `sweep` command, the developer tools).
func (a *App) Sweeps() []scheduler.Sweep {
	d := a.Deps
	sweeps := []scheduler.Sweep{
		{
			// Readings are stored in monthly partitions; keep the months around now in place.
			Name:  SweepEnsurePartitions,
			Every: 6 * time.Hour,
			Run: func(ctx context.Context, now time.Time) (string, error) {
				return "partitions present", migrations.EnsurePartitions(ctx, d.DB.Pool, now)
			},
		},
		{
			// Sign-in leftovers: spent codes, old rate-limit windows, dead sessions.
			Name:  SweepCleanupAuth,
			Every: time.Hour,
			Run: func(ctx context.Context, now time.Time) (string, error) {
				q := d.DB.Q()
				codes, err := q.DeleteStaleOTPs(ctx, now.Add(-48*time.Hour))
				if err != nil {
					return "", err
				}
				windows, err := q.DeleteOldRateLimits(ctx, now.Add(-48*time.Hour))
				if err != nil {
					return "", err
				}
				sessions, err := q.DeleteDeadSessions(ctx, now.Add(-30*24*time.Hour))
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("codes=%d rate_windows=%d sessions=%d", codes, windows, sessions), nil
			},
		},
		{
			// Stage two of account deletion: erase accounts whose grace period has passed.
			Name:  SweepPurgeAccounts,
			Every: time.Hour,
			Run: func(ctx context.Context, now time.Time) (string, error) {
				n, err := a.Account.PurgeDue(ctx, now)
				return fmt.Sprintf("accounts=%d", n), err
			},
		},
	}
	sweeps = append(sweeps, scheduler.Sweep{
		// Plants hidden by an unbind are deleted, with their readings and reports, once the
		// retention period for re-binding has passed (UNBIND_RETENTION_DAYS).
		Name:  SweepPurgePlants,
		Every: time.Hour,
		Run: func(ctx context.Context, now time.Time) (string, error) {
			n, err := d.DB.Q().DeletePlantsDueForPurge(ctx, now)
			return fmt.Sprintf("plants=%d", n), err
		},
	})
	return sweeps
}
