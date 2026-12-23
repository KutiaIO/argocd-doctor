package rules

import (
	"strings"
	"testing"
	"time"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

func healing(syncs int, resource model.ResourceRef) *model.Snapshot {
	s := healthy()
	s.Logs.Apps["argocd/app-02"].AutoSyncs = map[string]int{"rev-a": syncs}
	s.Apps[2].LastSync = model.LastSync{Automated: true, HealAttempts: syncs, FinishedAt: time.Now(), Resources: []model.ResourceRef{resource}}
	return s
}

func TestSelfHealConflictWithHPA(t *testing.T) {
	s := healing(13, model.ResourceRef{GroupKind: deployment, Name: "web"})
	s.Apps[2].Managed = append(s.Apps[2].Managed, hpa)
	f := one(t, SelfHealConflict{}, s)
	if f.Severity != Medium {
		t.Errorf("severity = %s", f.Severity)
	}
	contains(t, all(f), "12 repeated automated syncs", "/spec/replicas", "RespectIgnoreDifferences=true", "remove spec.replicas", "not a proven one", "apps/Deployment web")
}

func TestSelfHealConflictWithUnknownController(t *testing.T) {
	f := one(t, SelfHealConflict{}, healing(100, model.ResourceRef{GroupKind: configMap, Name: "settings"}))
	if f.Severity != High {
		t.Errorf("severity = %s", f.Severity)
	}
	contains(t, all(f), "/REPLACE/WITH/FIELD", "kind: ConfigMap", "does not say which field")
	if strings.Contains(all(f), "replicas") {
		t.Error("blames an autoscaler without evidence")
	}
}

func TestSelfHealNoProblem(t *testing.T) {
	ref := model.ResourceRef{GroupKind: configMap, Name: "settings"}
	t.Run("rare drift", func(t *testing.T) { none(t, SelfHealConflict{}, healing(3, ref)) })
	t.Run("many commits", func(t *testing.T) {
		s := healing(1, ref)
		for _, r := range strings.Split("bcdefghijklmnop", "") {
			s.Logs.Apps["argocd/app-02"].AutoSyncs["rev-"+r] = 1
		}
		none(t, SelfHealConflict{}, s)
	})
	t.Run("self-heal off", func(t *testing.T) {
		s := healing(100, ref)
		for i := range s.Apps {
			s.Apps[i].SelfHeal = false
		}
		contains(t, none(t, SelfHealConflict{}, s).Notes[0], "No Application has self-heal")
	})
	t.Run("old attempts and a quiet log", func(t *testing.T) {
		s := healing(1, ref)
		s.Apps[2].LastSync.HealAttempts = 50 // v3 never resets it while the revision is the same
		none(t, SelfHealConflict{}, s)
	})
}

func TestSelfHealWithoutLogs(t *testing.T) {
	s := healing(9, model.ResourceRef{GroupKind: configMap, Name: "settings"})
	s.Logs = model.Logs{Reason: "forbidden"}
	res := evaluate(t, SelfHealConflict{}, s)
	if len(res.Findings) != 1 || res.Findings[0].Severity != Low || len(res.Notes) != 1 {
		t.Fatalf("got %+v", res)
	}
	contains(t, res.Findings[0].Title, "may be")

	s.Apps[2].LastSync.FinishedAt = time.Now().Add(-48 * time.Hour)
	none(t, SelfHealConflict{}, s)
}

func TestSelfHealWithShortLogs(t *testing.T) {
	s := healing(1, model.ResourceRef{GroupKind: configMap, Name: "settings"})
	s.Logs.Span = 5 * time.Minute
	s.Apps[2].LastSync.HealAttempts = 9
	res := evaluate(t, SelfHealConflict{}, s)
	if len(res.Findings) != 1 || res.Findings[0].Severity != Low {
		t.Fatalf("got %+v", res)
	}
	contains(t, res.Notes[0], "only cover 5m")
}

// Before v2.13, the status has no attempt counter and syncs repeat every 5 seconds.
func TestSelfHealBeforeTheAttemptCounter(t *testing.T) {
	old := func(syncs int) *model.Snapshot {
		s := healing(syncs, model.ResourceRef{GroupKind: configMap, Name: "settings"})
		s.ArgoVersion, s.Logs.Span = "v2.12.3", 15*time.Minute
		s.Apps[2].LastSync.HealAttempts = 0
		return s
	}
	s := old(180)
	res := evaluate(t, SelfHealConflict{}, s)
	if len(res.Findings) != 1 || res.Findings[0].Severity != High || len(res.Notes) != 0 {
		t.Fatalf("got %+v", res)
	}
	contains(t, all(res.Findings[0]), "The last self-heal corrected: ConfigMap settings", "kind: ConfigMap")
	if plan := InspectPlan(s); len(plan.Resources) != 1 || plan.Resources[0].Ref.Name != "settings" {
		t.Errorf("--inspect would watch %+v", plan.Resources)
	}

	none(t, SelfHealConflict{}, old(1))

	s.Logs = model.Logs{Reason: "forbidden"}
	wantSkipped(t, SelfHealConflict{}, s, "only the controller logs")
}
