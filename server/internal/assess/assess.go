// Package assess places a sensor value in a plant's comfort bands.
//
// This is the simple band model of the older plantie backend (its
// doc/EMOJI-MOOD-ALGORITHM.md, "legacy algorithm"): each metric has four thresholds
// min < ideal_min < ideal_max < max, giving five levels. It has no memory and no
// hysteresis, so a value sitting on a threshold can flip between two levels from one
// reading to the next; plantie's risk engine exists to fix that and can replace this
// later without changing the API.
package assess

// Level is where a value sits relative to a band.
type Level string

// Levels, from too little to too much.
const (
	CriticalLow  Level = "critical_low"
	Low          Level = "low"
	Ideal        Level = "ideal"
	High         Level = "high"
	CriticalHigh Level = "critical_high"
)

// Band is the four thresholds of one metric.
type Band struct {
	Min      float64
	IdealMin float64
	IdealMax float64
	Max      float64
}

// Level classifies a value. Boundaries belong to the better level: exactly ideal_min is
// ideal, exactly min is low rather than critical.
func (b Band) Level(v float64) Level {
	switch {
	case v < b.Min:
		return CriticalLow
	case v < b.IdealMin:
		return Low
	case v <= b.IdealMax:
		return Ideal
	case v <= b.Max:
		return High
	default:
		return CriticalHigh
	}
}

// Critical reports whether a level is one of the two extremes.
func (l Level) Critical() bool { return l == CriticalLow || l == CriticalHigh }

// Problem reports whether a level is anything other than ideal.
func (l Level) Problem() bool { return l != Ideal }

// Metric names used across the API.
const (
	Temperature  = "temperature"
	Humidity     = "humidity"
	SoilMoisture = "soil_moisture"
	Light        = "light"
)

// Bands holds the thresholds of a plant type: temperature in °C, air humidity and soil
// moisture in percent.
type Bands struct {
	Temperature  Band
	Humidity     Band
	SoilMoisture Band
}

// For returns the band of a metric.
func (b Bands) For(metric string) Band {
	switch metric {
	case Temperature:
		return b.Temperature
	case Humidity:
		return b.Humidity
	default:
		return b.SoilMoisture
	}
}
