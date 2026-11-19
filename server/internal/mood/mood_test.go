package mood

import (
	"testing"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/assess"
)

var generic = assess.Bands{
	Temperature:  assess.Band{Min: 10, IdealMin: 18, IdealMax: 28, Max: 35},
	Humidity:     assess.Band{Min: 25, IdealMin: 40, IdealMax: 70, Max: 90},
	SoilMoisture: assess.Band{Min: 15, IdealMin: 30, IdealMax: 60, Max: 85},
}

func f(v float64) *float64 { return &v }

func TestEvaluate(t *testing.T) {
	healthy := &Reading{Temperature: f(23), Humidity: f(55), SoilMoisture: f(45)}
	cases := []struct {
		name     string
		reading  *Reading
		online   bool
		hour     int
		code     string
		state    string
		severity string
	}{
		{"no reading yet", nil, false, 12, Peaceful, StateNoData, SeverityUnknown},
		{"offline keeps a neutral face", healthy, false, 12, Peaceful, StateOffline, SeverityUnknown},
		{"healthy at noon", healthy, true, 12, Happy, StateOK, SeverityOK},
		{"healthy late evening", healthy, true, 22, DozeOff, StateOK, SeverityOK},
		{"healthy at 3 a.m.", healthy, true, 3, Hibernation, StateOK, SeverityOK},
		{"healthy at 5 a.m.", healthy, true, 5, DozeOff, StateOK, SeverityOK},
		{"healthy at 6 a.m.", healthy, true, 6, Happy, StateOK, SeverityOK},
		// A problem shows even at night.
		{"thirsty at night", &Reading{Temperature: f(23), Humidity: f(55), SoilMoisture: f(20)}, true, 2, Thirsty, StateOK, SeverityWarning},
		{"only soil measured", &Reading{SoilMoisture: f(90)}, true, 12, Drowned, StateOK, SeverityCritical},
		{"critical soil beats warm air", &Reading{Temperature: f(30), Humidity: f(55), SoilMoisture: f(5)}, true, 12, Thirsty, StateOK, SeverityCritical},
		{"tie: temperature before soil", &Reading{Temperature: f(30), Humidity: f(55), SoilMoisture: f(20)}, true, 12, Hot, StateOK, SeverityWarning},
		{"tie: soil before air", &Reading{Temperature: f(23), Humidity: f(30), SoilMoisture: f(70)}, true, 12, Drowned, StateOK, SeverityWarning},
	}
	for _, c := range cases {
		got := Evaluate(c.reading, c.online, generic, c.hour)
		if got.Code != c.code || got.State != c.state || got.Severity != c.severity {
			t.Errorf("%s: got %s/%s/%s, want %s/%s/%s", c.name, got.Code, got.State, got.Severity, c.code, c.state, c.severity)
		}
		if len(got.Metrics) != 3 || got.TitleKey == "" {
			t.Errorf("%s: metrics %d, title key %q", c.name, len(got.Metrics), got.TitleKey)
		}
		if Emoji(got.Code) == "" {
			t.Errorf("%s: no emoji for %s", c.name, got.Code)
		}
	}
}

func TestMetricsCarryLevelsOnlyForMeasuredValues(t *testing.T) {
	got := Evaluate(&Reading{Temperature: f(5)}, true, generic, 12)
	if got.Metrics[0].Level != assess.CriticalLow || got.Metrics[1].Value != nil || got.Metrics[1].Level != "" {
		t.Errorf("metrics = %+v", got.Metrics)
	}
	if got.Code != Frozen {
		t.Errorf("code = %s", got.Code)
	}
}
