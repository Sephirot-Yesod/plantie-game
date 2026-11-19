package migrations

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	// Business time is a query parameter (see internal/platform/clock): SQL that reads the
	// database clock cannot be moved by the developer tools or by tests.
	databaseClock = regexp.MustCompile(`(?i)\b(now\s*\(\s*\)|current_timestamp|current_date|localtimestamp|clock_timestamp\s*\(|statement_timestamp\s*\(|transaction_timestamp\s*\()`)
	sqlComment    = regexp.MustCompile(`--[^\n]*`)
	fileName      = regexp.MustCompile(`^\d{5}_[a-z0-9_]+\.sql$`)
)

func TestQueriesNeverReadTheDatabaseClock(t *testing.T) {
	files, err := filepath.Glob("../queries/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("no query files found: %v", err)
	}
	for _, name := range files {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(sqlComment.ReplaceAllString(string(raw), ""), "\n") {
			if databaseClock.MatchString(line) {
				t.Errorf("%s:%d reads the database clock; pass the time as @now instead: %s", name, i+1, strings.TrimSpace(line))
			}
		}
	}
}

func TestMigrationsFollowTheRules(t *testing.T) {
	entries, err := fs.ReadDir(FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no migrations embedded")
	}
	for _, e := range entries {
		// Zero-padded names: sqlc reads the files in lexical order.
		if !fileName.MatchString(e.Name()) {
			t.Errorf("%s: migration files are named NNNNN_description.sql", e.Name())
		}
		raw, err := fs.ReadFile(FS, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		body := sqlComment.ReplaceAllString(string(raw), "")
		if databaseClock.MatchString(body) {
			t.Errorf("%s uses the database clock (for example DEFAULT now()); timestamps come from the application", e.Name())
		}
		if !strings.Contains(string(raw), "-- +goose Up") || !strings.Contains(string(raw), "-- +goose Down") {
			t.Errorf("%s needs both a '-- +goose Up' and a '-- +goose Down' section", e.Name())
		}
		// Whole seconds everywhere: it is the precision of the clock and of the wire format.
		for i, line := range strings.Split(body, "\n") {
			lower := strings.ToLower(line)
			if strings.Contains(lower, "timestamptz") && !strings.Contains(lower, "timestamptz(0)") &&
				!strings.Contains(lower, "function") && !strings.Contains(lower, "p_from") {
				t.Errorf("%s:%d: use timestamptz(0), not plain timestamptz: %s", e.Name(), i+1, strings.TrimSpace(line))
			}
		}
	}
}
