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
