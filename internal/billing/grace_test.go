package billing

import (
	"testing"
	"time"
)

func TestGrace(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	day := 24 * time.Hour
	cases := []struct {
		name     string
		status   string
		failedAt *time.Time
		paused   bool
		left     int
	}{
		{"active", "active", nil, false, 0},
		{"just failed", "failed", ago(0), false, 10},
		{"failed without date", "failed", nil, false, 10},
		{"day 9 and a bit", "failed", ago(9*day + time.Hour), false, 1},
		{"day 10 ends", "failed", ago(10 * day), true, 0},
		{"day 11", "failed", ago(11 * day), true, 0},
	}
	for _, c := range cases {
		g := Grace(c.status, c.failedAt, now)
		if g.Paused != c.paused || g.DaysLeft != c.left || g.Failed != (c.status == "failed") {
			t.Errorf("%s: got %+v, want paused=%v left=%d", c.name, g, c.paused, c.left)
		}
	}
}
