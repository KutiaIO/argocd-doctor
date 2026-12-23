package rules

import (
	"testing"
	"time"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

// periodic gives every Application this much periodic work, on 40 processors.
func periodic(interval time.Duration, perHour int, ms float64) *model.Snapshot {
	s := healthy()
	s.Logs.Interval = interval
	for _, a := range s.Logs.Apps {
		total := float64(perHour) * ms
		a.Count, a.PerHour, a.TotalMs = perHour, float64(perHour), total*1.2
		a.Periodic = model.Refreshes{Count: perHour, Ms: total, PerHour: float64(perHour), SecondsPerHour: total / 1000}
	}
	return s
}

func TestShortIntervalAtTheLimit(t *testing.T) {
	// 20 Applications, 60 refreshes/hour each, 100 s: 33.3 of 40 processors.
	s := periodic(30*time.Second, 60, 100_000)
	s.Capacity.Controllers[0].Reconcile.Wait, s.Capacity.Controllers[0].Reconcile.PerMinute = 40, 30
	f := one(t, RefreshInterval{}, s)
	contains(t, all(f), "every 30s", "20 Applications", "83% of all", "33.3 of the 40", "cannot keep up", "timeout.reconciliation: 600s", "15m or 1h")
	if f.Severity != High {
		t.Errorf("severity %s", f.Severity)
	}
	s.Logs.Interval = 3 * time.Minute
	if f = one(t, RefreshInterval{}, s); f.Severity != Medium {
		t.Errorf("severity %s with a normal interval", f.Severity)
	}
}

func TestHeavyIntervalBeforeTheLimit(t *testing.T) {
	f := one(t, RefreshInterval{}, periodic(2*time.Minute, 30, 80_000)) // 13.3 of 40
	contains(t, all(f), "no wait yet", "timeout.reconciliation: 600s")
	if f.Severity != Low {
		t.Errorf("severity %s", f.Severity)
	}
}

func TestIntervalWithoutProblem(t *testing.T) {
	none(t, RefreshInterval{}, periodic(10*time.Second, 360, 50))      // short, but cheap
	none(t, RefreshInterval{}, periodic(30*time.Minute, 2, 3_600_000)) // already long
	s := periodic(2*time.Minute, 30, 80_000)                           // other causes weigh more
	for _, a := range s.Logs.Apps {
		a.TotalMs *= 3
	}
	none(t, RefreshInterval{}, s)
	for _, a := range s.Logs.Apps {
		a.Periodic = model.Refreshes{}
	}
	s.Logs.Interval = 0
	if res := none(t, RefreshInterval{}, s); len(res.Notes) != 1 {
		t.Errorf("notes: %v", res.Notes)
	}
}

func TestHardRefreshInterval(t *testing.T) {
	s := periodic(2*time.Minute, 30, 80_000)
	for _, a := range s.Logs.Apps {
		a.Hard, a.Periodic = a.Periodic, model.Refreshes{}
	}
	s.Logs.HardInterval = 2 * time.Minute
	contains(t, all(one(t, RefreshInterval{}, s)), "hard refresh every 2m0s", `timeout.hard.reconciliation: "0"`, "manifest cache")
}

func TestIntervalNeedsLogs(t *testing.T) {
	s := healthy()
	s.Logs = model.Logs{Reason: "no logs"}
	wantSkipped(t, RefreshInterval{}, s, "no logs")
}

func TestSuggestInterval(t *testing.T) {
	for _, c := range []struct {
		current time.Duration
		demand  float64
		want    time.Duration
	}{
		{10 * time.Second, 0.12, 3 * time.Minute},
		{2 * time.Minute, 0.1, 5 * time.Minute},
		{2 * time.Minute, 0.7, 15 * time.Minute},
		{3 * time.Minute, 9, 30 * time.Minute},
	} {
		if got := suggestInterval(c.current, c.demand); got != c.want {
			t.Errorf("%v at %v: got %v, want %v", c.current, c.demand, got, c.want)
		}
	}
}
