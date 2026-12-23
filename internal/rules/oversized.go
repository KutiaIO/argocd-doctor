package rules

import (
	"fmt"
	"sort"
	"strings"

	"github.com/hmizael/argocd-doctor/internal/model"
)

// Thresholds of rule 9. The number alone is not a problem, so the Application
// also has to be slow in the steps that depend on it. They are heuristics:
// Argo CD documents no limit.
const (
	oversizedResources = 500
	oversizedMs        = 1000.0 // in those steps, on average
	oversizedMedium    = 0.10   // of all reconciliation time
	oversizedHigh      = 0.30
	oversizedKinds     = 3 // types to show
)

// sizeSteps grow with the number of resources. The time in git_ms also depends
// on the repository and on the templates, so it does not count here.
var sizeSteps = []string{"dedup_ms", "live_ms", "diff_ms", "sync_ms", "health_ms", "set_app_managed_resources_ms", "persist_app_status_ms"}

// OversizedApp finds Applications with so many resources that comparing them is
// slow.
type OversizedApp struct{}

func (OversizedApp) ID() string   { return "9" }
func (OversizedApp) Name() string { return "Oversized Application" }
func (OversizedApp) Description() string {
	return "Applications with so many resources that comparing them is slow, which are candidates to be split. Needs controller logs at info level."
}

func (OversizedApp) Evaluate(s *model.Snapshot) Result {
	var large []model.Application
	var sizes []float64
	for _, a := range s.Apps {
		sizes = append(sizes, float64(a.Resources))
		if a.Resources >= oversizedResources {
			large = append(large, a)
		}
	}
	if len(large) == 0 {
		return Result{}
	}
	if reason := reconcileUnavailable(s); reason != "" {
		return skipped(fmt.Sprintf("%s %d resources or more, but the logs are needed to know whether that is slow. %s",
			plural(len(large), "Application has", "Applications have"), oversizedResources, reason))
	}
	total := 0.0
	for _, a := range s.Logs.Apps {
		total += a.TotalMs
	}
	var res Result
	unseen, fine := 0, 0
	for _, app := range large {
		a := s.Logs.Apps[app.Key()]
		compared := 0
		if a != nil {
			for level, ms := range a.ByLevel {
				if level > 0 { // level 0 only refreshes the resource tree
					compared += len(ms)
				}
			}
		}
		if compared == 0 {
			unseen++
			res.Unchecked = append(res.Unchecked, app.Key())
			continue
		}
		ms := 0.0
		for _, step := range sizeSteps {
			ms += a.StepMs[step]
		}
		if ms /= float64(compared); ms < oversizedMs {
			fine++
			continue
		}
		res.Findings = append(res.Findings, oversizedFinding(app, a, ms, a.TotalMs/total, Median(sizes)))
	}
	if fine > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("%s %d resources or more, but the comparison is still fast.", plural(fine, "Application has", "Applications have"), oversizedResources))
	}
	if unseen > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("%s %d resources or more, but no reconciliation in the logs. Use a longer --since to check.", plural(unseen, "Application has", "Applications have"), oversizedResources))
	}
	return res
}

func oversizedFinding(app model.Application, a *model.AppActivity, ms, share, median float64) Finding {
	f := Finding{
		Subject: app.Key(), Severity: Low, Affected: []string{app.Key()},
		Title:   fmt.Sprintf("%s has %d resources and is slow to compare", app.Key(), app.Resources),
		Measure: &Measure{ms, "ms per reconciliation in steps that grow with the resources"},
		Evidence: []string{
			fmt.Sprintf("It has %d resources. The median of all Applications is %s.", app.Resources, Number(median)),
			fmt.Sprintf("Each reconciliation spends %s in the steps that grow with the number of resources, on average.", millis(ms)),
		},
		Impact: fmt.Sprintf("It uses %.0f%% of all reconciliation time in the logs. A change to any of its resources can make Argo CD compare all of them again.", share*100),
		Fix:    "Split it into smaller Applications.",
		Risk: "Medium. Moving a resource to another Application can delete it, if the old one syncs with prune first. " +
			"Before the move, set the annotation argocd.argoproj.io/sync-options: Prune=false on the resources, or turn off automated prune. " +
			"No configuration is suggested, because the right division depends on what the Application contains.",
	}
	switch {
	case share >= oversizedHigh:
		f.Severity = High
	case share >= oversizedMedium:
		f.Severity = Medium
	}
	if step, part := dominantStep(a); step != "" {
		f.Evidence = append(f.Evidence, fmt.Sprintf("Its largest step is %s, with %.0f%% of the measured steps.", stepNames[step], part*100))
	}
	kinds := make([]model.GroupKind, 0, len(app.KindCounts))
	for gk := range app.KindCounts {
		kinds = append(kinds, gk)
	}
	sort.Slice(kinds, func(i, j int) bool {
		if a, b := app.KindCounts[kinds[i]], app.KindCounts[kinds[j]]; a != b {
			return a > b
		}
		return kinds[i].String() < kinds[j].String()
	})
	var top []string
	for _, gk := range kinds[:min(len(kinds), oversizedKinds)] {
		top = append(top, fmt.Sprintf("%s (%d)", gk, app.KindCounts[gk]))
	}
	switch {
	case len(kinds) == 1:
		f.Evidence = append(f.Evidence, fmt.Sprintf("All of them are of type %s.", kinds[0]))
	case len(kinds) > 1:
		f.Evidence = append(f.Evidence, fmt.Sprintf("Most common of its %d types: %s.", len(kinds), strings.Join(top, ", ")))
	}
	if app.Namespaces > 1 {
		f.Fix = fmt.Sprintf("Split it into smaller Applications. Its resources are in %d namespaces, so one Application for each namespace, or group of namespaces, is a natural division.", app.Namespaces)
	} else {
		f.Fix += " One Application for each component is the usual division."
	}
	return f
}
