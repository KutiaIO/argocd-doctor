// Package rules holds the diagnostic rules. To add one, implement Rule in a new
// file and add it to All.
package rules

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

// Severity orders findings by how much they are likely to matter.
type Severity string

const (
	High   Severity = "high"
	Medium Severity = "medium"
	Low    Severity = "low"
)

// AtLeast tells whether s is as severe as other, or more.
func (s Severity) AtLeast(other Severity) bool { return s.rank() <= other.rank() }

func (s Severity) rank() int { return map[Severity]int{High: 0, Medium: 1, Low: 2}[s] }

// Measure is the main number of a finding. Lower is better.
type Measure struct {
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
}

func (m Measure) String() string { return Number(m.Value) + " " + m.Unit }

// Finding is one diagnosed problem.
type Finding struct {
	Subject  string   `json:"subject" jsonschema:"what the problem is about; the same problem has the same rule and subject in every scan"`
	Measure  *Measure `json:"measure,omitempty" jsonschema:"main number of the finding, where lower is better"`
	Rule     string   `json:"rule" jsonschema:"ID of the rule that produced this finding"`
	Severity Severity `json:"severity" jsonschema:"high, medium or low"`
	Title    string   `json:"title"`
	Evidence []string `json:"evidence" jsonschema:"measured facts that support the finding"`
	Impact   string   `json:"impact" jsonschema:"estimated impact"`
	Fix      string   `json:"fix" jsonschema:"what to change and why"`
	YAML     string   `json:"yaml,omitempty" jsonschema:"suggested configuration; empty when no single setting fixes the problem"`
	Risk     string   `json:"risk" jsonschema:"risk of applying the fix"`
	Affected []string `json:"affected,omitempty" jsonschema:"affected objects"`
}

// Status says how a rule ended. A rule without the data it needs is skipped,
// which is not the same as finding no problem.
type Status string

const (
	OK       Status = "ok"
	Problems Status = "problems"
	Skipped  Status = "skipped"
)

// Result is the outcome of one rule.
type Result struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Status   Status    `json:"status" jsonschema:"ok, problems, or skipped when data was missing"`
	Reason   string    `json:"reason,omitempty" jsonschema:"why the rule was skipped"`
	Notes    []string  `json:"notes,omitempty" jsonschema:"limits of this result"`
	Findings []Finding `json:"findings,omitempty"`

	Unchecked []string `json:"unchecked,omitempty" jsonschema:"subjects without enough data to tell whether they have the problem"`
}

func skipped(reason string) Result { return Result{Status: Skipped, Reason: reason} }

// Rule evaluates a snapshot. It must not have side effects.
type Rule interface {
	ID() string
	Name() string
	Description() string
	Evaluate(*model.Snapshot) Result
}

// All returns every rule, in the order they are reported.
func All() []Rule {
	return []Rule{NoisyResource{}, Monorepo{}, Outlier{}, SelfHealConflict{}, ShardImbalance{}, CapacityLimit{}, SlowGit{}, RefreshInterval{}, OversizedApp{}}
}

// Run evaluates the rules and sorts the findings of each by severity.
func Run(snap *model.Snapshot, rules []Rule) []Result {
	out := make([]Result, 0, len(rules))
	for _, r := range rules {
		res := r.Evaluate(snap)
		res.ID, res.Name = r.ID(), r.Name()
		for i := range res.Findings {
			res.Findings[i].Rule = r.ID()
		}
		sort.SliceStable(res.Findings, func(i, j int) bool {
			return res.Findings[i].Severity.rank() < res.Findings[j].Severity.rank()
		})
		if res.Status == "" {
			res.Status = OK
			if len(res.Findings) > 0 {
				res.Status = Problems
			}
		}
		out = append(out, res)
	}
	return out
}

// Median returns the middle value, or 0 without values.
func Median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	s := append([]float64(nil), values...)
	sort.Float64s(s)
	if n := len(s); n%2 == 0 {
		return (s[n/2-1] + s[n/2]) / 2
	}
	return s[len(s)/2]
}

// Number formats a value with the precision that makes sense for its size.
func Number(v float64) string {
	switch a := math.Abs(v); {
	case a == math.Trunc(a), a >= 100:
		return fmt.Sprintf("%.0f", v)
	case a >= 1:
		return fmt.Sprintf("%.1f", v)
	default:
		return fmt.Sprintf("%.2f", v)
	}
}

func millis(ms float64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%.1f s", ms/1000)
	}
	return fmt.Sprintf("%.0f ms", ms)
}

func duration(d time.Duration) string {
	if d >= time.Minute {
		s := d.Round(time.Minute).String()
		return strings.TrimSuffix(strings.TrimSuffix(s, "0s"), "h0m") + map[bool]string{true: "h"}[strings.HasSuffix(s, "h0m0s")]
	}
	return d.Round(time.Second).String()
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func clusterName(s *model.Snapshot, server string) string {
	if n := s.ClusterNames[server]; n != "" && n != server {
		return fmt.Sprintf("%s (%s)", n, server)
	}
	return server
}

// customizationName is how a type is written in resource.customizations.* keys.
func customizationName(gk model.GroupKind) string {
	if gk.Group == "" {
		return gk.Kind
	}
	return gk.Group + "_" + gk.Kind
}

// ignoreUpdatesYAML ignores the fields, or has a placeholder when none is known.
func ignoreUpdatesYAML(gk model.GroupKind, fields []model.FieldPath) string {
	comment := "# argocd-cm"
	if len(fields) == 0 {
		comment = "# argocd-cm. Replace the path with the field that keeps changing."
	}
	return fmt.Sprintf(`%s
data:
  resource.customizations.ignoreResourceUpdates.%s: |
%s`, comment, customizationName(gk), indent(4, ignoredFields(fields)))
}

// ignoredFields writes fields the way Argo CD expects them, in both
// ignoreResourceUpdates and ignoreDifferences.
func ignoredFields(fields []model.FieldPath) string {
	var out struct {
		JSONPointers []string `json:"jsonPointers,omitempty"`
		JQ           []string `json:"jqPathExpressions,omitempty"`
	}
	for _, f := range fields {
		if pointer, ok := f.Pointer(); ok {
			out.JSONPointers = append(out.JSONPointers, pointer)
		} else {
			out.JQ = append(out.JQ, f.String())
		}
	}
	if len(fields) == 0 {
		out.JSONPointers = []string{"/REPLACE/WITH/FIELD"}
	}
	data, err := yaml.Marshal(out)
	if err != nil {
		panic(err) // strings always marshal
	}
	return string(data)
}

func indent(n int, text string) string {
	prefix := strings.Repeat(" ", n)
	return prefix + strings.ReplaceAll(strings.TrimRight(text, "\n"), "\n", "\n"+prefix) + "\n"
}
