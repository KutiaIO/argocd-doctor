package report

import (
	"fmt"
	"strings"
	"testing"

	"github.com/KutiaIO/argocd-doctor/internal/rules"
	"github.com/KutiaIO/argocd-doctor/internal/scan"
)

func sample() *scan.Report {
	var affected []string
	for i := range 8 {
		affected = append(affected, fmt.Sprintf("argocd/app_%d", i))
	}
	return &scan.Report{
		Context: "prod", Namespace: "argocd", ArgoVersion: "v3.6.7", Applications: 8, Controllers: 2, LogWindow: "1h0m0s",
		Warnings: []string{"evil \x1b[31mred\x1b[0m"},
		Rules: []rules.Result{
			{ID: "1", Name: "First", Status: rules.OK},
			{ID: "2", Name: "Second", Status: rules.Skipped, Reason: "no logs"},
			{ID: "3", Name: "Third", Status: rules.Problems, Findings: []rules.Finding{{
				Severity: rules.High, Title: "<b>big</b> problem", Evidence: []string{"42 | events"}, Impact: "large", Fix: "change it",
				YAML: "data:\n  key: \"1\"\n", Risk: "small", Affected: affected,
			}}},
		},
	}
}

func TestText(t *testing.T) {
	var b strings.Builder
	if err := Text(&b, sample(), false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Rule 1: First  no problem found", "Rule 2: Second  SKIPPED", "no logs", "[HIGH]", "42 | events", "Impact: large",
		"Fix: change it", "\n```yaml\ndata:\n  key: \"1\"\n```\n", "Risk: small", "and 3 more", "Log window: 1h0m0s"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in:\n%s", want, b.String())
		}
	}
	if strings.Contains(b.String(), "\x1b") {
		t.Error("escape sequences reached the terminal")
	}
}

func TestTextCountsFindings(t *testing.T) {
	for n, want := range []string{"\n0 findings. ", "\n1 finding. ", "\n2 findings. "} {
		r := &scan.Report{Rules: []rules.Result{{ID: "1", Status: rules.Problems, Findings: make([]rules.Finding, n)}}}
		var b strings.Builder
		if err := Text(&b, r, false); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in:\n%s", want, b.String())
		}
	}
}

func TestMarkdown(t *testing.T) {
	var b strings.Builder
	if err := Markdown(&b, sample()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| 2. Second | SKIPPED |", "**Severity:** high", "&lt;b&gt;big", `42 \| events`, "```yaml\ndata:\n  key: \"1\"\n```",
		"**Affected (8)**", `argocd/app\_7`, "**Risk of the fix:** small"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in:\n%s", want, b.String())
		}
	}
}
