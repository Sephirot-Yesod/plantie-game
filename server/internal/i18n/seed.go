package i18n

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

var keyPattern = regexp.MustCompile(`^[a-z0-9_.]{1,80}$`)

// SeedLocale is one entry of seed/i18n/locales.json. The first entry is the default.
type SeedLocale struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// SeedResult summarises what a seed run found.
type SeedResult struct {
	Locales  int
	Messages map[string]int // per locale, number of keys in the seed files
	Removed  int64          // seed rows deleted because their key left the files
}

// Seed loads the translation files into the database. It is safe to re-run: rows are
// upserted, text edited by operations (source = 'admin') is never overwritten, and seed
// rows whose key no longer exists in the files are removed.
//
// Files live under dir:
//
//	locales.json     languages, default first
//	<locale>.json    key -> text: UI text exported from the prototype (make i18n-export)
//	app.json         key -> {locale -> text}: hand-written UI text, mostly with {placeholders}
//	srv.json         key -> {locale -> text}: server-side text; every key starts with "srv."
//
// The hand-written tables must carry every language for every key, so a missing
// translation is a seed error rather than a silent English fallback.
func Seed(ctx context.Context, database *pg.DB, fsys fs.FS, dir string, now time.Time) (*SeedResult, error) {
	var locales []SeedLocale
	if err := readJSON(fsys, path.Join(dir, "locales.json"), &locales); err != nil {
		return nil, err
	}
	if len(locales) == 0 {
		return nil, fmt.Errorf("%s/locales.json lists no locales", dir)
	}
	perLocale, err := ReadSeedFiles(fsys, dir, locales)
	if err != nil {
		return nil, err
	}

	result := &SeedResult{Locales: len(locales), Messages: map[string]int{}}
	err = database.InTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		for i, l := range locales {
			if err := q.UpsertLocale(ctx, db.UpsertLocaleParams{
				Code: l.Code, Name: l.Name, IsDefault: false, SortOrder: int32(i),
			}); err != nil {
				return fmt.Errorf("upsert locale %s: %w", l.Code, err)
			}
			messages := perLocale[l.Code]
			keys := make([]string, 0, len(messages))
			for k := range messages {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if err := q.UpsertSeedMessage(ctx, db.UpsertSeedMessageParams{
					Locale: l.Code, Key: k, Value: messages[k], Now: now,
				}); err != nil {
					return fmt.Errorf("upsert %s/%s: %w", l.Code, k, err)
				}
			}
			removed, err := q.DeleteStaleSeedMessages(ctx, db.DeleteStaleSeedMessagesParams{Locale: l.Code, KeepKeys: keys})
			if err != nil {
				return fmt.Errorf("remove stale keys for %s: %w", l.Code, err)
			}
			result.Messages[l.Code] = len(keys)
			result.Removed += removed
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// ReadSeedFiles reads and validates the seed files and returns locale -> key -> text.
func ReadSeedFiles(fsys fs.FS, dir string, locales []SeedLocale) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	isLocale := map[string]bool{}
	for _, l := range locales {
		out[l.Code] = map[string]string{}
		isLocale[l.Code] = true
	}
	// key -> where it was defined. The per-language files count as one place, so the same
	// key may (and should) appear in each of them, but not also in a hand-written table.
	origin := map[string]string{}
	const perLanguageFiles = "the <locale>.json files"

	add := func(file, locale, key, text string) error {
		if !keyPattern.MatchString(key) {
			return fmt.Errorf("%s: key %q must match %s", file, key, keyPattern)
		}
		if (file == "srv.json") != strings.HasPrefix(key, ServerPrefix) {
			return fmt.Errorf("%s: key %q: the %q prefix is for srv.json, and srv.json holds nothing else", file, key, ServerPrefix)
		}
		place := file
		if isLocale[strings.TrimSuffix(file, ".json")] {
			place = perLanguageFiles
		}
		if prev, dup := origin[key]; dup && prev != place {
			return fmt.Errorf("key %q is defined in both %s and %s", key, prev, place)
		}
		origin[key] = place
		out[locale][key] = text
		return nil
	}

	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") || name == "locales.json" {
			continue
		}
		base := strings.TrimSuffix(name, ".json")
		if isLocale[base] { // flat file for one language
			var messages map[string]string
			if err := readJSON(fsys, path.Join(dir, name), &messages); err != nil {
				return nil, err
			}
			for k, v := range messages {
				if err := add(name, base, k, v); err != nil {
					return nil, err
				}
			}
			continue
		}
		var table map[string]map[string]string // key -> locale -> text
		if err := readJSON(fsys, path.Join(dir, name), &table); err != nil {
			return nil, err
		}
		for key, texts := range table {
			for _, l := range locales {
				text, ok := texts[l.Code]
				if !ok || text == "" {
					return nil, fmt.Errorf("%s: key %q has no %s text", name, key, l.Code)
				}
				if err := add(name, l.Code, key, text); err != nil {
					return nil, err
				}
			}
			for code := range texts {
				if !isLocale[code] {
					return nil, fmt.Errorf("%s: key %q has text for %q, which is not in locales.json", name, key, code)
				}
			}
		}
	}
	return out, nil
}

func readJSON(fsys fs.FS, name string, v any) error {
	raw, err := fs.ReadFile(fsys, name)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
