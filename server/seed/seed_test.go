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

	"github.com/Sephirot-Yesod/plantie-game/server/internal/assess"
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

// seed/species.json is generated from plantie's plant catalogue (cmd/speciesimport). These
// checks hold for any regeneration: what the database constraints and the API rely on.
func TestSpeciesSeed(t *testing.T) {
	_, messages := loadMessages(t)
	raw, err := fs.ReadFile(FS, "species.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Source  string `json:"source"`
		Species []struct {
			Key         string    `json:"key"`
			Rank        string    `json:"rank"`
			LatinName   string    `json:"latin_name"`
			WaterNeeds  string    `json:"water_needs"`
			Temperature []float64 `json:"temperature"`
			VPD         []float64 `json:"vpd"`
			Humidity    []float64 `json:"humidity"`
			Soil        []float64 `json:"soil_moisture"`
		} `json:"species"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if file.Source == "" || len(file.Species) < 1000 || file.Species[0].Key != "generic" || file.Species[0].Rank != "generic" {
		t.Fatalf("source %q, %d plant types, first %+v", file.Source, len(file.Species), file.Species[0])
	}
	keyShape := regexp.MustCompile(`^[a-z0-9_]{1,40}$`)
	increasing := func(b []float64) bool { return len(b) == 4 && b[0] < b[1] && b[1] < b[2] && b[2] < b[3] }
	seen := map[string]bool{}
	for _, sp := range file.Species {
		if seen[sp.Key] || !keyShape.MatchString(sp.Key) {
			t.Errorf("plant type %q: listed twice, or not a valid key", sp.Key)
		}
		seen[sp.Key] = true
		if sp.Rank != "generic" && sp.Rank != "genus" && sp.Rank != "species" {
			t.Errorf("%s: rank %q", sp.Key, sp.Rank)
		}
		if sp.Rank != "generic" && sp.LatinName == "" {
			t.Errorf("%s: no Latin name", sp.Key)
		}
		if sp.WaterNeeds != "low" && sp.WaterNeeds != "medium" && sp.WaterNeeds != "high" {
			t.Errorf("%s: water_needs %q", sp.Key, sp.WaterNeeds)
		}
		if !increasing(sp.Temperature) || !increasing(sp.VPD) || sp.VPD[0] <= 0 {
			t.Errorf("%s: temperature %v or vpd %v does not increase", sp.Key, sp.Temperature, sp.VPD)
			continue
		}
		for name, b := range map[string][]float64{"humidity": sp.Humidity, "soil_moisture": sp.Soil} {
			if !increasing(b) || b[0] < 0 || b[3] > 100 {
				t.Errorf("%s: %s %v must be four increasing percentages", sp.Key, name, b)
			}
		}
		// The stored humidity band is the VPD band at the middle of the ideal temperature
		// range, the same arithmetic the server uses for a live reading. (Where that
		// arithmetic gives equal limits the importer moves them apart by one point.)
		at := assess.HumidityBandFromVPD(assess.Band{Min: sp.VPD[0], IdealMin: sp.VPD[1], IdealMax: sp.VPD[2], Max: sp.VPD[3]},
			(sp.Temperature[1]+sp.Temperature[2])/2)
		if at.Min < at.IdealMin && at.IdealMin < at.IdealMax && at.IdealMax < at.Max && increasing(sp.Humidity) &&
			(sp.Humidity[0] != at.Min || sp.Humidity[1] != at.IdealMin || sp.Humidity[2] != at.IdealMax || sp.Humidity[3] != at.Max) {
			t.Errorf("%s: humidity %v is not its vpd band in percent (%+v)", sp.Key, sp.Humidity, at)
		}
	}
	// A translated name must belong to a plant type that exists.
	for key := range messages["en"] {
		if name, ok := strings.CutPrefix(key, "srv.species."); ok && !seen[name] {
			t.Errorf("%s names a plant type that is not in species.json", key)
		}
	}
}
