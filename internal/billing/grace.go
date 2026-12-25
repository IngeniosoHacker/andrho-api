package billing

import "time"

// GraceDays: after a monthly charge fails the account keeps everything for
// this many days, with no extra charge. Then the dashboard shows only
// "Tu pago" until it pays; the site, the ERP and the buyers' messages keep
// running (the client's customers are not cut off).
const GraceDays = 10

// GraceState is where an account stands after a failed charge.
type GraceState struct {
	Failed   bool       `json:"failed"`
	Paused   bool       `json:"paused"`    // grace over: the panel shows only "Tu pago"
	DaysLeft int        `json:"days_left"` // whole days still in grace (0 once paused)
	Ends     *time.Time `json:"ends,omitempty"`
}

// Grace computes the state for a plan's billing status and first failure.
// A failed plan without a recorded failure (failed before the column
// existed) starts its grace now, so nobody is paused by surprise.
func Grace(status string, failedAt *time.Time, now time.Time) GraceState {
	if status != "failed" {
		return GraceState{}
	}
	from := now
	if failedAt != nil {
		from = *failedAt
	}
	ends := from.Add(GraceDays * 24 * time.Hour)
	g := GraceState{Failed: true, Ends: &ends}
	if !now.Before(ends) {
		g.Paused = true
		return g
	}
	left := ends.Sub(now)
	g.DaysLeft = int((left + 24*time.Hour - 1) / (24 * time.Hour)) // round up: 1 day left until it ends
	return g
}
