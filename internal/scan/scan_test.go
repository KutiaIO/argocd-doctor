package scan

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hmizael/argocd-doctor/internal/model"
	"github.com/hmizael/argocd-doctor/internal/rules"
)

const secretWord = "acme"

// troubled has a problem for every rule, and "acme" in every name.
func troubled() *model.Snapshot {
	widget := model.GroupKind{Group: "example.com", Kind: "Widget"}
	deployment := model.GroupKind{Group: "apps", Kind: "Deployment"}
	server := "https://k8s.acme.internal"
	s := &model.Snapshot{
		Context: "acme-prod", Namespace: "acme-argocd", Controllers: 2, ArgoVersion: "v3.6.7",
		Config: model.Config{Known: true, IgnoreUpdatesEnabled: true, IgnoreAllStatus: true},
		Events: model.Events{Available: true, Source: "Prometheus", Window: time.Hour, Rates: []model.EventRate{{Server: server, GroupKind: widget, PerMinute: 900}}},
		Logs:   model.Logs{Available: true, Span: time.Hour, Interval: 30 * time.Second, Apps: map[string]*model.AppActivity{}},
		Shards: []model.Shard{
			{Name: "acme-controller-0", Apps: 30, Clusters: []string{server, "https://acme-2"}, ReconcileSeconds: 100},
			{Name: "acme-controller-1", ReconcileSeconds: 1},
		},
		ClusterNames: map[string]string{server: "acme-prod-eu"},
		GitRequests:  []model.GitRequests{{Repo: "https://git.acme.com/x/mono", Type: "fetch", PerHour: 5, MeanSeconds: 12, Samples: 5}},
		AppSets:      []model.ApplicationSet{{Namespace: "acme-argocd", Name: "acme-set"}},
		Warnings:     []model.Warning{{Message: "Something failed.", Detail: "dial k8s.acme.internal"}},
	}
	for i := range 30 {
		app := model.Application{
			Namespace: "acme-argocd", Name: fmt.Sprintf("acme-app-%d", i), SelfHeal: true,
			Sources: []model.Source{{RepoURL: "https://git.acme.com/x/mono.git", Path: fmt.Sprintf("acme/%d", i), TargetRevision: "acme-main",
				ValueFiles: []string{"../acme.yaml", "/acme/v.yaml", "$acme/v.yaml"}}},
		}
		if i == 0 {
			app.Sources[0].RepoURL = "git@git.acme.com:x/mono.git"
		}
		if i == 29 {
			app.Sources[0].TargetRevision = "v1.2.3"
		}
		a := model.NewAppActivity()
		a.Count, a.PerHour, a.TotalMs = 20, 20, 2000
		a.ByLevel[2] = []float64{100, 100, 100}
		a.Periodic = model.Refreshes{Count: 18, Ms: 1800, PerHour: 18, SecondsPerHour: 1500}
		if i == 6 {
			app.Resources, app.Namespaces, app.KindCounts = 900, 3, map[model.GroupKind]int{widget: 900}
			a.StepMs["diff_ms"] = 3 * 2000
		}
		if i == 4 {
			a.ByLevel[2] = []float64{9000, 9000, 9000}
			a.StepMs["git_ms"] = 9000
		}
		if i == 5 {
			a.AutoSyncs["acme-revision"] = 20
			app.LastSync = model.LastSync{Automated: true, HealAttempts: 19, Resources: []model.ResourceRef{{GroupKind: deployment, Name: "acme-web"}}}
		}
		s.Apps = append(s.Apps, app)
		s.Logs.Apps[app.Key()] = a
	}
	s.Capacity = model.Capacity{
		Controllers: []model.ControllerLoad{{Pod: "acme-controller-0", Reconcile: model.QueueLoad{Processors: 20, Busy: 20, Wait: 9, PerMinute: 90}}},
		RepoServers: []model.RepoServerLoad{{Pod: "acme-repo-server-0"}},
	}
	op := model.Writer{Manager: "acme-operator"}
	key := model.FieldPath{"metadata", "annotations", "acme.com/tick"}
	s.Inspection = model.Inspection{Requested: true, Duration: time.Minute,
		Kinds: []model.KindInspection{
			{Server: server, GroupKind: widget, Updates: 10, Objects: 1, Patterns: []model.UpdatePattern{{Count: 10, Fields: []model.FieldChange{{Path: key, Writer: op}}}}},
		},
		Resources: []model.ResourceInspection{
			{App: "acme-argocd/acme-app-5", Server: server, Ref: model.ResourceRef{GroupKind: deployment, Namespace: "acme-ns", Name: "acme-web"},
				Drifted: []model.FieldChange{{Path: model.FieldPath{"spec", "template", "metadata", "labels", "acme"}, Writer: op}}},
		}}
	return s
}

func TestEveryRuleFindsItsProblem(t *testing.T) {
	r := Evaluate(troubled(), false)
	if len(r.Rules) != 9 {
		t.Fatalf("%d rules", len(r.Rules))
	}
	for _, res := range r.Rules {
		if res.Status != rules.Problems || len(res.Findings) != 1 {
			t.Errorf("rule %s: status %s, %d findings", res.ID, res.Status, len(res.Findings))
		}
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "dial") {
		t.Errorf("warnings: %v", r.Warnings)
	}
}

func TestMetricsAndSeverity(t *testing.T) {
	r := Evaluate(troubled(), false)
	got := map[string]float64{}
	for _, m := range r.Metrics {
		got[m.ID] = m.Value
	}
	if r.Schema != SchemaVersion || got["events"] != 900 || got["reconcile_time"] != 101 || got["reconciliations"] != 600 || got["reconcile_median"] != 100 || got["git_requests"] != 5 {
		t.Errorf("got %v", got)
	}
	if !r.Worst(rules.High) || !r.Worst(rules.Low) {
		t.Error("the high finding was missed")
	}
	empty := Evaluate(&model.Snapshot{}, false)
	if len(empty.Metrics) != 0 || empty.Worst(rules.Low) {
		t.Errorf("without data: %+v", empty)
	}
}

func TestAnonymizedReportHasNoNames(t *testing.T) {
	plain, hidden := Evaluate(troubled(), false), Evaluate(troubled(), true)
	data, err := json.Marshal(hidden)
	if err != nil {
		t.Fatal(err)
	}
	if i := bytes.Index(bytes.ToLower(data), []byte(secretWord)); i >= 0 {
		t.Errorf("a name leaked: ...%s...", data[max(0, i-80):min(len(data), i+80)])
	}
	for _, want := range []string{".metadata.annotations[", "program-001", "key-001"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("missing %s", want)
		}
	}
	if !hidden.Anonymized || !strings.Contains(string(data), "Widget") {
		t.Error("the resource type must stay readable")
	}
	// Placeholders must not change the diagnosis.
	for i, res := range plain.Rules {
		got := hidden.Rules[i]
		if got.Status != res.Status || len(got.Findings) != len(res.Findings) {
			t.Fatalf("rule %s changed: %+v", res.ID, got)
		}
		for j, f := range res.Findings {
			g := got.Findings[j]
			if g.Severity != f.Severity || len(g.Affected) != len(f.Affected) || len(g.Evidence) != len(f.Evidence) {
				t.Errorf("rule %s changed:\n%+v\n%+v", res.ID, f, g)
			}
		}
	}
}
