// Package mood turns the latest reading into the emoji status shown on the home screen
// (PRD FR-2: "map data ranges to expressions").
//
// It is a pure function of the reading, the plant's bands, the local hour and whether the
// device is online. The status codes are a subset of the vocabulary the plantie products
// already use (its push_emoji_code.py), so artwork and firmware faces can be shared.
package mood

import (
	"github.com/Sephirot-Yesod/plantie-game/server/internal/assess"
)

// Status codes.
const (
	Happy       = "happy"
	Thirsty     = "thirsty"
	Drowned     = "drowned"
	Hot         = "hot"
	Cold        = "cold"
	Frozen      = "frozen"
	Dry         = "dry"
	Stuffy      = "stuffy"
	DozeOff     = "doze_off"
	Hibernation = "hibernation"
	Peaceful    = "peaceful"
)

// States: whether the status is based on current data.
const (
	StateOK      = "ok"
	StateNoData  = "no_data"
	StateOffline = "offline"
)

// Severities.
const (
	SeverityOK       = "ok"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
	SeverityUnknown  = "unknown"
)

// Reading is the latest sample; nil fields were not measured.
type Reading struct {
	Temperature  *float64
	Humidity     *float64
	SoilMoisture *float64
}

// Metric is the judgement of one gauge.
type Metric struct {
	Key   string
	Value *float64
	// Level is empty when there is no value.
	Level assess.Level
}

// Result is the evaluated status.
type Result struct {
	Code     string
	State    string
	Severity string
	// TitleKey is the translation key of the one-line status text.
	TitleKey string
	Metrics  []Metric
}

// emoji per status code, for clients without their own artwork.
var emoji = map[string]string{
	Happy:       "😊",
	Thirsty:     "🥺",
	Drowned:     "😵",
	Hot:         "🥵",
	Cold:        "😬",
	Frozen:      "🥶",
	Dry:         "😣",
	Stuffy:      "😮‍💨",
	DozeOff:     "😪",
	Hibernation: "😴",
	Peaceful:    "😌",
}

// FaceFile names the animation for a status code in the artwork that the monitor's face
// carries ("emoji-thirsty.gif"). It is what gets written to the face over Bluetooth, by
// the monitor or by the app.
func FaceFile(code string) string { return "emoji-" + code + ".gif" }

// Emoji returns the Unicode emoji for a status code.
func Emoji(code string) string {
	if e, ok := emoji[code]; ok {
		return e
	}
	return "🌱"
}

// problemCode maps a metric's level to a status code.
func problemCode(metric string, level assess.Level) string {
	switch metric {
	case assess.Temperature:
		switch level {
		case assess.CriticalLow:
			return Frozen
		case assess.Low:
			return Cold
		default:
			return Hot
		}
	case assess.SoilMoisture:
		if level == assess.CriticalLow || level == assess.Low {
			return Thirsty
		}
		return Drowned
	default: // air humidity
		if level == assess.CriticalLow || level == assess.Low {
			return Dry
		}
		return Stuffy
	}
}

// Evaluate computes the status.
//
//   - No reading yet: a neutral face, state no_data.
//   - Device offline: a neutral face, state offline; the gauges still show the last values.
//   - Otherwise the worst problem decides: critical before warning, and on a tie
//     temperature before soil before air humidity (the order plantie uses).
//   - No problem: happy during the day, dozing in the late evening and early morning,
//     asleep at night (local hour).
func Evaluate(latest *Reading, online bool, bands assess.Bands, localHour int) Result {
	res := Result{Metrics: metrics(latest, bands)}
	if latest == nil {
		res.Code, res.State, res.Severity, res.TitleKey = Peaceful, StateNoData, SeverityUnknown, "srv.mood.no_data"
		return res
	}
	if !online {
		res.Code, res.State, res.Severity, res.TitleKey = Peaceful, StateOffline, SeverityUnknown, "srv.mood.offline"
		return res
	}
	res.State = StateOK

	// Worst problem first; the metric order is the tie-break.
	bestRank := 0
	for _, key := range []string{assess.Temperature, assess.SoilMoisture, assess.Humidity} {
		for _, m := range res.Metrics {
			if m.Key != key || m.Value == nil || !m.Level.Problem() {
				continue
			}
			rank := 1
			if m.Level.Critical() {
				rank = 2
			}
			if rank > bestRank {
				bestRank = rank
				res.Code = problemCode(m.Key, m.Level)
			}
		}
	}
	switch bestRank {
	case 2:
		res.Severity = SeverityCritical
	case 1:
		res.Severity = SeverityWarning
	default:
		res.Severity = SeverityOK
		switch {
		case localHour >= 0 && localHour < 4:
			res.Code = Hibernation
		case localHour >= 22 || localHour < 6:
			res.Code = DozeOff
		default:
			res.Code = Happy
		}
	}
	res.TitleKey = "srv.mood." + res.Code
	return res
}

func metrics(latest *Reading, bands assess.Bands) []Metric {
	out := []Metric{{Key: assess.Temperature}, {Key: assess.Humidity}, {Key: assess.SoilMoisture}}
	if latest == nil {
		return out
	}
	bands = bands.At(latest.Temperature) // air humidity is judged for the temperature of the moment
	values := []*float64{latest.Temperature, latest.Humidity, latest.SoilMoisture}
	for i := range out {
		if values[i] != nil {
			out[i].Value = values[i]
			out[i].Level = bands.For(out[i].Key).Level(*values[i])
		}
	}
	return out
}
