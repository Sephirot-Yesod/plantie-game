package telemetry

import (
	"testing"
	"time"
)

func TestWindow(t *testing.T) {
	kolkata, _ := time.LoadLocation("Asia/Kolkata")
	berlin, _ := time.LoadLocation("Europe/Berlin")
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }

	cases := []struct {
		name, rng string
		now       time.Time
		loc       *time.Location
		unit      string
		from, to  string
	}{
		{"24h is 144 ten-minute slots ending with the current one", Range24h, at("2026-11-20T10:07:30Z"), time.UTC, Unit10Min, "2026-11-19T10:10:00Z", "2026-11-20T10:10:00Z"},
		{"7d is 168 hours ending with the current one", Range7d, at("2026-11-20T10:07:30Z"), time.UTC, UnitHour, "2026-11-13T11:00:00Z", "2026-11-20T11:00:00Z"},
		{"hours in a half-hour zone start at :30 UTC", Range7d, at("2026-11-20T10:07:30Z"), kolkata, UnitHour, "2026-11-13T10:30:00Z", "2026-11-20T10:30:00Z"},
		{"30d is thirty local days including today", Range30d, at("2026-11-20T10:07:30Z"), time.UTC, UnitDay, "2026-10-22T00:00:00Z", "2026-11-21T00:00:00Z"},
		// The window crosses the end of summer time: its first days start at 22:00 UTC, its last at 23:00 UTC.
		{"30d across a DST change", Range30d, at("2026-11-10T12:00:00Z"), berlin, UnitDay, "2026-10-11T22:00:00Z", "2026-11-10T23:00:00Z"},
	}
	for _, c := range cases {
		unit, from, to := Window(c.rng, c.now, c.loc)
		if unit != c.unit || from.UTC().Format(time.RFC3339) != c.from || to.UTC().Format(time.RFC3339) != c.to {
			t.Errorf("%s: got %s [%s, %s), want %s [%s, %s)", c.name, unit, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339), c.unit, c.from, c.to)
		}
	}
}
