package compare

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hmizael/argocd-doctor/internal/rules"
	"github.com/hmizael/argocd-doctor/internal/scan"
)

func finding(subject string, value float64, unit string) rules.Finding {
	return rules.Finding{Subject: subject, Title: subject + " is a problem", Severity: rules.Medium, Measure: &rules.Measure{Value: value, Unit: unit}}
}

func result(id string, findings ...rules.Finding) rules.Result {
	r := rules.Result{ID: id, Status: rules.OK, Findings: findings}
	if len(findings) > 0 {
		r.Status = rules.Problems
	}
	return r
}

func reportAt(hour int, events float64, results ...rules.Result) *scan.Report {
	return &scan.Report{
		Schema: scan.SchemaVersion, GeneratedAt: time.Date(2026, 1, 1, hour, 0, 0, 0, time.UTC), Context: "prod", Namespace: "argocd",
		ArgoVersion: "v3.6.7", Applications: 10, EventWindow: "1m0s (controller endpoints)", LogWindow: "1h0m0s",
		Metrics: []scan.Metric{{ID: "events", Name: "Resource events", Value: events, Unit: "per minute"}}, Rules: results,
	}
}

func compareReports(t *testing.T, before, after *scan.Report) *Comparison {
	t.Helper()
	c, err := Reports(before, after)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func find(t *testing.T, c *Comparison, rule, subject string) FindingChange {
	t.Helper()
	for _, f := range c.Findings {
		if f.Rule == rule && f.Subject == subject {
			return f
		}
	}
	t.Fatalf("no finding for rule %s and %s in %+v", rule, subject, c.Findings)
	return FindingChange{}
}

func TestNothingChanged(t *testing.T) {
	before := reportAt(1, 100, result("1", finding("Widget", 100, "events/min")), result("2"))
	after := reportAt(5, 105, result("1", finding("Widget", 95, "events/min")), result("2"))
	c := compareReports(t, before, after)
	if len(c.Notes) != 0 || c.Metrics[0].Trend != Same || len(c.Findings) != 1 || c.Findings[0].State != Remaining || c.Findings[0].Trend != Same {
		t.Errorf("got %+v", c)
	}
	if c := compareReports(t, reportAt(1, 0, result("1")), reportAt(5, 0, result("1"))); len(c.Findings) != 0 || c.Metrics[0].Trend != Same {
		t.Errorf("two healthy scans: %+v", c)
	}
}

func TestFindingsChange(t *testing.T) {
	before := reportAt(1, 1000,
		result("1", finding("Widget", 900, "events/min"), finding("Pod", 100, "events/min")),
		result("3", finding("a/slow", 9000, "ms per reconciliation")))
	after := reportAt(5, 300,
		result("1", finding("Pod", 200, "events/min"), finding("Job", 50, "events/min")),
		result("3", finding("a/slow", 90, "reconciliations/hour")))
	c := compareReports(t, before, after)
	for _, want := range []struct {
		rule, subject string
		state         State
		trend         Trend
	}{
		{"1", "Widget", Resolved, Better},
		{"1", "Pod", Remaining, Worse},
		{"1", "Job", New, Worse},
		{"3", "a/slow", Remaining, Unknown}, // different units cannot be compared
	} {
		if f := find(t, c, want.rule, want.subject); f.State != want.state || f.Trend != want.trend {
			t.Errorf("%s: %s, %s", want.subject, f.State, f.Trend)
		}
	}
	if c.Metrics[0].Trend != Better {
		t.Errorf("metrics: %+v", c.Metrics)
	}
}

func TestSkippedRuleIsNotResolved(t *testing.T) {
	skipped := rules.Result{ID: "1", Status: rules.Skipped}
	with := result("1", finding("Widget", 900, "events/min"))
	if f := find(t, compareReports(t, reportAt(1, 1, with), reportAt(5, 1, skipped)), "1", "Widget"); f.State != Unchecked {
		t.Errorf("skipped after: %s", f.State)
	}
	if f := find(t, compareReports(t, reportAt(1, 1, skipped), reportAt(5, 1, with)), "1", "Widget"); f.State != Unchecked {
		t.Errorf("skipped before: %s", f.State)
	}
	if f := find(t, compareReports(t, reportAt(1, 1, with), reportAt(5, 1)), "1", "Widget"); f.State != Unchecked {
		t.Errorf("rule missing: %s", f.State)
	}
}

func TestSubjectWithoutDataIsNotResolved(t *testing.T) {
	missed := result("7", finding("other", 9, "s per fetch"))
	missed.Unchecked = []string{"repo"}
	with := result("7", finding("repo", 9, "s per fetch"), finding("other", 9, "s per fetch"))
	if f := find(t, compareReports(t, reportAt(1, 1, with), reportAt(5, 1, missed)), "7", "repo"); f.State != Unchecked || f.Trend != Unknown {
		t.Errorf("after: %+v", f)
	}
	if f := find(t, compareReports(t, reportAt(1, 1, missed), reportAt(5, 1, with)), "7", "repo"); f.State != Unchecked {
		t.Errorf("before: %+v", f)
	}
}

func TestMissingMetric(t *testing.T) {
	before, after := reportAt(1, 5), reportAt(5, 5)
	after.Metrics = []scan.Metric{{ID: "git_requests", Value: 3}}
	c := compareReports(t, before, after)
	if len(c.Metrics) != 2 || c.Metrics[0].After != nil || c.Metrics[1].Before != nil || c.Metrics[0].Trend != Unknown {
		t.Errorf("got %+v", c.Metrics)
	}
}

func TestNotes(t *testing.T) {
	for name, c := range map[string]struct {
		change func(before, after *scan.Report)
		want   string
	}{
		"order":     {func(b, a *scan.Report) { b.GeneratedAt = a.GeneratedAt.Add(time.Hour) }, "wrong order"},
		"context":   {func(_, a *scan.Report) { a.Context = "dev" }, "different installations"},
		"version":   {func(_, a *scan.Report) { a.ArgoVersion = "" }, "from v3.6.7 to unknown"},
		"apps":      {func(_, a *scan.Report) { a.Applications = 20 }, "from 10 to 20"},
		"windows":   {func(_, a *scan.Report) { a.LogWindow = "5m0s" }, "different periods"},
		"same logs": {func(b, a *scan.Report) { b.GeneratedAt = a.GeneratedAt.Add(-10 * time.Minute) }, "also include the time before the change"},
	} {
		before, after := reportAt(1, 1), reportAt(5, 1)
		c.change(before, after)
		notes := compareReports(t, before, after).Notes
		if len(notes) != 1 || !strings.Contains(notes[0], c.want) {
			t.Errorf("%s: %q", name, notes)
		}
	}
}

func TestAnonymizedReportsAreRefused(t *testing.T) {
	after := reportAt(5, 1)
	after.Anonymized = true
	if _, err := Reports(reportAt(1, 1), after); err == nil {
		t.Error("compared placeholders")
	}
}

func TestRead(t *testing.T) {
	want := reportAt(1, 5, result("1", finding("Widget", 900, "events/min")))
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Read(bytes.NewReader(data))
	if err != nil || got.Rules[0].Findings[0].Measure.Value != 900 || !got.GeneratedAt.Equal(want.GeneratedAt) {
		t.Errorf("got %+v, %v", got, err)
	}
	for _, bad := range []string{"", "{}", "# Argo CD", `{"schemaVersion": 99}`} {
		if _, err := Read(strings.NewReader(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
