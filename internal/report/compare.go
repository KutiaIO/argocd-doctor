package report

import (
	"fmt"
	"io"
	"strings"

	"github.com/hmizael/argocd-doctor/internal/compare"
	"github.com/hmizael/argocd-doctor/internal/rules"
)

const timeFormat = "2006-01-02 15:04 MST"

var states = []struct {
	state compare.State
	title string
}{
	{compare.New, "New"},
	{compare.Remaining, "Still there"},
	{compare.Resolved, "Resolved"},
	{compare.Unchecked, "Not checked in both scans"},
}

func metricValue(v *float64) string {
	if v == nil {
		return "unknown"
	}
	return rules.Number(*v)
}

func change(m compare.MetricChange) string {
	if m.Before == nil || m.After == nil {
		return "unknown"
	}
	if *m.Before == 0 {
		return string(m.Trend)
	}
	return fmt.Sprintf("%+.0f%%, %s", (*m.After / *m.Before - 1)*100, m.Trend)
}

func findingText(f compare.FindingChange) string {
	side := f.After
	if side == nil {
		side = f.Before
	}
	text := fmt.Sprintf("Rule %s: %s", f.Rule, side.Title)
	if f.State != compare.Remaining {
		return text
	}
	text = fmt.Sprintf("Rule %s: %s", f.Rule, f.Subject)
	b, a := f.Before.Measure, f.After.Measure
	switch {
	case b != nil && a != nil && b.Unit == a.Unit:
		text += fmt.Sprintf(", from %s to %s (%s)", rules.Number(b.Value), a, f.Trend)
	case b != nil && a != nil:
		text += fmt.Sprintf(", from %s to %s", b, a)
	}
	if f.Before.Severity != f.After.Severity {
		text += fmt.Sprintf(", severity from %s to %s", f.Before.Severity, f.After.Severity)
	}
	return text
}

// CompareText writes a comparison for the terminal.
func CompareText(w io.Writer, c *compare.Comparison, color bool) error {
	st := style{}
	if color {
		st = colors
	}
	trend := func(t compare.Trend) string {
		return map[compare.Trend]string{compare.Better: st.green, compare.Worse: st.red}[t]
	}
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	p("%sargocd-doctor%s  %s", st.bold, st.reset, clean(c.Context))
	p("Before: %s. After: %s.", c.Before.Format(timeFormat), c.After.Format(timeFormat))
	for _, n := range c.Notes {
		p("%sNote:%s %s", st.yellow, st.reset, clean(n))
	}
	if len(c.Metrics) > 0 {
		p("\n%sLoad%s", st.bold, st.reset)
		for _, m := range c.Metrics {
			p("  %-33s %10s  %10s  %-13s %s%s%s", clean(m.Name), metricValue(m.Before), metricValue(m.After), clean(m.Unit), trend(m.Trend), change(m), st.reset)
		}
	}
	for _, s := range states {
		if c.Count(s.state) == 0 {
			continue
		}
		p("\n%s%s (%d)%s", st.bold, s.title, c.Count(s.state), st.reset)
		for _, f := range c.Findings {
			if f.State == s.state {
				p("  - %s%s%s", trend(f.Trend), clean(findingText(f)), st.reset)
			}
		}
	}
	p("\n%s", compareSummary(c))
	_, err := io.WriteString(w, b.String())
	return err
}

// CompareMarkdown writes a comparison to share.
func CompareMarkdown(w io.Writer, c *compare.Comparison) error {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	p("# Argo CD Doctor comparison\n")
	p("- **Context:** %s\n- **Before:** %s\n- **After:** %s\n- **Findings:** %s", escape(c.Context), c.Before.Format(timeFormat), c.After.Format(timeFormat), compareSummary(c))
	for _, n := range c.Notes {
		p("\n> %s", escape(n))
	}
	if len(c.Metrics) > 0 {
		p("\n## Load\n\n| Metric | Before | After | Change |\n|---|---|---|---|")
		for _, m := range c.Metrics {
			p("| %s (%s) | %s | %s | %s |", escape(m.Name), escape(m.Unit), metricValue(m.Before), metricValue(m.After), change(m))
		}
	}
	for _, s := range states {
		if c.Count(s.state) == 0 {
			continue
		}
		p("\n## %s (%d)\n", s.title, c.Count(s.state))
		for _, f := range c.Findings {
			if f.State == s.state {
				p("- %s", escape(findingText(f)))
			}
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func compareSummary(c *compare.Comparison) string {
	text := fmt.Sprintf("%d resolved, %d still there, %d new", c.Count(compare.Resolved), c.Count(compare.Remaining), c.Count(compare.New))
	if n := c.Count(compare.Unchecked); n > 0 {
		text += fmt.Sprintf(", %d not checked in both scans", n)
	}
	return text + "."
}
