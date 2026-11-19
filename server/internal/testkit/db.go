// Package testkit is the shared test harness: a fresh PostgreSQL database per test and
// the whole server on a fake clock, driven over real HTTP with every response checked
// against the OpenAPI contract.
package testkit

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/migrations"
	"github.com/Sephirot-Yesod/plantie-game/server/seed"
)

// EnvDatabaseURL names the variable with an administrative connection URL (any database
// on the test server; the user must be allowed to create databases). `make test-int` and
// `make qa` set it to the local Postgres. Without it, database tests are skipped.
const EnvDatabaseURL = "TEST_DATABASE_URL"

// templateRevision is bumped when the way a template is built changes without the
// migrations or seed files changing.
const templateRevision = "1"

var (
	templateOnce sync.Once
	templateName string
	templateErr  error
)

// DB returns a migrated and seeded database that belongs to this test alone. It is cloned
// from a template (built once per change of migrations or seed data) in a few tens of
// milliseconds and dropped when the test ends.
func DB(t testing.TB) *pg.DB {
	t.Helper()
	adminURL := os.Getenv(EnvDatabaseURL)
	if adminURL == "" {
		t.Skipf("%s is not set; skipping database test (use `make test-int`)", EnvDatabaseURL)
	}
	ctx := context.Background()

	templateOnce.Do(func() { templateName, templateErr = ensureTemplate(ctx, adminURL) })
	if templateErr != nil {
		t.Fatalf("prepare test database template: %v", templateErr)
	}

	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	name := "plantie_test_" + hex.EncodeToString(suffix[:])
	if err := adminExec(ctx, adminURL, fmt.Sprintf(`CREATE DATABASE %s TEMPLATE %s`, name, templateName)); err != nil {
		t.Fatalf("create test database: %v", err)
	}
	pool, err := pg.Open(ctx, withDatabase(adminURL, name), 12)
	if err != nil {
		t.Fatalf("connect to test database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		if err := adminExec(context.Background(), adminURL, fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, name)); err != nil {
			t.Logf("drop test database %s: %v", name, err)
		}
	})
	return pg.New(pool)
}

// ensureTemplate builds (once) a database with all migrations and seed data applied and
// returns its name. The name contains a hash of the migrations and seed files, so a schema
// change gets a new template and older ones are removed.
func ensureTemplate(ctx context.Context, adminURL string) (string, error) {
	hash, err := contentHash(migrations.FS, seed.FS)
	if err != nil {
		return "", err
	}
	name := "plantie_tmpl_" + hash

	conn, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return "", err
	}
	defer conn.Close(ctx)

	// Test binaries of different packages run at the same time; build the template once.
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtext('plantie_game_test_template'))`); err != nil {
		return "", err
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtext('plantie_game_test_template'))`) //nolint:errcheck

	var exists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&exists); err != nil {
		return "", err
	}
	if exists {
		return name, nil
	}

	// Build under a temporary name and rename, so a crash never leaves a half-built template.
	building := name + "_wip"
	for _, stmt := range []string{
		fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, building),
		fmt.Sprintf(`CREATE DATABASE %s`, building),
	} {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			return "", err
		}
	}
	if err := buildTemplate(ctx, withDatabase(adminURL, building)); err != nil {
		_, _ = conn.Exec(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, building))
		return "", err
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf(`ALTER DATABASE %s RENAME TO %s`, building, name)); err != nil {
		return "", err
	}

	// Remove templates of earlier schema versions.
	rows, err := conn.Query(ctx, `SELECT datname FROM pg_database WHERE datname LIKE 'plantie_tmpl_%' AND datname <> $1`, name)
	if err != nil {
		return "", err
	}
	old, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", err
	}
	for _, stale := range old {
		_, _ = conn.Exec(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, pgx.Identifier{stale}.Sanitize()))
	}
	return name, nil
}

func buildTemplate(ctx context.Context, url string) error {
	pool, err := pg.Open(ctx, url, 4)
	if err != nil {
		return err
	}
	defer pool.Close()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := migrations.Up(ctx, pool, quiet, now); err != nil {
		return err
	}
	return seed.Apply(ctx, pg.New(pool), quiet, now)
}

func contentHash(filesystems ...fs.FS) (string, error) {
	h := sha256.New()
	h.Write([]byte(templateRevision))
	for _, fsys := range filesystems {
		var names []string
		err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				names = append(names, path)
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		sort.Strings(names)
		for _, name := range names {
			raw, err := fs.ReadFile(fsys, name)
			if err != nil {
				return "", err
			}
			h.Write([]byte(name))
			h.Write([]byte{0})
			h.Write(raw)
			h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:12], nil
}

func adminExec(ctx context.Context, adminURL, stmt string) error {
	conn, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, stmt)
	return err
}

// withDatabase returns the connection URL with its database replaced.
func withDatabase(rawURL, database string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	u.Path = "/" + database
	return u.String()
}
