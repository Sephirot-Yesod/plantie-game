package diagnosis

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/assess"
)

var (
	generic = assess.Bands{
		Temperature:  assess.Band{Min: 10, IdealMin: 18, IdealMax: 28, Max: 35},
		Humidity:     assess.Band{Min: 25, IdealMin: 40, IdealMax: 70, Max: 90},
		SoilMoisture: assess.Band{Min: 15, IdealMin: 30, IdealMax: 60, Max: 85},
	}
	now = time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
)

func f(v float64) *float64 { return &v }

// hourly builds n hourly samples ending one hour before now; value functions get the
// number of hours since the first sample.
func hourly(n int, temp, hum, soil func(h float64) float64) []Sample {
	out := make([]Sample, 0, n)
	for i := 0; i < n; i++ {
		h := float64(i)
		out = append(out, Sample{At: now.Add(-time.Duration(n-i) * time.Hour), Temperature: f(temp(h)), Humidity: f(hum(h)), SoilMoisture: f(soil(h))})
	}
	return out
}

func constant(v float64) func(float64) float64 { return func(float64) float64 { return v } }

func keys(msgs []Msg) string {
	var out []string
	for _, m := range msgs {
		out = append(out, strings.TrimPrefix(strings.TrimPrefix(m.Key, "srv.dx.tip."), "srv.dx.plan."))
	}
	return strings.Join(out, ",")
}

func dim(r Report, key string) Dimension {
	for _, d := range r.Dimensions {
		if d.Key == key {
			return d
		}
	}
	return Dimension{}
}

func section(r Report, key string) string {
	for _, s := range r.Expert {
		if s.Key == key {
			var out []string
			for _, m := range s.Items {
				out = append(out, strings.TrimPrefix(m.Key, "srv.dx.expert."+key+"."))
			}
			return strings.Join(out, ",")
		}
	}
	return ""
}

func TestHealthyWeek(t *testing.T) {
	r := Generate(Input{Samples: hourly(168, constant(23), constant(55), constant(45)), Bands: generic, SpeciesKey: "generic", Category: "generic", Now: now})
	if r.Score != 100 || r.Verdict != VerdictHealthy || r.Confidence != ConfidenceNormal || r.Samples != 168 {
		t.Errorf("score %d verdict %s confidence %s samples %d", r.Score, r.Verdict, r.Confidence, r.Samples)
	}
	if len(r.Dimensions) != 4 || dim(r, assess.Light).Status != StatusNotMeasured || dim(r, assess.Temperature).Status != "ideal" {
		t.Errorf("dimensions = %+v", r.Dimensions)
	}
	if keys(r.Tips) != "keep_going" {
		t.Errorf("tips = %s", keys(r.Tips))
	}
	if len(r.Plan) != 7 || keys(r.Plan[3].Tasks) != "check_soil" || keys(r.Plan[6].Tasks) != "rerun" || len(r.Plan[0].Tasks) != 0 {
		t.Errorf("plan = %+v", r.Plan)
	}
	if section(r, "risk") != "species_range,none" || section(r, "seasonal") != "stable" || section(r, "fertiliser") != "feed" {
		t.Errorf("expert: risk=%s seasonal=%s fertiliser=%s", section(r, "risk"), section(r, "seasonal"), section(r, "fertiliser"))
	}
	if r.FirstDay != "2026-11-20" {
		t.Errorf("first day = %s", r.FirstDay)
	}
}

func TestDryDownForecastSchedulesTheWatering(t *testing.T) {
	// Watered three days ago to 58%, drying 0.25 points per hour: now about 40%, reaching
	// the lower end of ideal (30%) in roughly 40 hours, i.e. in two days.
	samples := hourly(72, constant(23), constant(55), func(h float64) float64 { return 58 - 0.25*h })
	r := Generate(Input{Samples: samples, Bands: generic, Category: "generic", Now: now})
	soil := dim(r, assess.SoilMoisture)
	if soil.Status != "ideal" || soil.Message.Key != "srv.dx.dim.soil_moisture.ideal_forecast" || soil.Message.Params["days"] != 2 {
		t.Fatalf("soil dimension = %+v", soil)
	}
	if keys(r.Tips) != "water_soon" {
		t.Errorf("tips = %s", keys(r.Tips))
	}
	if keys(r.Plan[2].Tasks) != "water,observe" { // "in about 2 days" from day 1 is day 3
		t.Errorf("plan day 3 = %s; plan %+v", keys(r.Plan[2].Tasks), r.Plan)
	}

	// The forecast starts over at the last watering: a week of drying, then watered yesterday.
	watered := hourly(96, constant(23), constant(55), func(h float64) float64 {
		if h < 72 {
			return 50 - 0.25*h
		}
		return 59 - 0.25*(h-72)
	})
	r = Generate(Input{Samples: watered, Bands: generic, Category: "generic", Now: now})
	if days := dim(r, assess.SoilMoisture).Message.Params["days"]; days != 4 {
		t.Errorf("days until watering after a recent watering = %v, want 4", days)
	}

	// One day ahead uses the "tomorrow" wording.
	soon := hourly(48, constant(23), constant(55), func(h float64) float64 { return 46 - 0.25*h })
	r = Generate(Input{Samples: soon, Bands: generic, Category: "generic", Now: now})
	if key := dim(r, assess.SoilMoisture).Message.Key; key != "srv.dx.dim.soil_moisture.ideal_forecast_tomorrow" || keys(r.Tips) != "water_tomorrow" {
		t.Errorf("tomorrow case: %s / %s", key, keys(r.Tips))
	}
}

func TestProblemsLowerTheScoreAndDriveTheAdvice(t *testing.T) {
	// Fine all week, waterlogged for the last six hours: what is true now caps the score.
	flooded := hourly(168, constant(23), constant(55), func(h float64) float64 {
		if h >= 162 {
			return 95
		}
		return 45
	})
	r := Generate(Input{Samples: flooded, Bands: generic, Category: "generic", Now: now})
	soil := dim(r, assess.SoilMoisture)
	if soil.Status != "critical_high" || *soil.Score > 40 {
		t.Errorf("flooded soil = %+v (score %d)", soil, *soil.Score)
	}
	if r.Score >= 85 || !strings.HasPrefix(keys(r.Tips), "improve_drainage") || !strings.Contains(keys(r.Plan[0].Tasks), "drain") {
		t.Errorf("score %d tips %s day1 %s", r.Score, keys(r.Tips), keys(r.Plan[0].Tasks))
	}
	if !strings.Contains(section(r, "risk"), "root_rot") {
		t.Errorf("risk = %s", section(r, "risk"))
	}

	// Cold, dry air, dry soil: at risk, three tips at most, urgent ones first.
	bad := Generate(Input{Samples: hourly(48, constant(6), constant(20), constant(8)), Bands: generic, Category: "generic", Now: now})
	if bad.Verdict != VerdictAtRisk || keys(bad.Tips) != "water_now,move_warmer,mist" {
		t.Errorf("verdict %s tips %s", bad.Verdict, keys(bad.Tips))
	}
	if day1 := keys(bad.Plan[0].Tasks); day1 != "move_warmer,water" {
		t.Errorf("day 1 = %s", day1)
	}
	if got := section(bad, "risk"); !strings.Contains(got, "drought_stress") || !strings.Contains(got, "cold_stress") {
		t.Errorf("risk = %s", got)
	}
	if section(bad, "fertiliser") != "pause" {
		t.Errorf("fertiliser = %s", section(bad, "fertiliser"))
	}
}

func TestTrendSwingAndSucculents(t *testing.T) {
	// Cooling by two degrees a day, with a 12 degree swing inside each day.
	samples := hourly(120, func(h float64) float64 {
		day := 30 - h/12
		if int(h)%24 < 12 {
			return day - 6
		}
		return day + 6
	}, constant(40), constant(20))
	cactus := assess.Bands{
		Temperature:  assess.Band{Min: 5, IdealMin: 18, IdealMax: 32, Max: 40},
		Humidity:     assess.Band{Min: 10, IdealMin: 20, IdealMax: 50, Max: 75},
		SoilMoisture: assess.Band{Min: 3, IdealMin: 10, IdealMax: 35, Max: 60},
	}
	r := Generate(Input{Samples: samples, Bands: cactus, SpeciesKey: "cactus", Category: "succulent", Now: now})
	if section(r, "seasonal") != "cooling" || !strings.Contains(section(r, "risk"), "swing") || section(r, "fertiliser") != "light" {
		t.Errorf("seasonal=%s risk=%s fertiliser=%s", section(r, "seasonal"), section(r, "risk"), section(r, "fertiliser"))
	}
}

func TestSparseDataIsMarkedLowConfidence(t *testing.T) {
	one := []Sample{{At: now, Temperature: f(23), Humidity: f(55), SoilMoisture: f(45)}}
	r := Generate(Input{Samples: one, Bands: generic, Category: "generic", Now: now})
	if r.Confidence != ConfidenceLow || r.Score != 100 || keys(r.Tips) != "keep_going,more_data" {
		t.Errorf("confidence %s score %d tips %s", r.Confidence, r.Score, keys(r.Tips))
	}

	// A sensor that sent nothing is "no data", and the score uses what there is.
	soilOnly := []Sample{{At: now.Add(-time.Hour), SoilMoisture: f(20)}, {At: now, SoilMoisture: f(20)}}
	r = Generate(Input{Samples: soilOnly, Bands: generic, Category: "generic", Now: now})
	if dim(r, assess.Temperature).Status != StatusNoData || dim(r, assess.SoilMoisture).Status != "low" || r.Score != 60 {
		t.Errorf("soil only: %+v score %d", r.Dimensions, r.Score)
	}
}

// The stored form must survive a round trip through JSON, and input order must not matter.
func TestReportIsStableAndSerialisable(t *testing.T) {
	samples := hourly(72, constant(23), constant(55), func(h float64) float64 { return 58 - 0.25*h })
	a := Generate(Input{Samples: samples, Bands: generic, Category: "generic", Now: now})

	reversed := make([]Sample, len(samples))
	for i, s := range samples {
		reversed[len(samples)-1-i] = s
	}
	b := Generate(Input{Samples: reversed, Bands: generic, Category: "generic", Now: now})
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) != string(jb) {
		t.Error("the report depends on the order of the samples")
	}
	var back Report
	if err := json.Unmarshal(ja, &back); err != nil || back.Score != a.Score || len(back.Plan) != 7 {
		t.Errorf("round trip: %v", err)
	}
}

func TestTemperatureFormatting(t *testing.T) {
	cases := []struct {
		c    float64
		unit string
		abs  string
		diff string
	}{
		{24.1, "celsius", "24°C", "24.1°C"},
		{24.1, "fahrenheit", "75°F", "43.4°F"},
		{-5, "fahrenheit", "23°F", "-9°F"},
		{1.5, "celsius", "2°C", "1.5°C"},
	}
	for _, c := range cases {
		if got := Temperature(c.c, c.unit); got != c.abs {
			t.Errorf("Temperature(%v, %s) = %s, want %s", c.c, c.unit, got, c.abs)
		}
		if got := TemperatureDelta(c.c, c.unit); got != c.diff {
			t.Errorf("TemperatureDelta(%v, %s) = %s, want %s", c.c, c.unit, got, c.diff)
		}
	}
}
