// Package compare finds what changed between two scans of one installation.
package compare

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/hmizael/argocd-doctor/internal/rules"
	"github.com/hmizael/argocd-doctor/internal/scan"
)

// noise is the relative change that two scans of an idle installation can have.
const noise = 0.10

// Trend tells how a number changed. Every number is better when lower.
type Trend string

const (
	Better  Trend = "better"
	Worse   Trend = "worse"
	Same    Trend = "same" // less than 10% of change
	Unknown Trend = "unknown"
)

// State tells what happened to a finding.
type State string

const (
	Resolved  State = "resolved"
	New       State = "new"
	Remaining State = "remaining"
	Unchecked State = "unchecked" // the rule did not run in one of the scans
)

// Comparison is the difference between two reports.
type Comparison struct {
	Context  string          `json:"context"`
	Before   time.Time       `json:"before"`
	After    time.Time       `json:"after"`
	Notes    []string        `json:"notes,omitempty"`
	Metrics  []MetricChange  `json:"metrics"`
	Findings []FindingChange `json:"findings"`
}

// MetricChange compares one number of the installation.
type MetricChange struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Unit   string   `json:"unit"`
	Before *float64 `json:"before,omitempty"`
	After  *float64 `json:"after,omitempty"`
	Trend  Trend    `json:"trend"`
}

// Side is a finding as one scan reported it.
type Side struct {
	Severity rules.Severity `json:"severity"`
	Title    string         `json:"title"`
	Measure  *rules.Measure `json:"measure,omitempty"`
}

// FindingChange compares one finding.
type FindingChange struct {
	Rule    string `json:"rule"`
	Subject string `json:"subject"`
	State   State  `json:"state"`
	Trend   Trend  `json:"trend"`
	Before  *Side  `json:"before,omitempty"`
	After   *Side  `json:"after,omitempty"`
}

// Count returns how many findings are in a state.
func (c *Comparison) Count(s State) int {
	n := 0
	for _, f := range c.Findings {
		if f.State == s {
			n++
		}
	}
	return n
}

// Read reads a report written by "scan --output json".
func Read(r io.Reader) (*scan.Report, error) {
	var out scan.Report
	if err := json.NewDecoder(r).Decode(&out); err != nil {
		return nil, fmt.Errorf("not a JSON report of argocd-doctor: %w", err)
	}
	switch {
	case out.Schema == 0:
		return nil, errors.New("not a JSON report of argocd-doctor: it has no schemaVersion")
	case out.Schema != scan.SchemaVersion:
		return nil, fmt.Errorf("the report has schema version %d and this program reads version %d", out.Schema, scan.SchemaVersion)
	}
	return &out, nil
}

// Reports compares two scans.
func Reports(before, after *scan.Report) (*Comparison, error) {
	if before.Anonymized || after.Anonymized {
		return nil, errors.New("anonymized reports cannot be compared, because the same placeholder can mean another name in each scan")
	}
	c := &Comparison{Context: after.Context, Before: before.GeneratedAt, After: after.GeneratedAt, Metrics: []MetricChange{}, Findings: []FindingChange{}}
	note := func(format string, args ...any) { c.Notes = append(c.Notes, fmt.Sprintf(format, args...)) }
	if before.GeneratedAt.After(after.GeneratedAt) {
		note("The first report is newer than the second. Are they in the wrong order?")
	}
	if before.Context != after.Context || before.Namespace != after.Namespace {
		note("The reports may be from different installations: %s, namespace %s, and %s, namespace %s.", before.Context, before.Namespace, after.Context, after.Namespace)
	}
	if before.ArgoVersion != after.ArgoVersion {
		note("The Argo CD version changed from %s to %s.", orUnknown(before.ArgoVersion), orUnknown(after.ArgoVersion))
	}
	if before.Applications != after.Applications {
		note("The number of Applications changed from %d to %d, which also changes the load.", before.Applications, after.Applications)
	}
	if before.EventWindow != after.EventWindow || !similar(before.LogWindow, after.LogWindow) {
		note("The scans cover different periods, so small differences may not be real. Events: %s and %s. Logs: %s and %s.",
			orUnknown(before.EventWindow), orUnknown(after.EventWindow), orUnknown(before.LogWindow), orUnknown(after.LogWindow))
	}
	if d, err := time.ParseDuration(after.LogWindow); err == nil && after.GeneratedAt.After(before.GeneratedAt) && after.GeneratedAt.Add(-d).Before(before.GeneratedAt) {
		note("The logs of the second scan start before the first scan, so its log numbers also include the time before the change. Wait longer, or use a shorter --since.")
	}

	c.metrics(before, after)
	c.findings(before, after)
	return c, nil
}

func (c *Comparison) metrics(before, after *scan.Report) {
	index := map[string]int{}
	for _, m := range before.Metrics {
		index[m.ID] = len(c.Metrics)
		c.Metrics = append(c.Metrics, MetricChange{ID: m.ID, Name: m.Name, Unit: m.Unit, Before: &m.Value, Trend: Unknown})
	}
	for _, m := range after.Metrics {
		i, ok := index[m.ID]
		if !ok {
			c.Metrics = append(c.Metrics, MetricChange{ID: m.ID, Name: m.Name, Unit: m.Unit, After: &m.Value, Trend: Unknown})
			continue
		}
		c.Metrics[i].After = &m.Value
		c.Metrics[i].Trend = trend(*c.Metrics[i].Before, m.Value)
	}
}

func (c *Comparison) findings(before, after *scan.Report) {
	type key struct{ rule, subject string }
	ran := func(r *scan.Report) map[string]bool {
		out := map[string]bool{}
		for _, res := range r.Rules {
			out[res.ID] = res.Status != rules.Skipped
		}
		return out
	}
	unchecked := func(r *scan.Report) map[key]bool {
		out := map[key]bool{}
		for _, res := range r.Rules {
			for _, subject := range res.Unchecked {
				out[key{res.ID, subject}] = true
			}
		}
		return out
	}
	ranBefore, ranAfter := ran(before), ran(after)
	missedBefore, missedAfter := unchecked(before), unchecked(after)
	index := map[key]int{}
	for _, res := range before.Rules {
		for _, f := range res.Findings {
			state, t := Resolved, Better
			if !ranAfter[res.ID] || missedAfter[key{res.ID, f.Subject}] {
				state, t = Unchecked, Unknown
			}
			index[key{res.ID, f.Subject}] = len(c.Findings)
			c.Findings = append(c.Findings, FindingChange{Rule: res.ID, Subject: f.Subject, State: state, Trend: t, Before: side(f)})
		}
	}
	for _, res := range after.Rules {
		for _, f := range res.Findings {
			i, ok := index[key{res.ID, f.Subject}]
			if !ok {
				state, t := New, Worse
				if !ranBefore[res.ID] || missedBefore[key{res.ID, f.Subject}] {
					state, t = Unchecked, Unknown
				}
				c.Findings = append(c.Findings, FindingChange{Rule: res.ID, Subject: f.Subject, State: state, Trend: t, After: side(f)})
				continue
			}
			ch := &c.Findings[i]
			ch.State, ch.After, ch.Trend = Remaining, side(f), Unknown
			if b, a := ch.Before.Measure, f.Measure; b != nil && a != nil && b.Unit == a.Unit {
				ch.Trend = trend(b.Value, a.Value)
			}
		}
	}
}

func side(f rules.Finding) *Side {
	return &Side{Severity: f.Severity, Title: f.Title, Measure: f.Measure}
}

func trend(before, after float64) Trend {
	switch limit := noise * math.Max(math.Abs(before), math.Abs(after)); {
	case math.Abs(after-before) <= limit:
		return Same
	case after < before:
		return Better
	}
	return Worse
}

// similar accepts periods that differ by up to a fifth. Log periods are never
// exactly the same.
func similar(a, b string) bool {
	x, errX := time.ParseDuration(a)
	y, errY := time.ParseDuration(b)
	if errX != nil || errY != nil {
		return a == b
	}
	return (x - y).Abs() <= max(x, y)/5
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
