// Package assess places a sensor value in a plant's comfort bands.
//
// This is the simple band model of the older plantie backend (its
// doc/EMOJI-MOOD-ALGORITHM.md, "legacy algorithm"): each metric has four thresholds
// min < ideal_min < ideal_max < max, giving five levels. It has no memory and no
// hysteresis, so a value sitting on a threshold can flip between two levels from one
// reading to the next; plantie's risk engine exists to fix that and can replace this
// later without changing the API.
package assess

import "math"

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
	// VPD is the plant type's vapour-pressure-deficit band in kPa, when it has one. It is
	// what the plant-type data really says about air humidity (see At); Humidity above is
	// the same band expressed in percent at the type's ideal temperature.
	VPD *Band
}

// At returns the bands to judge a reading taken at the given air temperature.
//
// How dry air is for a plant depends on temperature as well as on relative humidity: 45 %
// is comfortable at 18 °C and parching at 30 °C. The plant-type data (taken from plantie,
// which judges air by vapour pressure deficit) therefore gives a VPD band, and the humidity
// band in percent is worked out from it for the temperature of the moment. Without a VPD
// band or without a temperature, the fixed humidity band is used.
func (b Bands) At(temperatureC *float64) Bands {
	if b.VPD == nil || temperatureC == nil {
		return b
	}
	b.Humidity = HumidityBandFromVPD(*b.VPD, *temperatureC)
	return b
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

// SaturationVapourPressure is the most water vapour air can hold at a temperature, in kPa
// (Tetens' formula, the one plantie's risk engine uses).
func SaturationVapourPressure(temperatureC float64) float64 {
	return 0.6108 * math.Exp(17.27*temperatureC/(temperatureC+237.3))
}

// VPD is the vapour pressure deficit in kPa of air at a temperature (°C) and relative
// humidity (%): how much more water vapour the air could take up. Never negative.
func VPD(temperatureC, humidityPct float64) float64 {
	return math.Max(0, SaturationVapourPressure(temperatureC)*(1-humidityPct/100))
}

// HumidityBandFromVPD expresses a VPD band (kPa) as a relative-humidity band (%) at one
// temperature. The order turns around: a high deficit is dry air, so the band's upper VPD
// limit becomes the lower humidity limit. Values are whole percent (so that what is shown
// is exactly what a reading is judged by) and clamped to 0..100, which in cold air can
// make limits coincide (air at 5 °C cannot reach the deficit that would be too dry).
func HumidityBandFromVPD(vpd Band, temperatureC float64) Band {
	es := SaturationVapourPressure(temperatureC)
	rh := func(deficit float64) float64 {
		return math.Round(math.Min(100, math.Max(0, 100*(1-deficit/es))))
	}
	return Band{Min: rh(vpd.Max), IdealMin: rh(vpd.IdealMax), IdealMax: rh(vpd.IdealMin), Max: rh(vpd.Min)}
}
