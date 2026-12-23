package rules

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/hmizael/argocd-doctor/internal/model"
)

const server = "https://kubernetes.default.svc"

var (
	configMap  = model.GroupKind{Kind: "ConfigMap"}
	widget     = model.GroupKind{Group: "example.com", Kind: "Widget"}
	deployment = model.GroupKind{Group: "apps", Kind: "Deployment"}
	hpa        = model.GroupKind{Group: "autoscaling", Kind: "HorizontalPodAutoscaler"}
)

// healthy returns an installation where no rule should find anything.
func healthy() *model.Snapshot {
	s := &model.Snapshot{
		Namespace: "argocd", Controllers: 2,
		Config: model.Config{Known: true, IgnoreUpdatesEnabled: true, IgnoreAllStatus: true, IgnoreRules: map[model.GroupKind]bool{}},
		Events: model.Events{Available: true, Source: "controller endpoints", Window: time.Minute, Rates: []model.EventRate{
			{Server: server, GroupKind: configMap, PerMinute: 5},
			{Server: server, GroupKind: deployment, PerMinute: 8},
		}},
		GitRequests: []model.GitRequests{
			{Repo: "https://git.example.com/org/mono.git", Type: "fetch", PerHour: 6, MeanSeconds: 1.5, Samples: 6},
			{Repo: "https://git.example.com/org/mono.git", Type: "ls-remote", PerHour: 30, MeanSeconds: 0.3, Samples: 30},
		},
		Logs: model.Logs{Available: true, Span: time.Hour, RefreshLogged: true, Interval: 2 * time.Minute, Apps: map[string]*model.AppActivity{}},
		Capacity: model.Capacity{
			Controllers: []model.ControllerLoad{quiet("controller-0"), quiet("controller-1")},
			RepoServers: []model.RepoServerLoad{{Pod: "repo-0"}},
		},
		Shards: []model.Shard{
			{Name: "controller-0", Apps: 10, Clusters: []string{server}, ReconcileSeconds: 10},
			{Name: "controller-1", Apps: 10, Clusters: []string{"https://b"}, ReconcileSeconds: 12},
		},
	}
	for i := range 20 {
		app := model.Application{
			Namespace: "argocd", Name: fmt.Sprintf("app-%02d", i), GeneratePaths: ".", SelfHeal: true,
			Sources: []model.Source{{RepoURL: "https://git.example.com/org/mono.git", Path: fmt.Sprintf("apps/%d", i)}},
			Managed: []model.GroupKind{configMap, deployment}, Resources: 12, Namespaces: 1,
			KindCounts: map[model.GroupKind]int{configMap: 10, deployment: 2},
		}
		s.Apps = append(s.Apps, app)
		a := model.NewAppActivity()
		a.Count, a.PerHour, a.TotalMs = 25, 25, 25*200
		for range 25 {
			a.ByLevel[2] = append(a.ByLevel[2], 200)
		}
		a.StepMs = map[string]float64{"git_ms": 2000, "diff_ms": 1000, "compare_app_state_ms": 5000}
		a.Periodic = model.Refreshes{Count: 22, Ms: 22 * 200, PerHour: 22, SecondsPerHour: 4.4}
		a.AutoSyncs = map[string]int{"rev-a": 1, "rev-b": 1}
		s.Logs.Apps[app.Key()] = a
	}
	return s
}

func evaluate(t *testing.T, r Rule, s *model.Snapshot) Result {
	t.Helper()
	res := Run(s, []Rule{r})[0]
	for _, f := range res.Findings {
		if f.Subject == "" || f.Severity == "" || f.Title == "" || len(f.Evidence) == 0 || f.Impact == "" || f.Fix == "" || f.Risk == "" {
			t.Errorf("incomplete finding: %+v", f)
		}
		for _, doc := range strings.Split(f.YAML, "\n---\n") {
			var out map[string]any
			if err := yaml.Unmarshal([]byte(doc), &out); err != nil {
				t.Errorf("suggested YAML is not valid: %v\n%s", err, doc)
			}
			// Values such as resource.exclusions are YAML inside YAML.
			data, _ := out["data"].(map[string]any)
			for key, value := range data {
				var inner any
				if err := yaml.Unmarshal([]byte(value.(string)), &inner); err != nil {
					t.Errorf("value of %s is not valid: %v", key, err)
				}
			}
		}
	}
	return res
}

func one(t *testing.T, r Rule, s *model.Snapshot) Finding {
	t.Helper()
	res := evaluate(t, r, s)
	if len(res.Findings) != 1 {
		t.Fatalf("got %d findings, want 1: %+v", len(res.Findings), res)
	}
	return res.Findings[0]
}

func none(t *testing.T, r Rule, s *model.Snapshot) Result {
	t.Helper()
	res := evaluate(t, r, s)
	if res.Status != OK || len(res.Findings) != 0 {
		t.Fatalf("got status %q and %+v, want no problem", res.Status, res.Findings)
	}
	return res
}

func wantSkipped(t *testing.T, r Rule, s *model.Snapshot, reason string) {
	t.Helper()
	res := evaluate(t, r, s)
	if res.Status != Skipped || !strings.Contains(res.Reason, reason) {
		t.Fatalf("got status %q and reason %q, want skipped with %q", res.Status, res.Reason, reason)
	}
}

func contains(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("missing %q in:\n%s", p, text)
		}
	}
}

func all(f Finding) string {
	return strings.Join([]string{f.Title, strings.Join(f.Evidence, "\n"), f.Impact, f.Fix, f.YAML, f.Risk}, "\n")
}

func TestHealthyInstallation(t *testing.T) {
	for _, r := range All() {
		t.Run(r.Name(), func(t *testing.T) { none(t, r, healthy()) })
	}
}

func TestRulesAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range All() {
		if seen[r.ID()] || r.Name() == "" || r.Description() == "" {
			t.Errorf("rule %q is repeated or incomplete", r.ID())
		}
		seen[r.ID()] = true
	}
}

func TestDuration(t *testing.T) {
	for in, want := range map[time.Duration]string{
		20 * time.Second: "20s", time.Minute: "1m", 90 * time.Minute: "1h30m", time.Hour: "1h", 24 * time.Hour: "24h", 10 * time.Minute: "10m",
	} {
		if got := duration(in); got != want {
			t.Errorf("duration(%v) = %q, want %q", in, got, want)
		}
	}
}
