// Command speciesimport builds seed/species.json, the plant types this backend knows, from
// the older plantie system, which is where the product's plant data lives:
//
//	-bands    plantie/server/data/modeling_bands.json   four-point bands per species
//	-catalog  plantie/doc/PLANT-OPTIMAL-ENVIRONMENTS.md the catalogue the plantie app offers
//
// plantie judges air by vapour pressure deficit and soil by watering classes; it has no
// percentage bands for air humidity or soil moisture. The numbers written here follow
// plantie's own rules wherever it has one (file and function named at each step) and say so
// where it does not. Run it with `make species-import PLANTIE=../plantie`; the output is
// committed, so building and seeding never need the plantie repository.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/assess"
)

// band is {min, ideal_min, ideal_max, max} as written in the seed file.
type band [4]float64

type entry struct {
	Key         string `json:"key"`
	Rank        string `json:"rank"` // generic | genus | species
	LatinName   string `json:"latin_name,omitempty"`
	Genus       string `json:"genus,omitempty"`
	CommonName  string `json:"common_name,omitempty"`
	WaterNeeds  string `json:"water_needs"`
	Confidence  string `json:"confidence,omitempty"`
	Temperature band   `json:"temperature"`
	VPD         band   `json:"vpd"`
	Humidity    band   `json:"humidity"`
	Soil        band   `json:"soil_moisture"`
	Origin      string `json:"origin"` // which plantie data the numbers come from
	sortName    string
	refTemp     float64
}

type output struct {
	Note   string
	Source string
	From   map[string]string
	Counts map[string]int
}

// modeling_bands.json
type modelAxis struct {
	Min        *float64 `json:"min"`
	IdealMin   *float64 `json:"ideal_min"`
	IdealMax   *float64 `json:"ideal_max"`
	Max        *float64 `json:"max"`
	Confidence string   `json:"confidence"`
}

func (a *modelAxis) ok() bool {
	return a != nil && a.Min != nil && a.IdealMin != nil && a.IdealMax != nil && a.Max != nil &&
		*a.Min < *a.IdealMin && *a.IdealMin < *a.IdealMax && *a.IdealMax < *a.Max
}
func (a *modelAxis) band() band { return band{*a.Min, *a.IdealMin, *a.IdealMax, *a.Max} }

type modelSpecies struct {
	Genus         string     `json:"genus"`
	Temperature   *modelAxis `json:"temperature"`
	VPD           *modelAxis `json:"vpd"`
	Precipitation *modelAxis `json:"precipitation"`
}

type modelFile struct {
	Meta struct {
		VendoredAt string `json:"vendored_at"`
		SourceRepo string `json:"source_repo"`
	} `json:"_meta"`
	Species map[string]modelSpecies `json:"species"`
}

// One row of the catalogue table.
type catalogRow struct {
	Latin, Common    string
	TempMin, TempMax float64
	Water, Humidity  string // low | medium | high | ""
}

var enum = map[string]string{"低": "low", "中": "medium", "高": "high"}

// ---- plantie's rules ---------------------------------------------------------------------

// waterNeedsFromPrecipitation: plantie band_mapping.water_needs_from_precipitation
// (ideal midpoint in mm/day: <= 2.5 low, < 4.75 medium, else high).
func waterNeedsFromPrecipitation(a *modelAxis) string {
	if a == nil || a.IdealMin == nil || a.IdealMax == nil {
		return ""
	}
	switch mid := (*a.IdealMin + *a.IdealMax) / 2; {
	case mid <= 2.5:
		return "low"
	case mid < 4.75:
		return "medium"
	default:
		return "high"
	}
}

// soilBand turns a watering class into a four-point soil-moisture band in percent.
//
// The lower half is plantie's: risk_engine/profile.py maps water needs low/medium/high to
// dryness class 2/3/4, whose "warning" and "reminder" readings (10/20, 15/30, 20/35 %) are
// taken as min and ideal_min. plantie has no percentage for "too wet": its wet channel
// times how long the soil stays wet after a watering peak of 50 %. The upper half is
// therefore set here, around plantie's default band for an unknown plant (60/80): ten
// points lower for types that should dry out, ten higher for water-loving ones.
func soilBand(waterNeeds string) band {
	switch waterNeeds {
	case "low":
		return band{10, 20, 50, 70}
	case "high":
		return band{20, 35, 70, 90}
	default:
		return band{15, 30, 60, 80}
	}
}

// vpdPreset is plantie's VPD target zone for a catalogue humidity class
// (risk_engine/profile.py _HUMIDITY_BAND_VPD and GENERIC_VPD), written as a four-point
// band: the outer limits are the "screen gate" on the humid side and the midpoint between
// the safe limit and the dry reference on the dry side, which is what plantie's
// _vpd_from_band gives when read backwards.
func vpdPreset(humidity string) band {
	switch humidity {
	case "low":
		return band{0.5, 0.8, 1.6, 2.3}
	case "medium":
		return band{0.3, 0.5, 1.2, 1.85}
	case "high":
		return band{0.25, 0.4, 1.0, 1.5}
	default:
		return band{0.25, 0.4, 1.4, 2.2}
	}
}

// temperatureFromRange: plantie risk_engine/profile.py _temperature_from_catalog. A
// catalogue row without modelled bands has only a tolerated range; the comfortable part is
// taken as starting 30 % in from the cold end and ending 20 % in from the warm end.
func temperatureFromRange(min, max float64) band {
	span := max - min
	return band{min, round1(min + 0.3*span), round1(max - 0.2*span), max}
}

// generic is the profile of a plant whose type is unknown: plantie's "conservative first
// values" (risk_engine/profile.py GENERIC_TEMPERATURE, GENERIC_VPD, dryness class 3).
func generic() entry {
	e := entry{Key: "generic", Rank: "generic", WaterNeeds: "medium", Origin: "plantie generic profile",
		Temperature: band{5, 15, 32, 38}, VPD: vpdPreset(""), Soil: soilBand("medium")}
	e.refTemp = (e.Temperature[1] + e.Temperature[2]) / 2
	e.Humidity = humidityAt(e.VPD, e.refTemp)
	return e
}

// humidityAt expresses a VPD band in percent relative humidity at the type's reference
// temperature (the middle of its ideal range), as whole numbers that strictly increase.
// At run time the band is recomputed for the temperature of each reading (assess.Bands.At).
func humidityAt(vpd band, temperature float64) band {
	h := assess.HumidityBandFromVPD(assess.Band{Min: vpd[0], IdealMin: vpd[1], IdealMax: vpd[2], Max: vpd[3]}, temperature)
	out := band{math.Round(h.Min), math.Round(h.IdealMin), math.Round(h.IdealMax), math.Round(h.Max)}
	// Keep the four limits apart and inside 0..100 (they can meet for types that like very
	// dry or very humid air).
	if out[3] > 100 {
		out[3] = 100
	}
	for i := 2; i >= 0; i-- {
		if out[i] >= out[i+1] {
			out[i] = out[i+1] - 1
		}
	}
	if out[0] < 0 {
		out[0] = 0
	}
	for i := 1; i < 4; i++ {
		if out[i] <= out[i-1] {
			out[i] = out[i-1] + 1
		}
	}
	return out
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// ---- reading plantie's files -------------------------------------------------------------

var notKey = regexp.MustCompile(`[^a-z0-9]+`)

// slug makes the key of a plant type from its Latin name: "Monstera deliciosa" becomes
// monstera_deliciosa. plantie lists unnamed hybrids both as "Tradescantia ×" and as
// "Tradescantia x", with different numbers; the multiplication sign becomes "hybrid" so
// that the two keep separate keys.
func slug(latin string) string {
	s := strings.ToLower(strings.ReplaceAll(latin, "×", " hybrid "))
	return strings.Trim(notKey.ReplaceAllString(s, "_"), "_")
}

func cleanCommonName(s string) string {
	s = strings.TrimSpace(s)
	// "—" and "[]" mean none; one row carries a left-over instruction in angle brackets.
	if s == "" || s == "—" || s == "-" || s == "[]" || strings.ContainsAny(s, "<>") {
		return ""
	}
	return s
}

func readCatalog(path string) ([]catalogRow, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	var rows []catalogRow
	snapshot := ""
	dated := regexp.MustCompile(`生成于 (\d{4}-\d{2}-\d{2})`)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if m := dated.FindStringSubmatch(line); m != nil && snapshot == "" {
			snapshot = m[1]
		}
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if len(cells) != 8 || cells[0] == "学名" || strings.Trim(cells[0], "-: ") == "" {
			continue
		}
		lo, hi, ok := strings.Cut(cells[2], "–")
		tmin, err1 := strconv.ParseFloat(strings.TrimSpace(lo), 64)
		tmax, err2 := strconv.ParseFloat(strings.TrimSpace(hi), 64)
		if !ok || err1 != nil || err2 != nil || tmax <= tmin {
			return nil, "", fmt.Errorf("%s: cannot read the temperature range %q of %q", path, cells[2], cells[0])
		}
		rows = append(rows, catalogRow{Latin: cells[0], Common: cleanCommonName(cells[1]), TempMin: tmin, TempMax: tmax,
			Water: enum[cells[4]], Humidity: enum[cells[5]]})
	}
	return rows, snapshot, scanner.Err()
}

func main() {
	bandsPath := flag.String("bands", "", "path to plantie's server/data/modeling_bands.json")
	catalogPath := flag.String("catalog", "", "path to plantie's doc/PLANT-OPTIMAL-ENVIRONMENTS.md")
	outPath := flag.String("out", "seed/species.json", "file to write")
	flag.Parse()
	if *bandsPath == "" || *catalogPath == "" {
		fmt.Fprintln(os.Stderr, "usage: speciesimport -bands <modeling_bands.json> -catalog <PLANT-OPTIMAL-ENVIRONMENTS.md> [-out seed/species.json]")
		os.Exit(2)
	}
	if err := run(*bandsPath, *catalogPath, *outPath); err != nil {
		fmt.Fprintln(os.Stderr, "speciesimport:", err)
		os.Exit(1)
	}
}

func run(bandsPath, catalogPath, outPath string) error {
	raw, err := os.ReadFile(bandsPath)
	if err != nil {
		return err
	}
	var model modelFile
	if err := json.Unmarshal(raw, &model); err != nil {
		return fmt.Errorf("%s: %w", bandsPath, err)
	}
	catalog, snapshot, err := readCatalog(catalogPath)
	if err != nil {
		return err
	}
	if len(model.Species) == 0 || len(catalog) == 0 {
		return fmt.Errorf("nothing to import: %d modelled species, %d catalogue rows", len(model.Species), len(catalog))
	}

	byLatin := map[string]catalogRow{}
	for _, row := range catalog {
		byLatin[row.Latin] = row
	}
	counts := map[string]int{}
	entries := []entry{generic()}
	seen := map[string]string{"generic": "generic"}
	add := func(e entry) error {
		if e.Key == "" || len(e.Key) > 40 {
			return fmt.Errorf("%q: key %q is empty or longer than 40 characters", e.LatinName, e.Key)
		}
		if other, dup := seen[e.Key]; dup {
			return fmt.Errorf("%q and %q would share the key %q", other, e.LatinName, e.Key)
		}
		seen[e.Key] = e.LatinName
		for name, b := range map[string]band{"temperature": e.Temperature, "vpd": e.VPD, "humidity": e.Humidity, "soil_moisture": e.Soil} {
			if !(b[0] < b[1] && b[1] < b[2] && b[2] < b[3]) {
				return fmt.Errorf("%q: %s band %v does not increase", e.LatinName, name, b)
			}
		}
		entries = append(entries, e)
		counts[e.Rank]++
		counts["origin: "+e.Origin]++
		return nil
	}

	// 1. Every species plantie has modelled bands for.
	for latin, sp := range model.Species {
		row, inCatalog := byLatin[latin]
		if !sp.Temperature.ok() {
			return fmt.Errorf("%q: no usable temperature band", latin)
		}
		e := entry{Key: slug(latin), Rank: "species", LatinName: latin, Genus: sp.Genus, CommonName: row.Common,
			Temperature: sp.Temperature.band(), Confidence: sp.Temperature.Confidence, Origin: "plantie modelled bands", sortName: latin}
		if e.Genus == "" {
			e.Genus, _, _ = strings.Cut(latin, " ")
		}
		if sp.VPD.ok() {
			e.VPD = sp.VPD.band()
		} else {
			e.VPD = vpdPreset(row.Humidity)
		}
		e.WaterNeeds = waterNeedsFromPrecipitation(sp.Precipitation)
		if e.WaterNeeds == "" {
			e.WaterNeeds = row.Water
		}
		if e.WaterNeeds == "" {
			e.WaterNeeds = "medium"
		}
		if inCatalog && row.Water != "" && row.Water != e.WaterNeeds {
			counts["watering class differs from the catalogue"]++
		}
		e.Soil = soilBand(e.WaterNeeds)
		e.refTemp = (e.Temperature[1] + e.Temperature[2]) / 2
		e.Humidity = humidityAt(e.VPD, e.refTemp)
		if err := add(e); err != nil {
			return err
		}
	}
	// 2. Catalogue rows without modelled bands (mostly whole genera from plantie's care guides).
	for _, row := range catalog {
		if _, modelled := model.Species[row.Latin]; modelled {
			continue
		}
		rank := "genus"
		genus := row.Latin
		if strings.Contains(row.Latin, " ") {
			rank = "species"
			genus, _, _ = strings.Cut(row.Latin, " ")
		}
		e := entry{Key: slug(row.Latin), Rank: rank, LatinName: row.Latin, Genus: genus, CommonName: row.Common,
			Temperature: temperatureFromRange(row.TempMin, row.TempMax), VPD: vpdPreset(row.Humidity),
			WaterNeeds: row.Water, Confidence: "low", Origin: "plantie catalogue classes", sortName: row.Latin}
		if e.WaterNeeds == "" {
			e.WaterNeeds = "medium"
		}
		e.Soil = soilBand(e.WaterNeeds)
		e.refTemp = (e.Temperature[1] + e.Temperature[2]) / 2
		e.Humidity = humidityAt(e.VPD, e.refTemp)
		if err := add(e); err != nil {
			return err
		}
	}

	sort.Slice(entries[1:], func(i, j int) bool {
		a, b := entries[i+1], entries[j+1]
		return strings.ToLower(a.sortName) < strings.ToLower(b.sortName)
	})
	counts["total"] = len(entries)

	out := output{
		Note: "Generated by cmd/speciesimport from the plantie repository; do not edit by hand (run `make species-import`). " +
			"Each band is [min, ideal_min, ideal_max, max]: below min or above max is critical, inside the ideal range is good. " +
			"temperature is in degrees Celsius and vpd in kPa, both as plantie has them (modelled per species, or its class presets for catalogue rows). " +
			"humidity is the vpd band expressed in percent relative humidity at the middle of the ideal temperature range; at run time it is recomputed for the temperature of each reading. " +
			"soil_moisture is in percent: min and ideal_min are plantie's dryness-class readings for the watering class, ideal_max and max are set by this importer because plantie has no percentage for too wet. " +
			"All of plantie's numbers are estimates made by a language model, not measurements. Translated names, where they exist, are in seed/i18n/srv.json under srv.species.<key>.",
		Source: "plantie_catalog",
		From: map[string]string{
			"modeling_bands":   fmt.Sprintf("%s, vendored %s", model.Meta.SourceRepo, model.Meta.VendoredAt),
			"catalog_snapshot": snapshot,
		},
		Counts: counts,
	}
	// One plant type per line, so that a later import shows up as a readable diff.
	var file strings.Builder
	line := func(v any) string {
		encoded, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		return string(encoded)
	}
	fmt.Fprintf(&file, "{\n \"_note\": %s,\n \"source\": %s,\n \"from\": %s,\n \"counts\": %s,\n \"species\": [\n",
		line(out.Note), line(out.Source), line(out.From), line(out.Counts))
	for i, e := range entries {
		comma := ","
		if i == len(entries)-1 {
			comma = ""
		}
		fmt.Fprintf(&file, "  %s%s\n", line(e), comma)
	}
	file.WriteString(" ]\n}\n")
	if err := os.WriteFile(outPath, []byte(file.String()), 0o644); err != nil {
		return err
	}
	fmt.Printf("%s: %d plant types (%d species, %d genera, 1 generic)\n", outPath, len(entries), counts["species"], counts["genus"])
	return nil
}
