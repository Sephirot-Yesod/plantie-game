package quota

import (
	"testing"
	"time"
)

func TestPeriodFollowsTheLocalCalendarMonth(t *testing.T) {
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	newYork, _ := time.LoadLocation("America/New_York")
	cases := []struct {
		now      string
		loc      *time.Location
		period   string
		resetsAt string
	}{
		{"2026-11-20T10:00:00Z", time.UTC, "2026-11", "2026-12-01T00:00:00Z"},
		// 23:30 UTC on New Year's Eve is already January in Tokyo ...
		{"2026-12-31T23:30:00Z", tokyo, "2027-01", "2027-01-31T15:00:00Z"},
		// ... and 03:00 UTC on the 1st is still the old month in New York.
		{"2026-12-01T03:00:00Z", newYork, "2026-11", "2026-12-01T05:00:00Z"},
		{"2026-02-28T12:00:00Z", time.UTC, "2026-02", "2026-03-01T00:00:00Z"},
	}
	for _, c := range cases {
		now, _ := time.Parse(time.RFC3339, c.now)
		period, resets := Period(now, c.loc)
		if period != c.period || resets.Format(time.RFC3339) != c.resetsAt {
			t.Errorf("Period(%s, %s) = %s, %s; want %s, %s", c.now, c.loc, period, resets.Format(time.RFC3339), c.period, c.resetsAt)
		}
	}
}

func TestLocationFallsBackToUTC(t *testing.T) {
	if Location("").String() != "UTC" || Location("Not/AZone").String() != "UTC" || Location("Europe/Berlin").String() != "Europe/Berlin" {
		t.Error("Location fallback is wrong")
	}
}
