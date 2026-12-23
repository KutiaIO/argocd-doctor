// Package scan runs a diagnosis. The CLI and the MCP server both use it, so
// they always give the same findings.
package scan

import (
	"context"
	"fmt"
	"time"

	"github.com/hmizael/argocd-doctor/internal/anonymize"
	"github.com/hmizael/argocd-doctor/internal/collect"
	"github.com/hmizael/argocd-doctor/internal/model"
	"github.com/hmizael/argocd-doctor/internal/rules"
)

// Report is the result of a scan.
type Report struct {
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
	Rules        []rules.Result `json:"rules"`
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
