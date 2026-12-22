package rules

import (
	"strings"
	"testing"
	"time"

	"github.com/hmizael/argocd-doctor/internal/model"
)

func slowApp(level int, ms float64) (*model.Snapshot, *model.AppActivity) {
	s := healthy()
	a := s.Logs.Apps["argocd/app-07"]
	a.ByLevel = map[int][]float64{level: {ms, ms, ms, ms}}
	a.TotalMs = ms * 25
	return s, a
}

func TestOutlierSlow(t *testing.T) {
	s, a := slowApp(2, 4000)
	a.StepMs = map[string]float64{"compare_app_state_ms": 9000, "diff_ms": 7000, "git_ms": 1000}
	f := one(t, Outlier{}, s)
	if f.Severity != High {
		t.Errorf("severity = %s", f.Severity)
	}
	contains(t, all(f), "argocd/app-07", "20x the median", "4.0 s", "comparing desired and live state", "splitting")
	if f.YAML != "" {
		t.Error("suggests YAML for a problem that no setting fixes")
	}
}

func TestOutlierSlowManifests(t *testing.T) {
	s, a := slowApp(2, 4000)
	a.StepMs = map[string]float64{"git_ms": 7000, "diff_ms": 1000}
	s.Apps[7].GeneratePaths = ""
	contains(t, one(t, Outlier{}, s).YAML, "manifest-generate-paths", "app-07")
}

func TestOutlierFrequent(t *testing.T) {
	s := healthy()
	a := s.Logs.Apps["argocd/app-07"]
	a.Count, a.PerHour, a.TotalMs = 600, 600, 60000
	a.RefreshedBy[configMap] = 550
	a.RefreshedBy[deployment] = 5
	f := one(t, Outlier{}, s)
	contains(t, all(f), "600 reconciliations/hour", "24x", "ignoreResourceUpdates.ConfigMap", "550 refresh requests")

	// Before v3.5 the cause is only in debug logs.
	a.RefreshedBy = nil
	s.Logs.RefreshLogged = false
	contains(t, one(t, Outlier{}, s).YAML, `controller.log.level: "debug"`)
}

func TestOutlierNoProblem(t *testing.T) {
	t.Run("far from the median but fast", func(t *testing.T) {
		s, _ := slowApp(2, 900)
		s.Logs.Apps["argocd/app-07"].TotalMs = 900
		none(t, Outlier{}, healthySlow(s, 50))
	})
	t.Run("all slow alike", func(t *testing.T) {
		none(t, Outlier{}, healthySlow(healthy(), 9000))
	})
	t.Run("other comparison level", func(t *testing.T) {
		s, _ := slowApp(3, 4000) // nothing to compare level 3 with
		none(t, Outlier{}, s)
	})
	t.Run("a single slow run", func(t *testing.T) {
		s := healthy()
		a := s.Logs.Apps["argocd/app-07"]
		a.ByLevel[2] = append(a.ByLevel[2], 60000)
		none(t, Outlier{}, s)
	})
}

func healthySlow(s *model.Snapshot, ms float64) *model.Snapshot {
	for key, a := range s.Logs.Apps {
		if key != "argocd/app-07" || ms > 1000 {
			a.ByLevel = map[int][]float64{2: {ms, ms, ms}}
		}
	}
	return s
}

func TestOutlierWithoutData(t *testing.T) {
	s := healthy()
	s.Logs.Apps = nil
	s.Config.ControllerLogLevel = "warn"
	wantSkipped(t, Outlier{}, s, `logs at level "warn"`)
	s.Config.ControllerLogLevel = ""
	wantSkipped(t, Outlier{}, s, "no reconciliations")
	s.Logs = model.Logs{Reason: "forbidden"}
	wantSkipped(t, Outlier{}, s, "forbidden")

	s = healthy()
	for i := 4; i < 20; i++ {
		delete(s.Logs.Apps, s.Apps[i].Key())
	}
	wantSkipped(t, Outlier{}, s, "too few")
}

func TestOutlierShortLogs(t *testing.T) {
	s := healthy()
	s.Logs.Span = 3 * time.Minute
	contains(t, strings.Join(none(t, Outlier{}, s).Notes, "\n"), "only cover 3m")
}

func TestOutlierPointsToSelfHealConflict(t *testing.T) {
	s := healthy()
	a := s.Logs.Apps["argocd/app-07"]
	a.Count, a.PerHour = 600, 600
	a.RefreshedBy[configMap] = 550
	a.AutoSyncs["rev-a"] = 30
	f := one(t, Outlier{}, s)
	contains(t, f.Fix, "rule 4")
	if f.YAML != "" {
		t.Error("suggests ignoring updates that are only a symptom")
	}
}
