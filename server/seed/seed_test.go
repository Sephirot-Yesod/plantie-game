package seed

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/i18n"
)

func loadMessages(t *testing.T) ([]i18n.SeedLocale, map[string]map[string]string) {
	t.Helper()
	raw, err := fs.ReadFile(FS, "i18n/locales.json")
	if err != nil {
		t.Fatal(err)
	}
	var locales []i18n.SeedLocale
	if err := json.Unmarshal(raw, &locales); err != nil {
		t.Fatal(err)
	}
	messages, err := i18n.ReadSeedFiles(FS, "i18n", locales)
	if err != nil {
		t.Fatalf("seed files are not valid: %v", err)
	}
	return locales, messages
}

// PRD FR-11: five languages at launch, English first (the default and the fallback).
func TestFiveLanguagesWithTheSameKeys(t *testing.T) {
	locales, messages := loadMessages(t)
	var codes []string
	for _, l := range locales {
		codes = append(codes, l.Code)
	}
	if strings.Join(codes, ",") != "en,de,fr,es,zh" {
		t.Fatalf("locales = %v", codes)
	}
	english := messages["en"]
	if len(english) < 500 {
		t.Fatalf("only %d English keys", len(english))
	}
	for _, code := range codes[1:] {
		for key := range english {
			if _, ok := messages[code][key]; !ok {
				t.Errorf("%s: key %q is missing", code, key)
			}
		}
		for key := range messages[code] {
			if _, ok := english[key]; !ok {
				t.Errorf("%s: key %q has no English text", code, key)
			}
		}
	}
}

var placeholder = regexp.MustCompile(`\{[a-z_]+\}`)

func placeholders(text string) string {
	found := placeholder.FindAllString(text, -1)
	sort.Strings(found)
	return strings.Join(found, " ")
}

// A translation that drops or renames a {placeholder} would show a raw token to users.
func TestPlaceholdersMatchAcrossLanguages(t *testing.T) {
	locales, messages := loadMessages(t)
	for key, english := range messages["en"] {
		want := placeholders(english)
		for _, l := range locales[1:] {
			if got := placeholders(messages[l.Code][key]); got != want {
				t.Errorf("%s in %s uses placeholders [%s], English uses [%s]", key, l.Code, got, want)
			}
		}
	}
}

var codeConstant = regexp.MustCompile(`(?m)^\s*Code[A-Za-z0-9]+\s*=\s*"([a-z_]+)"`)

// Every error code the server can return has a text in every language, so `detail` is
// never an untranslated fallback.
func TestEveryErrorCodeHasAText(t *testing.T) {
	_, messages := loadMessages(t)
	codes := map[string]string{}
	err := filepath.WalkDir("../internal", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		if strings.Contains(path, "apigen") || strings.Contains(path, string(filepath.Separator)+"db"+string(filepath.Separator)) {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range codeConstant.FindAllStringSubmatch(string(raw), -1) {
			codes[m[1]] = path
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) < 25 {
		t.Fatalf("found only %d error codes in the source; the scan is broken", len(codes))
	}
	for code, where := range codes {
		if _, ok := messages["en"]["srv.error."+code]; !ok {
			t.Errorf("error code %q (%s) has no srv.error.%s text in seed/i18n/srv.json", code, where, code)
		}
	}
	// "request_cancelled" is produced without a constant.
	if _, ok := messages["en"]["srv.error.request_cancelled"]; !ok {
		t.Error("srv.error.request_cancelled is missing")
	}
}

func TestSpeciesSeed(t *testing.T) {
	_, messages := loadMessages(t)
	raw, err := fs.ReadFile(FS, "species.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Source     string                          `json:"source"`
		Categories map[string]map[string][]float64 `json:"categories"`
		Species    []struct {
			Key      string `json:"key"`
			Category string `json:"category"`
		} `json:"species"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Species) == 0 || file.Species[0].Key != "generic" {
		t.Fatalf("the first species must be the generic profile: %+v", file.Species)
	}
	for name, cat := range file.Categories {
		for _, metric := range []string{"temperature", "humidity", "soil_moisture"} {
			b := cat[metric]
			if len(b) != 4 || !(b[0] < b[1] && b[1] < b[2] && b[2] < b[3]) {
				t.Errorf("category %s, %s: bands must be four ascending numbers, got %v", name, metric, b)
			}
		}
	}
	seen := map[string]bool{}
	for _, sp := range file.Species {
		if seen[sp.Key] {
			t.Errorf("species %q is listed twice", sp.Key)
		}
		seen[sp.Key] = true
		if _, ok := file.Categories[sp.Category]; !ok {
			t.Errorf("species %q: unknown category %q", sp.Key, sp.Category)
		}
		if _, ok := messages["en"]["srv.species."+sp.Key]; !ok {
			t.Errorf("species %q has no name (srv.species.%s)", sp.Key, sp.Key)
		}
	}
}
