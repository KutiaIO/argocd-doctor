// Package report writes a scan report for people.
package report

import (
	"fmt"
	"io"
	"strings"

	"github.com/KutiaIO/argocd-doctor/internal/rules"
	"github.com/KutiaIO/argocd-doctor/internal/scan"
)

const maxAffectedInTerminal = 5

type style struct{ bold, dim, red, yellow, green, cyan, reset string }

var colors = style{"\x1b[1m", "\x1b[2m", "\x1b[31m", "\x1b[33m", "\x1b[32m", "\x1b[36m", "\x1b[0m"}

func (s style) severity(v rules.Severity) string {
	color := map[rules.Severity]string{rules.High: s.red, rules.Medium: s.yellow, rules.Low: s.dim}[v]
	return color + strings.ToUpper(string(v)) + s.reset
}

func summary(r *scan.Report) string {
	version := r.ArgoVersion
	if version == "" {
		version = "unknown version"
	}
	return fmt.Sprintf("Argo CD %s, %d Applications, %d controller pods", version, r.Applications, r.Controllers)
}

func statusText(res rules.Result) string {
	switch res.Status {
	case rules.Skipped:
		return "SKIPPED"
	case rules.Problems:
		return countFindings(len(res.Findings))
	}
	return "no problem found"
}

func countFindings(n int) string {
	if n == 1 {
		return "1 finding"
	}
	return fmt.Sprintf("%d findings", n)
}

// clean removes control characters. Names and errors come from the cluster, and
// must not be able to send escape sequences to a terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\n') || (r >= 0x7f && r < 0xa0) {
			return -1
		}
		return r
	}, s)
}

// Text writes the terminal report.
func Text(w io.Writer, r *scan.Report, color bool) error {
	st := style{}
	if color {
		st = colors
	}
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	p("%sargocd-doctor%s  %s", st.bold, st.reset, clean(summary(r)))
	p("Context %s, namespace %s", clean(r.Context), clean(r.Namespace))
	if r.EventWindow != "" {
		p("Event window: %s", r.EventWindow)
	}
	if r.LogWindow != "" {
		p("Log window: %s", r.LogWindow)
	}
	if r.Inspected != "" {
		p("Problem resources watched for %s", r.Inspected)
	}
	for _, warning := range r.Warnings {
		p("%sWarning:%s %s", st.yellow, st.reset, clean(warning))
	}
	for _, res := range r.Rules {
		mark := map[rules.Status]string{rules.OK: st.green, rules.Skipped: st.yellow, rules.Problems: st.red}[res.Status]
		p("\n%sRule %s: %s%s  %s%s%s", st.bold, res.ID, res.Name, st.reset, mark, statusText(res), st.reset)
		if res.Reason != "" {
			p("  %s", clean(res.Reason))
		}
		for _, n := range res.Notes {
			p("  Note: %s", clean(n))
		}
		for _, f := range res.Findings {
			p("\n  [%s] %s%s%s", st.severity(f.Severity), st.bold, clean(f.Title), st.reset)
			p("    Evidence:")
			for _, e := range f.Evidence {
				p("      - %s", clean(e))
			}
			p("    Impact: %s", clean(f.Impact))
			p("    Fix: %s", clean(f.Fix))
			if f.YAML != "" {
				p("    Suggested YAML:")
				p("%s", st.yamlBlock(f.YAML))
			}
			p("    Risk: %s", clean(f.Risk))
			if len(f.Affected) > 1 {
				p("    Affected:")
				for i, a := range f.Affected {
					if i == maxAffectedInTerminal {
						p("      and %d more, listed in the Markdown report", len(f.Affected)-i)
						break
					}
					p("      - %s", clean(a))
				}
			}
		}
	}
	p("\n%s. Nothing was changed: argocd-doctor only reads.", countFindings(r.Findings()))
	_, err := io.WriteString(w, b.String())
	return err
}

// Markdown writes the full report.
func Markdown(w io.Writer, r *scan.Report) error {
	_, err := io.WriteString(w, "# Argo CD Doctor report\n\n"+markdownBody(r, escape, 0))
	return err
}

// markdownBody writes everything below the title. The names go through escape,
// and at most maxAffected objects are listed for each finding, or all when 0.
func markdownBody(r *scan.Report, escape func(string) string, maxAffected int) string {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	p("- **Installation:** %s", escape(summary(r)))
	p("- **Context:** %s, namespace %s", escape(r.Context), escape(r.Namespace))
	p("- **Generated:** %s", r.GeneratedAt.Format("2006-01-02 15:04 MST"))
	if r.EventWindow != "" {
		p("- **Event window:** %s", r.EventWindow)
	}
	if r.LogWindow != "" {
		p("- **Log window:** %s", r.LogWindow)
	}
	if r.Inspected != "" {
		p("- **Problem resources watched for:** %s", r.Inspected)
	}
	if len(r.Warnings) > 0 {
		p("\n## Warnings\n")
		for _, warning := range r.Warnings {
			p("- %s", escape(warning))
		}
	}
	p("\n## Summary\n\n| Rule | Result |\n|---|---|")
	for _, res := range r.Rules {
		p("| %s. %s | %s |", res.ID, res.Name, statusText(res))
	}
	for _, res := range r.Rules {
		p("\n## Rule %s: %s\n", res.ID, res.Name)
		if res.Status == rules.OK {
			p("No problem found.")
		}
		if res.Reason != "" {
			p("**Skipped.** %s", escape(res.Reason))
		}
		for _, n := range res.Notes {
			p("\n> %s", escape(n))
		}
		for _, f := range res.Findings {
			p("\n### %s\n", escape(f.Title))
			p("**Severity:** %s\n\n**Evidence**\n", f.Severity)
			for _, e := range f.Evidence {
				p("- %s", escape(e))
			}
			p("\n**Estimated impact:** %s\n\n**Fix:** %s", escape(f.Impact), escape(f.Fix))
			if f.YAML != "" {
				p("\n```yaml\n%s\n```", yamlText(f.YAML))
			}
			p("\n**Risk of the fix:** %s", escape(f.Risk))
			if len(f.Affected) > 1 {
				p("\n**Affected (%d)**\n", len(f.Affected))
				for i, a := range f.Affected {
					if maxAffected > 0 && i == maxAffected {
						p("- and %d more. The file written with --markdown lists them all.", len(f.Affected)-i)
						break
					}
					p("- %s", escape(a))
				}
			}
		}
	}
	return b.String()
}

var markdownEscaper = strings.NewReplacer(
	`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`, "<", "&lt;", ">", "&gt;", "|", `\|`, "\n", " ")

func escape(s string) string { return markdownEscaper.Replace(clean(s)) }
