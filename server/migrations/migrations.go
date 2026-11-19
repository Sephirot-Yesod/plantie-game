// Package migrations embeds the SQL migrations and runs them with goose.
//
// `server migrate up` is the deploy step. The server itself never changes the
// schema (except with MIGRATE_ON_START in local/test) and refuses to start
// against a database it was not built for; see Check.
package migrations

import (
	"context"
	"embed"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// FS holds the migration files.
//
//go:embed *.sql
var FS embed.FS

func provider(pool *pgxpool.Pool, logger *slog.Logger) (*goose.Provider, func(), error) {
	sqlDB := stdlib.OpenDBFromPool(pool) // closing it does not close the pool
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		_ = sqlDB.Close()
		return nil, nil, err
	}
	opts := []goose.ProviderOption{goose.WithSessionLocker(locker)}
	if logger != nil {
		opts = append(opts, goose.WithSlog(logger))
	}
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, FS, opts...)
	if err != nil {
		_ = sqlDB.Close()
		return nil, nil, err
	}
	return p, func() { _ = sqlDB.Close() }, nil
}

// Up applies every pending migration and makes sure the reading partitions around now exist.
// It returns the names of the migrations it applied.
func Up(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger, now time.Time) ([]string, error) {
	p, closeDB, err := provider(pool, logger)
	if err != nil {
		return nil, err
	}
	defer closeDB()

	results, err := p.Up(ctx)
	if err != nil {
		return nil, fmt.Errorf("migrate up: %w", err)
	}
	applied := make([]string, 0, len(results))
	for _, r := range results {
		applied = append(applied, r.Source.Path)
	}
	if err := EnsurePartitions(ctx, pool, now); err != nil {
		return applied, err
	}
	return applied, nil
}

// StatusLine describes one migration.
type StatusLine struct {
	Version   int64
	Name      string
	Applied   bool
	AppliedAt time.Time
}

// Status lists all migrations and whether they are applied.
func Status(ctx context.Context, pool *pgxpool.Pool) ([]StatusLine, error) {
	p, closeDB, err := provider(pool, nil)
	if err != nil {
		return nil, err
	}
	defer closeDB()

	statuses, err := p.Status(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]StatusLine, 0, len(statuses))
	for _, s := range statuses {
		out = append(out, StatusLine{
			Version:   s.Source.Version,
			Name:      s.Source.Path,
			Applied:   s.State == goose.StateApplied,
			AppliedAt: s.AppliedAt,
		})
	}
	return out, nil
}

// Check is the start-up gate. It fails when migrations are pending, and when the database
// is newer than this build unless its version is listed in allowedNewer (used when rolling
// the binary back after a migration that the older build can live with).
func Check(ctx context.Context, pool *pgxpool.Pool, allowedNewer []int64) error {
	p, closeDB, err := provider(pool, nil)
	if err != nil {
		return err
	}
	defer closeDB()

	current, target, err := p.GetVersions(ctx)
	if err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	switch {
	case current < target:
		return fmt.Errorf("database schema is at version %d but this build needs %d: run `server migrate up` first", current, target)
	case current > target && !slices.Contains(allowedNewer, current):
		return fmt.Errorf("database schema is at version %d, newer than this build (%d): deploy a newer build, or list %d in DB_ALLOWED_SCHEMA_VERSIONS when rolling back", current, target, current)
	}
	pending, err := p.HasPending(ctx)
	if err != nil {
		return fmt.Errorf("check pending migrations: %w", err)
	}
	if pending && current <= target {
		return fmt.Errorf("database has unapplied migrations: run `server migrate up` first")
	}
	return nil
}

// EnsurePartitions creates the monthly reading partitions from two months before now to
// three months after (uploads may be up to 30 days old; the sweep runs daily).
func EnsurePartitions(ctx context.Context, pool *pgxpool.Pool, now time.Time) error {
	return EnsurePartitionsBetween(ctx, pool, now.AddDate(0, -2, 0), now.AddDate(0, 3, 0))
}

// EnsurePartitionsBetween creates the monthly reading partitions covering [from, to].
func EnsurePartitionsBetween(ctx context.Context, pool *pgxpool.Pool, from, to time.Time) error {
	if _, err := pool.Exec(ctx, `SELECT ensure_telemetry_partitions($1, $2)`, from, to); err != nil {
		return fmt.Errorf("ensure reading partitions: %w", err)
	}
	return nil
}
