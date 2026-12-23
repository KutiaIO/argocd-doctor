// Package scan runs a diagnosis. The CLI and the MCP server both use it, so
// they always give the same findings.
package scan

import (
	"context"
	"fmt"
	"time"

	"github.com/KutiaIO/argocd-doctor/internal/anonymize"
	"github.com/KutiaIO/argocd-doctor/internal/collect"
	"github.com/KutiaIO/argocd-doctor/internal/model"
	"github.com/KutiaIO/argocd-doctor/internal/rules"
)

// Report is the result of a scan.
type Report struct {
	Schema       int            `json:"schemaVersion"`
	GeneratedAt  time.Time      `json:"generatedAt"`
	Context      string         `json:"context" jsonschema:"kubeconfig context that was scanned"`
	Namespace    string         `json:"namespace"`
	ArgoVersion  string         `json:"argoCDVersion,omitempty"`
	Applications int            `json:"applications"`
	Controllers  int            `json:"controllerShards"`
	EventWindow  string         `json:"eventWindow,omitempty" jsonschema:"period of the event rates"`
	LogWindow    string         `json:"logWindow,omitempty" jsonschema:"period the controller logs really cover"`
	Inspected    string         `json:"inspected,omitempty" jsonschema:"how long the problem resources were watched"`
	Anonymized   bool           `json:"anonymized"`
	Warnings     []string       `json:"warnings,omitempty" jsonschema:"data that could not be collected"`
	Metrics      []Metric       `json:"metrics,omitempty" jsonschema:"load of the installation, where lower is better; a missing metric was not available"`
	Rules        []rules.Result `json:"rules"`
}

// SchemaVersion changes when a field of Report is renamed, removed or gets
// another meaning.
const SchemaVersion = 1

// Metric is one number about the whole installation.
type Metric struct {
	ID    string  `json:"id"`
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
}

// Worst tells whether any finding is as severe as level, or more.
func (r *Report) Worst(level rules.Severity) bool {
	for _, res := range r.Rules {
		for _, f := range res.Findings {
			if f.Severity.AtLeast(level) {
				return true
			}
		}
	}
	return false
}

func metrics(s *model.Snapshot) []Metric {
	var out []Metric
	add := func(id, name string, value float64, unit string) { out = append(out, Metric{id, name, value, unit}) }
	if s.Events.Available {
		total := 0.0
		for _, e := range s.Events.Rates {
			total += e.PerMinute
		}
		add("events", "Resource events", total, "per minute")
	}
	if len(s.Shards) > 0 {
		total := 0.0
		for _, sh := range s.Shards {
			total += sh.ReconcileSeconds
		}
		add("reconcile_time", "Reconciliation time, all shards", total, "s per minute")
	}
	if len(s.Capacity.Controllers) > 0 {
		wait, items := 0.0, 0.0
		for _, c := range s.Capacity.Controllers {
			wait += c.Reconcile.Wait * c.Reconcile.PerMinute
			items += c.Reconcile.PerMinute
		}
		if items > 0 {
			add("reconcile_wait", "Wait for a reconciliation", wait/items, "s")
		}
	}
	if s.Logs.Available {
		total := 0.0
		var durations, manifests []float64
		for _, a := range s.Logs.Apps {
			total += a.PerHour
			for _, ms := range a.ByLevel {
				durations = append(durations, ms...)
			}
			manifests = append(manifests, a.ManifestMs...)
		}
		if len(durations) > 0 {
			add("reconciliations", "Reconciliations", total, "per hour")
			add("reconcile_median", "Median reconciliation", rules.Median(durations), "ms")
		}
		if len(manifests) > 0 {
			add("manifest_median", "Median manifest step", rules.Median(manifests), "ms")
		}
	}
	if len(s.GitRequests) > 0 {
		total := 0.0
		for _, g := range s.GitRequests {
			total += g.PerHour
		}
		add("git_requests", "Git requests", total, "per hour")
	}
	return out
}

// Findings counts the findings of all rules.
func (r *Report) Findings() int {
	n := 0
	for _, res := range r.Rules {
		n += len(res.Findings)
	}
	return n
}

// Run collects a snapshot and evaluates every rule.
func Run(ctx context.Context, opts collect.Options, anonymized bool) (*Report, error) {
	snap, err := collect.Collect(ctx, opts, rules.InspectPlan)
	if err != nil {
		return nil, err
	}
	return Evaluate(snap, anonymized), nil
}

// Evaluate builds the report of a snapshot. It changes snap when anonymized.
func Evaluate(snap *model.Snapshot, anonymized bool) *Report {
	if anonymized {
		anonymize.Snapshot(snap)
	}
	r := &Report{
		Schema: SchemaVersion, Metrics: metrics(snap),
		GeneratedAt: time.Now().UTC().Truncate(time.Second), Context: snap.Context, Namespace: snap.Namespace,
		ArgoVersion: snap.ArgoVersion, Applications: len(snap.Apps), Controllers: snap.Controllers,
		Anonymized: anonymized, Rules: rules.Run(snap, rules.All()),
	}
	if snap.Events.Available {
		r.EventWindow = fmt.Sprintf("%s (%s)", snap.Events.Window, snap.Events.Source)
	}
	if snap.Logs.Available {
		r.LogWindow = snap.Logs.Span.Round(time.Second).String()
	}
	if snap.Inspection.Requested {
		r.Inspected = snap.Inspection.Duration.String()
	}
	for _, w := range snap.Warnings {
		text := w.Message
		if w.Detail != "" {
			text += " (" + w.Detail + ")"
		}
		r.Warnings = append(r.Warnings, text)
	}
	return r
}
