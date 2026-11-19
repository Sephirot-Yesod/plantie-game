package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func f(v float64) *float64 { return &v }

// The classes must come out as plantie's own code derives them (band_mapping.py and
// risk_engine/profile.py), so that a plant behaves here as it does there.
func TestPlantiesRules(t *testing.T) {
	axis := func(lo, hi float64) *modelAxis { return &modelAxis{IdealMin: f(lo), IdealMax: f(hi)} }
	for _, c := range []struct {
		lo, hi float64
		want   string
	}{{1, 4, "low"}, {2, 3.1, "medium"}, {3, 6, "medium"}, {3.5, 6, "high"}, {6, 9, "high"}} {
		if got := waterNeedsFromPrecipitation(axis(c.lo, c.hi)); got != c.want {
			t.Errorf("precipitation %v–%v mm/day = %q, want %q", c.lo, c.hi, got, c.want)
		}
	}
	if waterNeedsFromPrecipitation(nil) != "" {
		t.Error("no precipitation band must give no class")
	}
	// Dryness class 2 / 3 / 4: warning and reminder readings become min and ideal_min.
	if soilBand("low") != (band{10, 20, 50, 70}) || soilBand("medium") != (band{15, 30, 60, 80}) || soilBand("high") != (band{20, 35, 70, 90}) || soilBand("") != soilBand("medium") {
		t.Error("soil bands by watering class changed")
	}
	// Catalogue rows: comfortable from 30 % above the cold end to 20 % below the warm end.
	if got := temperatureFromRange(10, 35); got != (band{10, 17.5, 30, 35}) {
		t.Errorf("temperature from 10–35 = %v", got)
	}
	if vpdPreset("high") != (band{0.25, 0.4, 1.0, 1.5}) || vpdPreset("") != (band{0.25, 0.4, 1.4, 2.2}) {
		t.Error("VPD presets changed")
	}
	// Monstera deliciosa: 0.3/0.6/1.1/1.4 kPa at 25 °C.
	if got := humidityAt(band{0.3, 0.6, 1.1, 1.4}, 25); got != (band{56, 65, 81, 91}) {
		t.Errorf("humidity band = %v", got)
	}
	// Limits that would meet are kept one point apart and inside 0..100.
	for _, c := range []struct {
		vpd  band
		temp float64
	}{{band{0.5, 0.8, 1.6, 2.3}, 14}, {band{0.01, 0.02, 0.03, 0.04}, 30}, {band{3, 4, 5, 6}, 20}} {
		h := humidityAt(c.vpd, c.temp)
		if !(0 <= h[0] && h[0] < h[1] && h[1] < h[2] && h[2] < h[3] && h[3] <= 100) {
			t.Errorf("humidityAt(%v, %v) = %v", c.vpd, c.temp, h)
		}
	}
}

func TestKeysAndNames(t *testing.T) {
	for latin, want := range map[string]string{
		"Monstera deliciosa": "monstera_deliciosa", "Aloe": "aloe", "Lavandula spp.": "lavandula_spp",
		"Tradescantia ×": "tradescantia_hybrid", "Tradescantia x": "tradescantia_x", "x Sedeveria": "x_sedeveria",
	} {
		if got := slug(latin); got != want {
			t.Errorf("slug(%q) = %q, want %q", latin, got, want)
		}
	}
	for raw, want := range map[string]string{"Swiss Cheese Plant": "Swiss Cheese Plant", "—": "", "[]": "", " ": "",
		"<up to 3 established English common names, [] if none>": ""} {
		if got := cleanCommonName(raw); got != want {
			t.Errorf("cleanCommonName(%q) = %q", raw, got)
		}
	}
}

// A small catalogue and bands file through the whole import.
func TestImport(t *testing.T) {
	dir := t.TempDir()
	bands := filepath.Join(dir, "bands.json")
	catalog := filepath.Join(dir, "catalog.md")
	out := filepath.Join(dir, "species.json")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(bands, []byte(`{"_meta": {"source_repo": "plantie-modeling", "vendored_at": "2026-08-11"}, "species": {
	  "Monstera deliciosa": {"genus": "Monstera",
	    "temperature": {"min": 12, "ideal_min": 21, "ideal_max": 29, "max": 33, "confidence": "high"},
	    "vpd": {"min": 0.3, "ideal_min": 0.6, "ideal_max": 1.1, "max": 1.4, "confidence": "medium"},
	    "precipitation": {"min": 1, "ideal_min": 3, "ideal_max": 6, "max": 9}},
	  "Echeveria elegans": {"genus": "Echeveria",
	    "temperature": {"min": 6, "ideal_min": 16, "ideal_max": 28, "max": 35, "confidence": "medium"},
	    "vpd": {"min": 0.5, "ideal_min": 0.8, "ideal_max": 1.3, "max": 1.8},
	    "precipitation": {"min": 0.2, "ideal_min": 0.5, "ideal_max": 2, "max": 4}}}}`), 0o644))
	must(os.WriteFile(catalog, []byte(strings.Join([]string{
		"# 植物最优环境总表（数据库快照）", "", "> 生成于 2026-08-24，来源：`plant_catalog`", "",
		"| 学名 | 常用名 | 温度 (°C) | 光照 | 浇水 | 空气湿度 | 难度 | 尺寸 |",
		"|------|--------|-----------|------|------|----------|------|------|",
		"| Aloe | Aloe Vera | 10 – 35 | 明亮 | 低 | 低 | 容易 | 中 |",
		"| Echeveria elegans | — | 6 – 35 | 直射 | 低 | 低 | 容易 | 小 |",
		"| Monstera deliciosa | Swiss Cheese Plant | 12 – 33 | 明亮 | 中 | 中 | 中等 | 大 |",
	}, "\n")), 0o644))
	must(run(bands, catalog, out))

	raw, err := os.ReadFile(out)
	must(err)
	var file struct {
		Source  string            `json:"source"`
		From    map[string]string `json:"from"`
		Species []entry           `json:"species"`
	}
	must(json.Unmarshal(raw, &file))
	if file.Source != "plantie_catalog" || file.From["catalog_snapshot"] != "2026-08-24" || len(file.Species) != 4 {
		t.Fatalf("source %q, from %v, %d plant types", file.Source, file.From, len(file.Species))
	}
	keys := []string{}
	for _, e := range file.Species {
		keys = append(keys, e.Key)
	}
	if strings.Join(keys, ",") != "generic,aloe,echeveria_elegans,monstera_deliciosa" {
		t.Errorf("order = %v (generic first, then by Latin name)", keys)
	}
	aloe, echeveria, monstera := file.Species[1], file.Species[2], file.Species[3]
	if monstera.Rank != "species" || monstera.CommonName != "Swiss Cheese Plant" || monstera.Genus != "Monstera" || monstera.WaterNeeds != "medium" ||
		monstera.Confidence != "high" || monstera.Temperature != (band{12, 21, 29, 33}) || monstera.VPD != (band{0.3, 0.6, 1.1, 1.4}) ||
		monstera.Humidity != (band{56, 65, 81, 91}) || monstera.Soil != (band{15, 30, 60, 80}) {
		t.Errorf("monstera = %+v", monstera)
	}
	if echeveria.CommonName != "" || echeveria.WaterNeeds != "low" || echeveria.Soil != (band{10, 20, 50, 70}) {
		t.Errorf("echeveria = %+v", echeveria)
	}
	// A catalogue row without modelled bands: everything from its classes, and marked as rough.
	if aloe.Rank != "genus" || aloe.Genus != "Aloe" || aloe.Confidence != "low" || aloe.Temperature != (band{10, 17.5, 30, 35}) ||
		aloe.VPD != (band{0.5, 0.8, 1.6, 2.3}) || aloe.WaterNeeds != "low" || aloe.Origin != "plantie catalogue classes" {
		t.Errorf("aloe = %+v", aloe)
	}
	// The same input gives the same file.
	must(run(bands, catalog, out))
	again, err := os.ReadFile(out)
	must(err)
	if string(again) != string(raw) {
		t.Error("the import is not deterministic")
	}
}
