package rules

import (
	"testing"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

// oversized makes the first Application large, with this time for each
// reconciliation in the steps that depend on its size.
func oversized(ms float64) *model.Snapshot {
	s := healthy()
	s.Apps[0].Resources, s.Apps[0].Namespaces = 1200, 1
	s.Apps[0].KindCounts = map[model.GroupKind]int{configMap: 1100, deployment: 60, widget: 30, hpa: 10}
	a := s.Logs.Apps[s.Apps[0].Key()]
	a.StepMs = map[string]float64{"git_ms": 500, "diff_ms": 20 * ms, "live_ms": 5 * ms, "compare_app_state_ms": 99e6}
	a.TotalMs = 25 * ms
	return s
}

func TestOversizedApplication(t *testing.T) {
	s := oversized(4000)
	f := one(t, OversizedApp{}, s)
	contains(t, all(f), "argocd/app-00 has 1200 resources", "median of all Applications is 12", "4.0 s", "ConfigMap (1100), apps/Deployment (60), example.com/Widget (30)", "4 types", "comparing desired and live", "Prune=false", "each component")
	if f.Severity != High || f.Subject != "argocd/app-00" || f.Measure.Value != 4000 {
		t.Errorf("got %+v", f)
	}
	s.Apps[0].Namespaces = 6
	contains(t, one(t, OversizedApp{}, s).Fix, "6 namespaces")
	for key, a := range s.Logs.Apps {
		if key != s.Apps[0].Key() {
			a.TotalMs *= 100
		}
	}
	if f = one(t, OversizedApp{}, s); f.Severity != Low {
		t.Errorf("severity %s with a small share of the time", f.Severity)
	}
}

func TestLargeButFastApplication(t *testing.T) {
	res := none(t, OversizedApp{}, oversized(300))
	if len(res.Notes) != 1 {
		t.Errorf("notes: %v", res.Notes)
	}
	// Slow for another reason: the manifests.
	s := oversized(300)
	s.Logs.Apps[s.Apps[0].Key()].StepMs["git_ms"] = 9e6
	none(t, OversizedApp{}, s)
}

func TestOversizedNeedsLogs(t *testing.T) {
	s := oversized(4000)
	delete(s.Logs.Apps, s.Apps[0].Key())
	if res := none(t, OversizedApp{}, s); len(res.Notes) != 1 || len(res.Unchecked) != 1 {
		t.Errorf("notes: %v", res.Notes)
	}
	s.Logs = model.Logs{Reason: "no logs"}
	wantSkipped(t, OversizedApp{}, s, "no logs")
	s = healthy() // nothing is large, so the logs are not needed
	s.Logs = model.Logs{Reason: "no logs"}
	none(t, OversizedApp{}, s)
}
