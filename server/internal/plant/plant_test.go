package plant

import (
	"testing"
	"time"
)

func TestNextReminderKeepsTheWallClockTime(t *testing.T) {
	berlin, _ := time.LoadLocation("Europe/Berlin")
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	cases := []struct {
		name   string
		minute int16
		now    time.Time
		loc    *time.Location
		want   string
	}{
		{"later today", 540, at("2026-11-20T06:00:00Z"), time.UTC, "2026-11-20T09:00:00Z"},
		{"already passed: tomorrow", 540, at("2026-11-20T09:00:00Z"), time.UTC, "2026-11-21T09:00:00Z"},
		// 09:00 in Berlin is 07:00 UTC in summer and 08:00 UTC in winter; the reminder that
		// follows the clock change must still ring at 09:00 local.
		{"night before the clocks go back", 540, at("2026-10-24T10:00:00Z"), berlin, "2026-10-25T08:00:00Z"},
		{"summer morning", 540, at("2026-07-01T00:00:00Z"), berlin, "2026-07-01T07:00:00Z"},
	}
	for _, c := range cases {
		if got := NextReminder(c.minute, c.now, c.loc).Format(time.RFC3339); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestParseClock(t *testing.T) {
	if m, ok := parseClock("07:30"); !ok || m != 450 {
		t.Errorf("07:30 -> %d %v", m, ok)
	}
	for _, bad := range []string{"24:00", "7:5", "noon", ""} {
		if _, ok := parseClock(bad); ok {
			t.Errorf("%q should not parse", bad)
		}
	}
}
