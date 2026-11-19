// Package scheduler runs the background sweeps (retention, clean-up, partition upkeep).
//
// A sweep is an idempotent function that looks for work that is due according to the
// business clock and does it. Sweeps run in the API process by default (SCHEDULER_ENABLED),
// and can be run once from the command line (`server sweep <name>`). Running several
// instances is safe: a PostgreSQL advisory lock makes sure one instance runs a given sweep
// at a time, and every sweep tolerates being repeated.
package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// Sweep is one periodic job.
type Sweep struct {
	Name string
	// Every is how often the sweep is attempted, in real time. What is due is decided
	// inside Run from the business time it is given.
	Every time.Duration
	// Run does the work and returns a short summary for the log.
	Run func(ctx context.Context, now time.Time) (string, error)
}

// Runner owns the registered sweeps.
type Runner struct {
	DB    *pg.DB
	Clock clock.Clock
	Log   *slog.Logger

	sweeps map[string]Sweep
}

// New returns an empty runner.
func New(db *pg.DB, clk clock.Clock, log *slog.Logger) *Runner {
	return &Runner{DB: db, Clock: clk, Log: log, sweeps: map[string]Sweep{}}
}

// Register adds a sweep.
func (r *Runner) Register(s Sweep) { r.sweeps[s.Name] = s }

// Names lists the registered sweeps.
func (r *Runner) Names() []string {
	names := make([]string, 0, len(r.sweeps))
	for name := range r.sweeps {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ErrBusy means another instance holds the sweep's lock right now.
var ErrBusy = fmt.Errorf("sweep is already running elsewhere")

// RunOnce runs one sweep now and returns its summary.
func (r *Runner) RunOnce(ctx context.Context, name string) (string, error) {
	sweep, ok := r.sweeps[name]
	if !ok {
		return "", fmt.Errorf("unknown sweep %q (have: %v)", name, r.Names())
	}

	// Session-level advisory lock on a dedicated connection, released when done.
	conn, err := r.DB.Pool.Acquire(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, "sweep:"+name).Scan(&locked); err != nil {
		return "", err
	}
	if !locked {
		return "", ErrBusy
	}
	defer func() {
		// A fresh context: the lock must be released even when ctx was cancelled.
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(hashtext($1))`, "sweep:"+name)
	}()

	started := time.Now()
	summary, err := sweep.Run(ctx, r.Clock.Now())
	if err != nil {
		r.Log.Error("sweep failed", "sweep", name, "err", err, "duration_ms", time.Since(started).Milliseconds())
		return "", err
	}
	r.Log.Info("sweep done", "sweep", name, "summary", summary, "duration_ms", time.Since(started).Milliseconds())
	return summary, nil
}

// Start runs every sweep once and then on its interval until ctx ends.
func (r *Runner) Start(ctx context.Context) {
	for _, name := range r.Names() {
		go r.loop(ctx, r.sweeps[name])
	}
}

func (r *Runner) loop(ctx context.Context, sweep Sweep) {
	ticker := time.NewTicker(sweep.Every)
	defer ticker.Stop()
	for {
		// Failures are logged by RunOnce; the next tick simply tries again.
		_, _ = r.RunOnce(ctx, sweep.Name)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
