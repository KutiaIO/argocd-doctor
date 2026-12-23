package report

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/KutiaIO/argocd-doctor/internal/compare"
	"github.com/KutiaIO/argocd-doctor/internal/rules"
)

func comparison() *compare.Comparison {
	before, after := 200.0, 50.0
	side := func(v float64, s rules.Severity) *compare.Side {
		return &compare.Side{Severity: s, Title: "<b>Pod</b> \x1b[31mis noisy", Measure: &rules.Measure{Value: v, Unit: "events/min"}}
	}
	return &compare.Comparison{
		Context: "prod", Notes: []string{"careful"},
		Metrics: []compare.MetricChange{
			{Name: "Resource events", Unit: "per minute", Before: &before, After: &after, Trend: compare.Better},
			{Name: "Git requests", Unit: "per hour", Before: &before, Trend: compare.Unknown},
		},
		Findings: []compare.FindingChange{
			{Rule: "1", Subject: "Pod", State: compare.Remaining, Trend: compare.Better, Before: side(200, rules.High), After: side(50, rules.Low)},
			{Rule: "2", Subject: "x", State: compare.Resolved, Trend: compare.Better, Before: side(1, rules.Low)},
		},
	}
}

func TestCompareReports(t *testing.T) {
	var text, markdown strings.Builder
	if err := CompareText(&text, comparison(), false); err != nil {
		t.Fatal(err)
	}
	if err := CompareMarkdown(&markdown, comparison()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"careful", "-75%, better", "unknown", "Still there (1)", "Resolved (1)", "from 200 to 50 events/min (better), severity from high to low", "1 resolved, 1 still there, 0 new."} {
		if !strings.Contains(text.String(), want) || !strings.Contains(markdown.String(), want) {
			t.Errorf("missing %q in:\n%s\n%s", want, text.String(), markdown.String())
		}
	}
	if strings.Contains(text.String()+markdown.String(), "\x1b") || strings.Contains(markdown.String(), "<b>") {
		t.Error("names are not escaped")
	}
}

func TestJSON(t *testing.T) {
	var b strings.Builder
	if err := JSON(&b, sample()); err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(b.String()), &out); err != nil || out["schemaVersion"] == nil || !strings.Contains(b.String(), "<b>big</b>") {
		t.Errorf("%v in:\n%s", err, b.String())
	}
}
