package assess

import "testing"

func TestBandLevelBoundaries(t *testing.T) {
	b := Band{Min: 10, IdealMin: 18, IdealMax: 28, Max: 35}
	cases := []struct {
		v    float64
		want Level
	}{
		{-5, CriticalLow}, {9.9, CriticalLow},
		{10, Low}, {17.9, Low}, // exactly min is "low", not critical
		{18, Ideal}, {23, Ideal}, {28, Ideal}, // both ends of the ideal range are ideal
		{28.1, High}, {35, High}, // exactly max is "high", not critical
		{35.1, CriticalHigh}, {60, CriticalHigh},
	}
	for _, c := range cases {
		if got := b.Level(c.v); got != c.want {
			t.Errorf("Level(%v) = %s, want %s", c.v, got, c.want)
		}
	}
	if !CriticalLow.Critical() || !CriticalHigh.Critical() || Low.Critical() || Ideal.Problem() || !High.Problem() {
		t.Error("Critical/Problem classification is wrong")
	}
}

// plantie's formula: e_s(T) = 0.6108·exp(17.27T/(T+237.3)) kPa.
func TestVapourPressureDeficit(t *testing.T) {
	near := func(got, want, tolerance float64) bool { return got > want-tolerance && got < want+tolerance }
	if es := SaturationVapourPressure(25); !near(es, 3.168, 0.002) {
		t.Errorf("saturation pressure at 25 °C = %.4f kPa", es)
	}
	if v := VPD(25, 60); !near(v, 1.267, 0.002) {
		t.Errorf("VPD at 25 °C and 60 %% = %.4f kPa", v)
	}
	if VPD(20, 100) != 0 || VPD(20, 130) != 0 {
		t.Error("saturated air has no deficit, and a sensor reading above 100 % must not make it negative")
	}
}

// The same air is drier for a plant when it is warmer, so the humidity range that counts
// as ideal moves up with temperature (Monstera deliciosa, plantie's band 0.3/0.6/1.1/1.4 kPa).
func TestHumidityBandFollowsTemperature(t *testing.T) {
	monstera := Bands{
		Humidity: Band{Min: 56, IdealMin: 65, IdealMax: 81, Max: 91}, // at 25 °C, as stored
		VPD:      &Band{Min: 0.3, IdealMin: 0.6, IdealMax: 1.1, Max: 1.4},
	}
	at := func(c float64) Band { return monstera.At(&c).Humidity }

	if got := at(25); got != monstera.Humidity {
		t.Errorf("at the reference temperature the stored band must come back: %+v", got)
	}
	cool, warm := at(18), at(30)
	if !(cool.IdealMin < monstera.Humidity.IdealMin && monstera.Humidity.IdealMin < warm.IdealMin) {
		t.Errorf("ideal_min should rise with temperature: 18 °C %v, 25 °C %v, 30 °C %v", cool.IdealMin, monstera.Humidity.IdealMin, warm.IdealMin)
	}
	// 50 % is fine in a cool room and too dry in a hot one.
	if l := cool.Level(50); l != Ideal {
		t.Errorf("50 %% at 18 °C = %s (band %+v), want ideal", l, cool)
	}
	if l := warm.Level(50); l != CriticalLow {
		t.Errorf("50 %% at 30 °C = %s (band %+v), want critical_low", l, warm)
	}
	// Cold air cannot be too dry for the plant: the lower limits fall to zero.
	if cold := at(4); cold.Min != 0 || cold.Level(5) == CriticalLow {
		t.Errorf("at 4 °C: %+v", cold)
	}
	for _, c := range []float64{-10, 0, 4, 12, 18, 25, 30, 38, 45} {
		b := at(c)
		if !(0 <= b.Min && b.Min <= b.IdealMin && b.IdealMin <= b.IdealMax && b.IdealMax <= b.Max && b.Max <= 100) {
			t.Errorf("at %v °C the band is out of order: %+v", c, b)
		}
	}
	// Without a VPD band, or without a temperature, the stored band is used.
	if got := (Bands{Humidity: monstera.Humidity}).At(new(float64)).Humidity; got != monstera.Humidity {
		t.Errorf("no VPD band: %+v", got)
	}
	if got := monstera.At(nil).Humidity; got != monstera.Humidity {
		t.Errorf("no temperature: %+v", got)
	}
}
