// Package diagnosis produces plant health reports (PRD FR-4) and enforces the monthly free
// allowance.
//
// The report is computed by a rules engine over the last seven days of readings and the
// plant type's thresholds. It is stored language-neutral (message keys and parameters) and
// rendered in the reader's language and temperature unit when fetched, so an old report
// follows a language switch. The expert section is always computed and stored; it is shown
// only while the reader is a member, so reports made earlier unlock on subscribing.
//
// The rules are an engineering baseline: the PRD notes that product still owes the
// threshold table and the algorithm's rules (section 8, item 4). Everything here is a pure
// function of its input, which keeps it testable and replaceable.
package diagnosis

import (
	"math"
	"sort"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/assess"
)

// EngineVersion is stored with every report.
const EngineVersion = "rules-1"

// Verdicts, by overall score.
const (
	VerdictHealthy        = "healthy"         // 85 and above
	VerdictFair           = "fair"            // 70 and above
	VerdictNeedsAttention = "needs_attention" // 50 and above
	VerdictAtRisk         = "at_risk"
)

// Dimension statuses besides the assess levels.
const (
	StatusNotMeasured = "not_measured" // the hardware has no such sensor
	StatusNoData      = "no_data"      // the sensor exists but sent nothing in the window
)

// Confidence levels.
const (
	ConfidenceNormal = "normal"
	ConfidenceLow    = "low"
)

// Msg is a piece of text to be rendered later: a translation key and its parameters.
// Parameter naming carries the unit: "*_c" is a temperature in °C, "*_dc" a temperature
// difference in °C, "species" a plant-type key, "plant" a plant name; everything else is a
// plain number or string.
type Msg struct {
	Key    string         `json:"key"`
	Params map[string]any `json:"params,omitempty"`
}

// Dimension is the judgement of one aspect of the plant's environment.
type Dimension struct {
	Key     string   `json:"key"`
	Status  string   `json:"status"`
	Score   *int     `json:"score,omitempty"`
	Value   *float64 `json:"value,omitempty"`
	Message Msg      `json:"message"`
}

// PlanDay is one day of the seven-day care plan. No tasks means "rest".
type PlanDay struct {
	Day   int   `json:"day"`
	Tasks []Msg `json:"tasks"`
}

// Section is one part of the expert diagnosis.
type Section struct {
	Key   string `json:"key"`
	Items []Msg  `json:"items"`
}

// Report is the stored, language-neutral result.
type Report struct {
	Version    string      `json:"version"`
	Samples    int         `json:"samples"`
	SpanHours  float64     `json:"span_hours"`
	Confidence string      `json:"confidence"`
	Score      int         `json:"score"`
	Verdict    string      `json:"verdict"`
	Dimensions []Dimension `json:"dimensions"`
	Tips       []Msg       `json:"tips"`
	Plan       []PlanDay   `json:"plan"`
	Expert     []Section   `json:"expert"`
	// FirstDay is the local calendar date of plan day 1 (the day the report was made).
	FirstDay string `json:"first_day"`
}

// Sample is one reading; nil fields were not measured.
type Sample struct {
	At           time.Time
	Temperature  *float64
	Humidity     *float64
	SoilMoisture *float64
}

// Input is everything the engine looks at.
type Input struct {
	Samples    []Sample // any order
	Bands      assess.Bands
	SpeciesKey string
	WaterNeeds string // the plant type's watering class: low, medium or high
	Now        time.Time
	Location   *time.Location
}

// Weights of the dimensions in the overall score. Water matters most for survival.
var weights = map[string]float64{assess.SoilMoisture: 0.45, assess.Temperature: 0.35, assess.Humidity: 0.20}

// maxGap caps how long a single reading is taken to stand for when adding up durations.
const maxGap = 2 * time.Hour

type series struct {
	at     []time.Time
	values []float64
	// bands, when set, holds the band each value is judged by. Air humidity needs it: how
	// dry air is for a plant depends on the temperature at that moment (assess.Bands.At).
	bands []assess.Band
}

func extract(samples []Sample, pick func(Sample) *float64) series {
	var s series
	for _, sample := range samples {
		if v := pick(sample); v != nil {
			s.at = append(s.at, sample.At)
			s.values = append(s.values, *v)
		}
	}
	return s
}

type analysis struct {
	metric     string
	band       assess.Band
	hasData    bool
	latest     float64
	level      assess.Level
	inIdeal    float64 // share of readings in the ideal range
	score      int
	hoursBelow float64 // time spent below min
	hoursAbove float64 // time spent above max
}

func analyse(metric string, s series, band assess.Band) analysis {
	a := analysis{metric: metric, band: band}
	n := len(s.values)
	if n == 0 {
		return a
	}
	bandAt := func(i int) assess.Band {
		if s.bands != nil {
			return s.bands[i]
		}
		return band
	}
	a.hasData = true
	a.latest = s.values[n-1]
	a.band = bandAt(n - 1) // what the report quotes is the range that applies now
	a.level = a.band.Level(a.latest)

	ideal, critical := 0, 0
	for i, v := range s.values {
		level := bandAt(i).Level(v)
		if level == assess.Ideal {
			ideal++
		}
		if level.Critical() {
			critical++
		}
		if i+1 < n {
			gap := s.at[i+1].Sub(s.at[i])
			if gap > maxGap {
				gap = maxGap
			}
			switch level {
			case assess.CriticalLow:
				a.hoursBelow += gap.Hours()
			case assess.CriticalHigh:
				a.hoursAbove += gap.Hours()
			}
		}
	}
	a.inIdeal = float64(ideal) / float64(n)
	inCritical := float64(critical) / float64(n)

	// Time in the ideal range counts fully, time in the tolerable range partly, time in the
	// critical range not at all. What is true right now caps the result: a plant that was
	// fine all week but is waterlogged today does not score 95.
	score := 100*a.inIdeal + 60*(1-a.inIdeal-inCritical)
	switch {
	case a.level.Critical():
		score = math.Min(score, 40)
	case a.level.Problem():
		score = math.Min(score, 75)
	}
	a.score = int(math.Round(score))
	return a
}

// slope returns the least-squares slope of the series in units per hour, and whether the
// series is long enough (at least minPoints readings spanning at least minSpan).
func slope(s series, minPoints int, minSpan time.Duration) (float64, bool) {
	n := len(s.values)
	if n < minPoints || s.at[n-1].Sub(s.at[0]) < minSpan {
		return 0, false
	}
	var sumX, sumY, sumXY, sumXX float64
	for i := range s.values {
		x := s.at[i].Sub(s.at[0]).Hours()
		sumX += x
		sumY += s.values[i]
		sumXY += x * s.values[i]
		sumXX += x * x
	}
	denominator := float64(n)*sumXX - sumX*sumX
	if denominator == 0 {
		return 0, false
	}
	return (float64(n)*sumXY - sumX*sumY) / denominator, true
}

// daysUntilWatering estimates when the soil will reach the lower end of the ideal range,
// from the dry-down since the last watering (a jump of five points or more). It returns 0
// when no estimate is possible.
func daysUntilWatering(soil series, band assess.Band) int {
	n := len(soil.values)
	if n == 0 || soil.values[n-1] <= band.IdealMin {
		return 0
	}
	start := 0
	for i := 1; i < n; i++ {
		if soil.values[i]-soil.values[i-1] >= 5 {
			start = i
		}
	}
	dryDown := series{at: soil.at[start:], values: soil.values[start:]}
	perHour, ok := slope(dryDown, 6, 3*time.Hour)
	if !ok || perHour > -0.02 { // not drying measurably
		return 0
	}
	hours := (soil.values[n-1] - band.IdealMin) / -perHour
	days := int(math.Ceil(hours / 24))
	if days < 1 {
		days = 1
	}
	if days > 14 {
		return 0 // too far ahead to be a meaningful promise
	}
	return days
}

// maxDailySwing returns the largest difference between a local day's highest and lowest
// temperature.
func maxDailySwing(temp series, loc *time.Location) float64 {
	type extremes struct{ min, max float64 }
	days := map[string]*extremes{}
	for i, v := range temp.values {
		key := temp.at[i].In(loc).Format("2006-01-02")
		if e, ok := days[key]; ok {
			e.min, e.max = math.Min(e.min, v), math.Max(e.max, v)
		} else {
			days[key] = &extremes{min: v, max: v}
		}
	}
	swing := 0.0
	for _, e := range days {
		swing = math.Max(swing, e.max-e.min)
	}
	return swing
}

func round(v float64) float64  { return math.Round(v) }
func round1(v float64) float64 { return math.Round(v*10) / 10 }

// Generate computes a report. It needs at least one sample.
func Generate(in Input) Report {
	loc := in.Location
	if loc == nil {
		loc = time.UTC
	}
	samples := append([]Sample(nil), in.Samples...)
	sort.Slice(samples, func(i, j int) bool { return samples[i].At.Before(samples[j].At) })

	temp := extract(samples, func(s Sample) *float64 { return s.Temperature })
	hum := extract(samples, func(s Sample) *float64 { return s.Humidity })
	for _, s := range samples {
		if s.Humidity != nil {
			hum.bands = append(hum.bands, in.Bands.At(s.Temperature).Humidity)
		}
	}
	soil := extract(samples, func(s Sample) *float64 { return s.SoilMoisture })

	t := analyse(assess.Temperature, temp, in.Bands.Temperature)
	h := analyse(assess.Humidity, hum, in.Bands.Humidity)
	w := analyse(assess.SoilMoisture, soil, in.Bands.SoilMoisture)
	waterInDays := daysUntilWatering(soil, in.Bands.SoilMoisture)

	rep := Report{
		Version:    EngineVersion,
		Samples:    len(samples),
		Confidence: ConfidenceNormal,
		FirstDay:   in.Now.In(loc).Format("2006-01-02"),
	}
	if n := len(samples); n > 0 {
		rep.SpanHours = round1(samples[n-1].At.Sub(samples[0].At).Hours())
	}
	if rep.Samples < 6 || rep.SpanHours < 6 {
		rep.Confidence = ConfidenceLow
	}

	// Overall score: weighted mean over the dimensions that have data.
	var total, weight float64
	for _, a := range []analysis{t, h, w} {
		if a.hasData {
			total += float64(a.score) * weights[a.metric]
			weight += weights[a.metric]
		}
	}
	if weight > 0 {
		rep.Score = int(math.Round(total / weight))
	}
	switch {
	case rep.Score >= 85:
		rep.Verdict = VerdictHealthy
	case rep.Score >= 70:
		rep.Verdict = VerdictFair
	case rep.Score >= 50:
		rep.Verdict = VerdictNeedsAttention
	default:
		rep.Verdict = VerdictAtRisk
	}

	rep.Dimensions = []Dimension{
		temperatureDimension(t),
		humidityDimension(h),
		soilDimension(w, waterInDays),
		// The first hardware has no light sensor (the prototype shows the dimension anyway).
		{Key: assess.Light, Status: StatusNotMeasured, Message: Msg{Key: "srv.dx.dim.light.not_measured"}},
	}
	rep.Tips = tips(t, h, w, waterInDays, rep.Confidence)
	rep.Plan = plan(t, h, w, waterInDays)
	rep.Expert = expert(in, t, w, temp, loc, rep.Score)
	return rep
}

func noData(metric string) Dimension {
	return Dimension{Key: metric, Status: StatusNoData, Message: Msg{Key: "srv.dx.dim.no_data"}}
}

func temperatureDimension(a analysis) Dimension {
	if !a.hasData {
		return noData(a.metric)
	}
	score, value := a.score, round1(a.latest)
	return Dimension{
		Key: a.metric, Status: string(a.level), Score: &score, Value: &value,
		Message: Msg{Key: "srv.dx.dim.temperature." + string(a.level), Params: map[string]any{
			"value_c": value, "ideal_min_c": a.band.IdealMin, "ideal_max_c": a.band.IdealMax,
			"in_ideal_pct": round(a.inIdeal * 100),
		}},
	}
}

func humidityDimension(a analysis) Dimension {
	if !a.hasData {
		return noData(a.metric)
	}
	score, value := a.score, round(a.latest)
	return Dimension{
		Key: a.metric, Status: string(a.level), Score: &score, Value: &value,
		Message: Msg{Key: "srv.dx.dim.humidity." + string(a.level), Params: map[string]any{
			"value": value, "ideal_min": a.band.IdealMin, "ideal_max": a.band.IdealMax,
		}},
	}
}

func soilDimension(a analysis, waterInDays int) Dimension {
	if !a.hasData {
		return noData(a.metric)
	}
	score, value := a.score, round(a.latest)
	key := "srv.dx.dim.soil_moisture." + string(a.level)
	params := map[string]any{"value": value, "ideal_min": a.band.IdealMin, "ideal_max": a.band.IdealMax}
	// Separate wording for "tomorrow": the translations need no plural rules that way.
	switch {
	case a.level == assess.Ideal && waterInDays == 1:
		key += "_forecast_tomorrow"
	case a.level == assess.Ideal && waterInDays > 1:
		key += "_forecast"
		params["days"] = waterInDays
	}
	return Dimension{Key: a.metric, Status: string(a.level), Score: &score, Value: &value, Message: Msg{Key: key, Params: params}}
}

// tips returns at most three pieces of advice, most urgent first.
func tips(t, h, w analysis, waterInDays int, confidence string) []Msg {
	out := []Msg{}
	add := func(key string, params map[string]any) {
		out = append(out, Msg{Key: "srv.dx.tip." + key, Params: params})
	}

	if w.hasData {
		switch w.level {
		case assess.CriticalLow, assess.Low:
			add("water_now", nil)
		case assess.CriticalHigh:
			add("improve_drainage", nil)
		case assess.High:
			add("skip_watering", map[string]any{"ideal_max": w.band.IdealMax})
		}
	}
	if t.hasData {
		switch t.level {
		case assess.CriticalLow, assess.Low:
			add("move_warmer", nil)
		case assess.CriticalHigh, assess.High:
			add("move_cooler", nil)
		}
	}
	if h.hasData {
		switch h.level {
		case assess.CriticalLow, assess.Low:
			add("mist", nil)
		case assess.CriticalHigh, assess.High:
			add("ventilate", nil)
		}
	}
	switch {
	case w.hasData && w.level == assess.Ideal && waterInDays == 1:
		add("water_tomorrow", nil)
	case w.hasData && w.level == assess.Ideal && waterInDays > 1:
		add("water_soon", map[string]any{"days": waterInDays})
	}
	if len(out) == 0 {
		add("keep_going", nil)
	}
	if confidence == ConfidenceLow {
		add("more_data", nil)
	}
	if len(out) > 3 {
		out = out[:3]
	}
	return out
}

// plan lays the advice out over seven days. Day 1 is the day of the report.
func plan(t, h, w analysis, waterInDays int) []PlanDay {
	days := make([]PlanDay, 7)
	for i := range days {
		days[i] = PlanDay{Day: i + 1, Tasks: []Msg{}}
	}
	add := func(day int, key string) {
		days[day-1].Tasks = append(days[day-1].Tasks, Msg{Key: "srv.dx.plan." + key})
	}

	if t.hasData {
		switch t.level {
		case assess.CriticalLow, assess.Low:
			add(1, "move_warmer")
		case assess.CriticalHigh, assess.High:
			add(1, "move_cooler")
		}
	}
	if w.hasData {
		switch {
		case w.level == assess.CriticalLow || w.level == assess.Low:
			add(1, "water")
			add(4, "check_soil")
		case w.level == assess.CriticalHigh || w.level == assess.High:
			add(1, "drain")
			add(4, "check_soil")
		case waterInDays >= 1 && waterInDays <= 6:
			add(waterInDays+1, "water") // "in about N days" counted from today
		default:
			add(4, "check_soil")
		}
	}
	if h.hasData {
		switch h.level {
		case assess.CriticalLow, assess.Low:
			add(2, "mist")
			add(5, "mist")
		case assess.CriticalHigh, assess.High:
			add(2, "ventilate")
		}
	}
	add(3, "observe")
	add(7, "rerun")
	return days
}

// expert builds the members-only part: species-specific risks, a seasonal note and a
// fertiliser schedule (PRD FR-4 and the prototype's "expert diagnosis").
func expert(in Input, t, w analysis, temp series, loc *time.Location, score int) []Section {
	b := in.Bands
	risk := Section{Key: "risk", Items: []Msg{{Key: "srv.dx.expert.risk.species_range", Params: map[string]any{
		"species":          in.SpeciesKey,
		"temp_ideal_min_c": b.Temperature.IdealMin, "temp_ideal_max_c": b.Temperature.IdealMax,
		"rh_ideal_min": b.Humidity.IdealMin, "rh_ideal_max": b.Humidity.IdealMax,
		"soil_ideal_min": b.SoilMoisture.IdealMin, "soil_ideal_max": b.SoilMoisture.IdealMax,
	}}}}
	found := false
	addRisk := func(key string, params map[string]any) {
		risk.Items = append(risk.Items, Msg{Key: "srv.dx.expert.risk." + key, Params: params})
		found = true
	}
	hours := func(v float64) float64 { return math.Max(1, round(v)) }
	if w.hoursAbove >= 1 {
		addRisk("root_rot", map[string]any{"soil_max": b.SoilMoisture.Max, "hours": hours(w.hoursAbove)})
	}
	if w.hoursBelow >= 1 {
		addRisk("drought_stress", map[string]any{"soil_min": b.SoilMoisture.Min, "hours": hours(w.hoursBelow)})
	}
	if t.hoursBelow >= 1 {
		addRisk("cold_stress", map[string]any{"temp_min_c": b.Temperature.Min, "hours": hours(t.hoursBelow)})
	}
	if t.hoursAbove >= 1 {
		addRisk("heat_stress", map[string]any{"temp_max_c": b.Temperature.Max, "hours": hours(t.hoursAbove)})
	}
	if swing := maxDailySwing(temp, loc); swing >= 10 {
		addRisk("swing", map[string]any{"swing_dc": round1(swing)})
	}
	if !found {
		risk.Items = append(risk.Items, Msg{Key: "srv.dx.expert.risk.none"})
	}

	// Without a location the hemisphere is unknown, so "season" is read from the data: the
	// temperature trend over at least two days.
	seasonal := Section{Key: "seasonal"}
	perHour, ok := slope(temp, 12, 48*time.Hour)
	perDay := perHour * 24
	switch {
	case ok && perDay <= -0.3:
		seasonal.Items = []Msg{{Key: "srv.dx.expert.seasonal.cooling", Params: map[string]any{"trend_dc": round1(-perDay)}}}
	case ok && perDay >= 0.3:
		seasonal.Items = []Msg{{Key: "srv.dx.expert.seasonal.warming", Params: map[string]any{"trend_dc": round1(perDay)}}}
	default:
		seasonal.Items = []Msg{{Key: "srv.dx.expert.seasonal.stable"}}
	}

	fertiliser := Section{Key: "fertiliser"}
	switch {
	case in.WaterNeeds == "low": // succulents and other plants that should dry out
		fertiliser.Items = []Msg{{Key: "srv.dx.expert.fertiliser.light", Params: map[string]any{"weeks": 6}}}
	case score >= 70:
		fertiliser.Items = []Msg{{Key: "srv.dx.expert.fertiliser.feed", Params: map[string]any{"weeks": 2}}}
	default:
		fertiliser.Items = []Msg{{Key: "srv.dx.expert.fertiliser.pause"}}
	}
	return []Section{risk, seasonal, fertiliser}
}
