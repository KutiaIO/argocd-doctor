package rules

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

// Thresholds of rule 4. From v2.13 on, the self-heal backoff grows to 5 minutes,
// so a permanent conflict settles at about 12 syncs per hour. Before, it repeats
// every 5 seconds by default.
const (
	healMinRepeats  = 3   // repeated syncs in the logs
	healMinPerHour  = 4.0 // repeated syncs per hour
	healHighPerHour = 60.0
	healMinAttempts = 5 // attempts in the Application status, without logs
	healRecent      = time.Hour
	healMinSpan     = 20 * time.Minute // enough to see 3 repeats, 5 minutes apart
)

// SelfHealConflict finds Applications that Argo CD keeps correcting because
// something else keeps changing them back.
type SelfHealConflict struct{}

func (SelfHealConflict) ID() string   { return "4" }
func (SelfHealConflict) Name() string { return "Self-heal conflict" }
func (SelfHealConflict) Description() string {
	return "Applications that self-heal syncs again and again to the same revision, because an operator, an HPA or a webhook changes the same fields."
}

var scalable = map[model.GroupKind]bool{
	{Group: "apps", Kind: "Deployment"}:     true,
	{Group: "apps", Kind: "StatefulSet"}:    true,
	{Group: "apps", Kind: "ReplicaSet"}:     true,
	{Group: "argoproj.io", Kind: "Rollout"}: true,
}

func (SelfHealConflict) Evaluate(s *model.Snapshot) Result {
	noLogs := reconcileUnavailable(s)
	if noLogs != "" && !hasHealCounter(s) {
		return skipped("Before v2.13, only the controller logs show repeated syncs. " + noLogs)
	}
	var res Result
	if noLogs != "" {
		res.Notes = append(res.Notes, "Without controller logs, only the attempt counter in the Application status was checked, and it does not show how often syncs repeat. "+noLogs)
	}
	if noLogs == "" && s.Logs.Span < healMinSpan && hasHealCounter(s) {
		res.Notes = append(res.Notes, fmt.Sprintf("The logs only cover %s. A permanent conflict can repeat only every 5 minutes, so the attempt counter in the Application status was also used.", duration(s.Logs.Span)))
	}
	enabled := 0
	for _, app := range s.Apps {
		if !app.SelfHeal {
			continue
		}
		enabled++
		if f, ok := healFinding(s, app, noLogs == ""); ok {
			res.Findings = append(res.Findings, f)
		}
	}
	if enabled == 0 {
		res.Notes = []string{"No Application has self-heal turned on."}
	}
	return res
}

// hasHealCounter tells whether the Application status counts self-heal attempts.
// The counter came with the backoff.
func hasHealCounter(s *model.Snapshot) bool { return !model.BeforeVersion(s.ArgoVersion, 2, 13) }

func healFinding(s *model.Snapshot, app model.Application, haveLogs bool) (Finding, bool) {
	key := app.Key()
	f := Finding{Subject: key, Title: key + " is synced again and again to the same revision", Affected: []string{key}}
	last := app.LastSync

	repeated := repeatedSyncs(s, key)
	if haveLogs && (repeated.found || s.Logs.Span >= healMinSpan || !hasHealCounter(s)) {
		if !repeated.found {
			return f, false
		}
		f.Measure = &Measure{repeated.perHour, "repeated syncs/hour"}
		f.Severity = Medium
		if repeated.perHour >= healHighPerHour {
			f.Severity = High
		}
		f.Evidence = append(f.Evidence, fmt.Sprintf("%d repeated automated syncs to a revision that was already synced, in %s of logs.", repeated.count, duration(s.Logs.Span)))
		f.Impact = fmt.Sprintf("About %s needless syncs per hour, each with a full comparison and writes to the Kubernetes API.", Number(repeated.perHour))
	} else {
		if !last.Automated || last.HealAttempts < healMinAttempts || time.Since(last.FinishedAt) > healRecent {
			return f, false
		}
		f.Severity = Low
		f.Title = key + " may be in a self-heal conflict"
		f.Impact = "Each repeated sync costs a full comparison and writes to the Kubernetes API. Longer logs are needed to know how many there are."
	}
	if last.HealAttempts > 0 {
		f.Evidence = append(f.Evidence, fmt.Sprintf("The Application status counts %s.", plural(last.HealAttempts, "self-heal attempt", "self-heal attempts")))
	}

	target := model.GroupKind{}
	var names []string
	hpa := false
	// Only a self-heal sync is automated and limited to some resources. Before
	// v2.13 there is no attempt counter to tell it.
	if last.Automated {
		for _, r := range last.Resources {
			names = append(names, r.GroupKind.String()+" "+r.Name)
			if target.Kind == "" || (scalable[r.GroupKind] && !scalable[target]) {
				target = r.GroupKind
			}
		}
	}
	for _, gk := range app.Managed {
		hpa = hpa || gk == model.GroupKind{Group: "autoscaling", Kind: "HorizontalPodAutoscaler"}
	}
	hpa = hpa && scalable[target]
	if len(names) > 0 {
		sort.Strings(names)
		shown := names
		if len(shown) > 5 {
			shown = append(append([]string(nil), names[:5]...), fmt.Sprintf("and %d more", len(names)-5))
		}
		f.Evidence = append(f.Evidence, "The last self-heal corrected: "+strings.Join(shown, ", ")+".")
	}

	seen := conflicts(s, key)
	f.Evidence = append(f.Evidence, seen.evidence...)
	ignored := []ignoredResource{{target, nil}}
	comment := "# Replace the path with the field shown as different in the Argo CD diff.\n"
	switch {
	case len(seen.ignored) > 0:
		ignored, comment = seen.ignored, ""
		f.Fix = "Choose one owner for these fields. Either stop the other program from writing them, or remove them from Git. The YAML is a third option: Argo CD ignores the fields."
		if seen.scaled {
			f.Fix = "Let whatever scales the workload, such as an autoscaler, own the number of replicas. The best fix is to remove spec.replicas from the manifest in Git. The YAML is the alternative."
		}
	case len(seen.drifted) > 0:
		ignored, comment = seen.drifted, "# Keep only the fields that the Argo CD diff also shows as different.\n"
		f.Fix = "Compare the fields above with the Argo CD diff. If the manifest in Git repeats a name in a list, correct it in Git. If an admission webhook changes the field, use the YAML."
	case seen.rewritten && !hpa:
		ignored = nil
		f.Fix = "If the Argo CD diff shows the amounts above, write them in Git as the cluster stores them: \"1\", with quotes, instead of 1000m or of the number 1. In a Helm template, use the quote function. Upgrading Argo CD also helps when it does not know a field of the manifest. If the diff shows another field, that one is the cause."
	case hpa:
		ignored[0].fields, comment = []model.FieldPath{{"spec", "replicas"}}, ""
		f.Evidence = append(f.Evidence, "The same Application has a HorizontalPodAutoscaler, which also sets the number of replicas. This is the likely cause, not a proven one.")
		f.Fix = "Let the autoscaler own the number of replicas. The best fix is to remove spec.replicas from the manifest in Git. The YAML is the alternative."
	case target.Kind == "":
		ignored[0].kind.Kind = "REPLACE_WITH_KIND"
		f.Fix = "Find what changes the resource, then either stop it or tell Argo CD to ignore that field."
	case s.Inspection.Requested:
		f.Fix = "The inspection did not find the field. Look at the Argo CD diff to see it, or run the scan again with a longer --inspect-duration. Then either stop what changes it or ignore the field."
	default:
		f.Fix = "Another controller changes this resource, or the cluster rewrites a value that Argo CD applies. The collected data does not say which field or which controller. Run the scan with --inspect to find them, or look at the Argo CD diff and at metadata.managedFields. Then either stop that controller or ignore the field."
	}
	f.YAML = fmt.Sprintf(`%sapiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: %s
  namespace: %s
spec:
  ignoreDifferences:
%s  syncPolicy:
    syncOptions:
      - RespectIgnoreDifferences=true
`, comment, app.Name, app.Namespace, ignoreDifferencesYAML(ignored))
	if ignored == nil {
		f.YAML = ""
		f.Risk = "Low. The amounts stay the same, but a change to a pod template can restart its pods."
		return f, true
	}
	f.Risk = "Medium. Argo CD stops showing and correcting drift in the ignored field, including unwanted changes."
	if app.ApplicationSet != "" {
		f.Risk += " An ApplicationSet creates this Application, so make the change in its template."
	}
	return f, true
}

type repeats struct {
	found   bool
	count   int
	perHour float64
}

// repeatedSyncs counts the automated syncs to a revision that was already
// synced. The first sync to a revision can be a new commit, so it does not count.
func repeatedSyncs(s *model.Snapshot, key string) repeats {
	a := s.Logs.Apps[key]
	if a == nil || s.Logs.Span <= 0 {
		return repeats{}
	}
	var r repeats
	for _, n := range a.AutoSyncs {
		r.count += n - 1
	}
	r.perHour = float64(r.count) / s.Logs.Span.Hours()
	r.found = r.count >= healMinRepeats && r.perHour >= healMinPerHour
	return r
}
