package rules

import (
	"fmt"
	"math"
	"time"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

// Thresholds of rule 8. They are heuristics: Argo CD documents no limit.
const (
	periodicShare   = 0.50 // of all reconciliation time
	periodicLimited = 0.10 // of the processors, when Argo CD is at a limit
	periodicHeavy   = 0.25 // of the processors, before any limit
	periodicTarget  = 0.10 // of the processors, with the suggested interval
	periodicMin     = 20   // reconciliations, to have a meaningful share
	shortInterval   = 2 * time.Minute
)

// intervals are the values that the rule suggests. It starts at the longest
// default, 3 minutes in v2.14, against 2 to 3 minutes with jitter in v3. It stops at 30 minutes,
// because Argo CD keeps the state of an Application in its cache for 1 hour.
var intervals = []time.Duration{3 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 30 * time.Minute}

// RefreshInterval finds a periodic refresh that is too frequent for the number
// of Applications.
type RefreshInterval struct{}

func (RefreshInterval) ID() string   { return "8" }
func (RefreshInterval) Name() string { return "Reconciliation too frequent" }
func (RefreshInterval) Description() string {
	return "A periodic refresh interval that is too short for the number of Applications, with a suggested value. Needs controller logs at info level."
}

func (RefreshInterval) Evaluate(s *model.Snapshot) Result {
	if reason := reconcileUnavailable(s); reason != "" {
		return skipped(reason)
	}
	var soft, hard model.Refreshes
	total, apps := 0.0, 0
	for _, a := range s.Logs.Apps {
		if a.Count == 0 {
			continue
		}
		apps++
		total += a.TotalMs
		add(&soft, a.Periodic)
		add(&hard, a.Hard)
	}
	if soft.Count+hard.Count == 0 {
		return Result{Notes: []string{"The logs have no periodic refresh in this period, so the interval costs nothing. This is normal when it is off or longer than the period."}}
	}
	main, interval := soft, s.Logs.Interval
	if hard.Ms > soft.Ms {
		main, interval = hard, s.Logs.HardInterval
	}
	share := 0.0
	if total > 0 {
		share = (soft.Ms + hard.Ms) / total
	}
	processors := 0
	for _, c := range s.Capacity.Controllers {
		processors += c.Reconcile.Processors
	}
	if processors == 0 {
		processors = s.Config.StatusProcessors * s.Controllers
	}
	if processors == 0 || share < periodicShare || soft.Count+hard.Count < periodicMin || interval >= intervals[len(intervals)-1] {
		return Result{}
	}
	used := (soft.SecondsPerHour + hard.SecondsPerHour) / 3600 / float64(processors)
	limited := atAnyLimit(s)
	if used < periodicLimited || (used < periodicHeavy && limited == "") {
		return Result{}
	}

	f := Finding{
		Subject: "refresh interval", Severity: Low,
		Title:   fmt.Sprintf("A refresh every %s is too frequent for %s", interval, plural(apps, "Application", "Applications")),
		Measure: &Measure{used * 100, "% of the processors on periodic refreshes"},
		Evidence: []string{
			fmt.Sprintf("Periodic refreshes take %.0f%% of all reconciliation time in the logs. They happen because time passed, not because something changed.", share*100),
			fmt.Sprintf("They keep %s of the %d processors that compare Applications busy, on average (%.0f%%).", Number(used*float64(processors)), processors, used*100),
		},
		Impact: "This work competes with real changes for the same processors. There is no wait yet, but it grows with each new Application.",
	}
	if limited != "" {
		f.Severity = Medium
		f.Evidence = append(f.Evidence, fmt.Sprintf("The %s is at its limit, as rule 6 shows.", limited))
		f.Impact = "This work competes with real changes for the same processors, so commits and syncs wait longer."
		if interval < shortInterval {
			f.Severity = High
		}
	}
	// Up to, because the jitter makes each interval a little longer.
	expected := float64(apps) * float64(time.Hour) / float64(interval)
	if late := main.PerHour < 0.7*expected && limited != ""; late {
		f.Evidence = append(f.Evidence, fmt.Sprintf("Argo CD completes %s periodic refreshes/hour, and this interval asks for up to %s, so it cannot keep up.", Number(main.PerHour), Number(expected)))
	}
	if hard.Ms > soft.Ms {
		f.Subject, f.Title = "hard refresh interval", fmt.Sprintf("A periodic hard refresh every %s is too frequent for %s", interval, plural(apps, "Application", "Applications"))
		f.Fix = "Turn off the periodic hard refresh. It ignores the manifest cache, so the repo-server generates everything again, and it is off by default. The normal periodic refresh still finds new commits."
		f.YAML = "# argocd-cm. Restart the application controller to apply it.\ndata:\n  timeout.hard.reconciliation: \"0\"\n"
		f.Risk = "Low. Manifests that change without a new commit, such as those with a remote Kustomize base on a branch, need a manual hard refresh."
		return Result{Findings: []Finding{f}}
	}
	demand := expected * main.Ms / float64(main.Count) / 1000 / 3600 / float64(processors)
	value := suggestInterval(interval, demand)
	f.Fix = fmt.Sprintf("Refresh every %s instead. With webhooks, Argo CD still sees each commit at once, and its documentation suggests 15m or 1h in that case. It advises against 0, which turns the refresh off.", duration(value))
	f.YAML = fmt.Sprintf("# argocd-cm. Restart the application controller and the repo-server to apply it.\ndata:\n  timeout.reconciliation: %ds\n", int(value.Seconds()))
	f.Risk = fmt.Sprintf("Low with webhooks. Without them, Argo CD can take about %s to see a commit. Self-heal does not depend on this interval.", duration(value))
	return Result{Findings: []Finding{f}}
}

func add(total *model.Refreshes, r model.Refreshes) {
	total.Count += r.Count
	total.Ms += r.Ms
	total.PerHour += r.PerHour
	total.SecondsPerHour += r.SecondsPerHour
}

// atAnyLimit names the first component that rule 6 reports as the limit.
func atAnyLimit(s *model.Snapshot) string {
	for _, c := range s.Capacity.Controllers {
		if queueLimited(c.Reconcile) {
			return "reconciliation queue"
		}
	}
	if _, limited := repoServerFinding(s); limited {
		return "repo-server"
	}
	return ""
}

// suggestInterval brings the periodic work down to periodicTarget. demand is the
// share of the processors that the current interval asks for. The result is at
// least twice the current interval.
func suggestInterval(current time.Duration, demand float64) time.Duration {
	want := time.Duration(float64(current) * math.Max(2, demand/periodicTarget))
	for _, v := range intervals {
		if v >= want {
			return v
		}
	}
	return intervals[len(intervals)-1]
}
