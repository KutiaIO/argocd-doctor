package rules

import (
	"fmt"
	"sort"

	"github.com/hmizael/argocd-doctor/internal/model"
)

// Thresholds of rule 1. They are heuristics: Argo CD documents no limit.
const (
	noisyMinRate    = 30.0  // events per minute, with a high share of the total
	noisyMinShare   = 0.20  // share of the events of the cluster
	noisyAlwaysRate = 300.0 // events per minute that matter whatever the share is
	noisyMediumRate = 120.0
	noisyHighRate   = 600.0
)

// NoisyResource finds resource types with a high volume of events.
type NoisyResource struct{}

func (NoisyResource) ID() string   { return "1" }
func (NoisyResource) Name() string { return "Noisy resource" }
func (NoisyResource) Description() string {
	return "Resource types whose event volume keeps the application controller busy."
}

type noisyKind struct {
	gk       model.GroupKind
	rate     float64
	evidence []string
	servers  []string
}

func (NoisyResource) Evaluate(s *model.Snapshot) Result {
	if !s.Events.Available {
		return skipped(s.Events.Reason)
	}
	var res Result
	if !s.Config.Known {
		res.Notes = append(res.Notes, "argocd-cm could not be read, so a suggestion may already be configured.")
	}

	totals := map[string]float64{}
	for _, e := range s.Events.Rates {
		if !e.Excluded {
			totals[e.Server] += e.PerMinute
		}
	}
	byKind := map[model.GroupKind]*noisyKind{}
	for _, e := range s.Events.Rates {
		share := e.PerMinute / totals[e.Server]
		if e.Excluded || e.PerMinute < noisyMinRate || (share < noisyMinShare && e.PerMinute < noisyAlwaysRate) {
			continue
		}
		k := byKind[e.GroupKind]
		if k == nil {
			k = &noisyKind{gk: e.GroupKind}
			byKind[e.GroupKind] = k
		}
		k.rate += e.PerMinute
		k.servers = append(k.servers, e.Server)
		k.evidence = append(k.evidence, fmt.Sprintf("%s events/min in cluster %s, %.0f%% of its events (%s, over %s).",
			number(e.PerMinute), clusterName(s, e.Server), share*100, s.Events.Source, duration(s.Events.Window)))
	}
	kinds := make([]*noisyKind, 0, len(byKind))
	for _, k := range byKind {
		kinds = append(kinds, k)
	}
	sort.Slice(kinds, func(i, j int) bool {
		if kinds[i].rate != kinds[j].rate {
			return kinds[i].rate > kinds[j].rate
		}
		return kinds[i].gk.String() < kinds[j].gk.String()
	})

	managedBy := map[model.GroupKind]int{}
	for _, a := range s.Apps {
		for _, gk := range a.Managed {
			managedBy[gk]++
		}
	}
	for _, k := range kinds {
		refreshes, apps := 0, 0
		for _, a := range s.Logs.Apps {
			if n := a.RefreshedBy[k.gk]; n > 0 {
				refreshes += n
				apps++
			}
		}
		managed := managedBy[k.gk]
		// Ignored updates still count as events. When the logs show that they do
		// not cause refreshes, and the type cannot be excluded, nothing is left to do.
		if managed > 0 && s.Logs.RefreshLogged && refreshes == 0 {
			res.Notes = append(res.Notes, fmt.Sprintf(
				"%s has %s events/min but caused no Application refresh in the logs, so its updates are already ignored.", k.gk, number(k.rate)))
			continue
		}
		f := Finding{Title: fmt.Sprintf("%s generates %s events/min", k.gk, number(k.rate)), Severity: Low, Evidence: k.evidence}
		switch {
		case k.rate >= noisyHighRate:
			f.Severity = High
		case k.rate >= noisyMediumRate:
			f.Severity = Medium
		}
		f.Impact = "The controller processes every one of these events, even those that change nothing in an Application."
		if refreshes > 0 {
			f.Evidence = append(f.Evidence, fmt.Sprintf("The logs show %s of %s caused by this type in %s.",
				plural(refreshes, "refresh", "refreshes"), plural(apps, "Application", "Applications"), duration(s.Logs.Span)))
			f.Impact = fmt.Sprintf("Up to %s reconciliations per hour come from this type, on top of the event processing.",
				number(float64(refreshes)/s.Logs.Span.Hours()))
		} else if !s.Logs.RefreshLogged {
			f.Evidence = append(f.Evidence, "The logs do not show which types cause refreshes at the current log level.")
		}
		if managed > 0 {
			f.Evidence = append(f.Evidence, fmt.Sprintf("%s this type, so it must not be excluded.", plural(managed, "Application manages", "Applications manage")))
		}
		suggestNoisyFix(&f, k, managed > 0, s.Config)
		res.Findings = append(res.Findings, f)
	}
	return res
}

func suggestNoisyFix(f *Finding, k *noisyKind, managed bool, cfg model.Config) {
	const healthNote = "Argo CD still reacts when the health of the resource changes."
	switch {
	case !managed && excludable(k.gk):
		f.Fix = "Exclude the type, so that Argo CD stops watching it."
		clusters := ""
		if len(k.servers) > 0 {
			clusters = "      clusters:\n"
			for _, server := range k.servers {
				clusters += fmt.Sprintf("        - %q\n", server)
			}
		}
		f.YAML = fmt.Sprintf(`# argocd-cm. Add this entry to the resource.exclusions list that you already
# have. Replacing the list would drop its other entries.
data:
  resource.exclusions: |
    - apiGroups:
        - %q
      kinds:
        - %q
%s`, k.gk.Group, k.gk.Kind, clusters)
		f.Risk = "Medium. The type disappears from the resource tree in the UI, and Applications can no longer deploy it. " +
			"No Application lists it today, but check that none of them creates it indirectly and relies on seeing it."
	case !cfg.IgnoreUpdatesEnabled:
		f.Fix = "Ignoring resource updates is turned off. Turn it on, which is the default."
		f.YAML = "# argocd-cm\ndata:\n  resource.ignoreResourceUpdatesEnabled: \"true\"\n"
		f.Risk = "Low. " + healthNote
	case !managed:
		f.Fix = "This type belongs to the resources that workloads create, so excluding it would break the resource tree and health. " +
			"Add the annotation to the template that creates it, together with an ignoreResourceUpdates rule for the type."
		f.YAML = fmt.Sprintf(`# In the manifest that creates the %s, for example spec.template.metadata of a workload
metadata:
  annotations:
    argocd.argoproj.io/ignore-resource-updates: "true"
---
%s`, k.gk.Kind, ignoreUpdatesTemplate(k.gk))
		f.Risk = "Low to medium. " + healthNote + " Changing a pod template restarts its pods."
	case !cfg.IgnoreAllStatus && !cfg.IgnoreRules[k.gk]:
		f.Fix = "Ignore changes that only touch the status of resources. Argo CD v3 does this by default; this installation does not."
		f.YAML = "# argocd-cm\ndata:\n  resource.customizations.ignoreResourceUpdates.all: |\n    jsonPointers:\n      - /status\n"
		f.Risk = "Low. " + healthNote + " If the changing field is outside status, this does not help."
	default:
		f.Fix = "Find the field that keeps changing, by comparing two copies of the resource taken a minute apart, and ignore it."
		f.YAML = ignoreUpdatesTemplate(k.gk)
		if cfg.IgnoreRules[k.gk] {
			f.Fix += " A rule for this type already exists, so add the field to it."
		}
		f.Risk = "Low to medium. " + healthNote + " A real change to an ignored field is only noticed at the next periodic refresh."
	}
}

// excludable is conservative. Core, apps, batch and Argo types are part of the
// resource tree of most Applications, so they are never suggested. Endpoints and
// EndpointSlice are the exception, since Argo CD v3 excludes them by default.
func excludable(gk model.GroupKind) bool {
	switch gk.Group {
	case "":
		return gk.Kind == "Endpoints"
	case "apps", "batch", "argoproj.io", "autoscaling", "networking.k8s.io", "rbac.authorization.k8s.io", "apiextensions.k8s.io":
		return false
	}
	return true
}
