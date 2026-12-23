package rules

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hmizael/argocd-doctor/internal/model"
)

// Thresholds of rule 3. An Application has to be far from the median and also
// be slow or frequent in absolute terms, so small installations stay quiet.
const (
	outlierRatio      = 5.0
	outlierHighRatio  = 10.0
	outlierMinMs      = 1000.0 // median duration
	outlierMinPerHour = 60.0   // the default periodic refresh is 20 to 30 per hour
	outlierMinApps    = 5      // to have a meaningful median
	outlierMinSamples = 3
	outlierMinSpan    = 10 * time.Minute
)

// Outlier finds Applications that reconcile far more often, or far more slowly,
// than the rest.
type Outlier struct{}

func (Outlier) ID() string   { return "3" }
func (Outlier) Name() string { return "Outlier Application" }
func (Outlier) Description() string {
	return "Applications whose reconciliation is far slower or more frequent than the median. Needs controller logs at info level."
}

// reconcileUnavailable explains why the logs have no reconciliations, or
// returns an empty string when they do.
func reconcileUnavailable(s *model.Snapshot) string {
	if !s.Logs.Available {
		return s.Logs.Reason
	}
	for _, a := range s.Logs.Apps {
		if a.Count > 0 {
			return ""
		}
	}
	switch s.Config.ControllerLogLevel {
	case "warn", "warning", "error", "fatal", "panic":
		return fmt.Sprintf("The controller logs at level %q, and this rule needs \"info\". Set controller.log.level to \"info\" in argocd-cmd-params-cm, restart the controller and scan again.",
			s.Config.ControllerLogLevel)
	}
	return "The controller logs have no reconciliations in this period. Check that the log level is \"info\", or use a longer --since."
}

type baseline struct {
	perHour float64
	ms      map[int]float64 // median of the Application medians, by comparison level
	totalMs float64
}

func (Outlier) Evaluate(s *model.Snapshot) Result {
	if reason := reconcileUnavailable(s); reason != "" {
		return skipped(reason)
	}
	var keys []string
	var rates []float64
	base := baseline{ms: map[int]float64{}}
	byLevel := map[int][]float64{}
	for key, a := range s.Logs.Apps {
		if a.Count == 0 {
			continue
		}
		keys = append(keys, key)
		rates = append(rates, a.PerHour)
		base.totalMs += a.TotalMs
		for level, ms := range a.ByLevel {
			if level > 0 && len(ms) >= outlierMinSamples {
				byLevel[level] = append(byLevel[level], Median(ms))
			}
		}
	}
	if len(keys) < outlierMinApps {
		return skipped(fmt.Sprintf("Only %s in the logs, too few to compare. The rule needs %d.",
			plural(len(keys), "Application appears", "Applications appear"), outlierMinApps))
	}
	sort.Strings(keys)
	base.perHour = Median(rates)
	for level, m := range byLevel {
		if len(m) >= outlierMinApps {
			base.ms[level] = Median(m)
		}
	}

	var res Result
	if s.Logs.Span < outlierMinSpan {
		res.Notes = append(res.Notes, fmt.Sprintf("The logs only cover %s, so rates are rough. Log rotation can be the cause.", duration(s.Logs.Span)))
	}
	apps := map[string]model.Application{}
	for _, a := range s.Apps {
		apps[a.Key()] = a
	}
	for _, key := range keys {
		if f, ok := outlierFinding(s, key, apps[key], s.Logs.Apps[key], base); ok {
			res.Findings = append(res.Findings, f)
		}
	}
	return res
}

func outlierFinding(s *model.Snapshot, key string, app model.Application, a *model.AppActivity, base baseline) (Finding, bool) {
	var ratio float64
	var evidence, problems []string

	// Levels are compared separately, because higher levels do more work.
	slow, slowMs, slowText := 0.0, 0.0, ""
	for level := 1; level <= 3; level++ {
		m, fleet := Median(a.ByLevel[level]), base.ms[level]
		if len(a.ByLevel[level]) < outlierMinSamples || fleet == 0 || m < outlierMinMs || m/fleet < outlierRatio || m/fleet <= slow {
			continue
		}
		slow, slowMs = m/fleet, m
		slowText = fmt.Sprintf("Median duration of %s, %sx the median of all Applications (%s), at comparison level %d.",
			millis(m), Number(slow), millis(fleet), level)
	}
	if slow > 0 {
		problems, evidence, ratio = append(problems, "slow"), append(evidence, slowText), slow
	}
	frequent := a.PerHour >= outlierMinPerHour && a.PerHour >= outlierRatio*base.perHour && a.Count >= outlierMinSamples
	if frequent {
		r := a.PerHour / base.perHour
		problems, ratio = append(problems, "frequent"), max(ratio, r)
		evidence = append(evidence, fmt.Sprintf("%s reconciliations/hour, %sx the median of all Applications (%s).",
			Number(a.PerHour), Number(r), Number(base.perHour)))
	}
	if len(problems) == 0 {
		return Finding{}, false
	}

	share := 0.0
	if base.totalMs > 0 {
		share = a.TotalMs / base.totalMs
	}
	measure := &Measure{slowMs, "ms per reconciliation"}
	if frequent {
		measure = &Measure{a.PerHour, "reconciliations/hour"}
	}
	f := Finding{
		Subject:  key,
		Measure:  measure,
		Severity: Medium,
		Title:    fmt.Sprintf("%s reconciles far more %s than the others", key, map[string]string{"slow": "slowly", "frequent": "often", "slow+frequent": "slowly and more often"}[strings.Join(problems, "+")]),
		Affected: []string{key},
		Impact:   fmt.Sprintf("It uses %.0f%% of all reconciliation time in the logs, with 1 of %d Applications.", share*100, len(s.Logs.Apps)),
	}
	switch {
	case ratio >= outlierHighRatio && share >= 0.10:
		f.Severity = High
	case share < 0.02:
		f.Severity = Low
	}

	step, stepShare := dominantStep(a)
	if step != "" {
		evidence = append(evidence, fmt.Sprintf("Its largest step is %s, with %.0f%% of the measured steps.", stepNames[step], stepShare*100))
	}
	trigger, count := topTrigger(a)
	if count > 0 {
		evidence = append(evidence, fmt.Sprintf("%s most often: %s.", trigger, plural(count, "refresh request", "refresh requests")))
	}
	f.Evidence = evidence

	switch {
	case frequent && app.SelfHeal && repeatedSyncs(s, key).found:
		f.Fix = "Automated syncs to the same revision keep repeating, which causes reconciliations. Fix the self-heal conflict that rule 4 reports, then scan again."
		f.Risk = "See the finding of rule 4."
	case frequent && count > 0:
		f.Fix = fmt.Sprintf("Changes to %s trigger most reconciliations. Find the field that keeps changing and ignore it.", trigger)
		seen := observe(s, &noisyKind{gk: trigger})
		if len(seen.fields) > 0 {
			f.Fix = fmt.Sprintf("Changes to %s trigger most reconciliations. Ignore the fields that --inspect saw changing in this type. They may belong to another Application, so check them first.", trigger)
		}
		f.YAML = ignoreUpdatesYAML(trigger, seen.fields)
		f.Risk = "Low to medium. A real change to an ignored field is only noticed at the next periodic refresh."
	case frequent && !s.Logs.RefreshLogged:
		f.Fix = "The logs do not say what triggers these reconciliations. Raise the log level for a while and scan again. Before v3.5, Argo CD only logs the cause at debug level."
		f.YAML = "# argocd-cmd-params-cm, only while you investigate. Restart the controller to apply it.\ndata:\n  controller.log.level: \"debug\"\n"
		f.Risk = "Low. Debug logs are large, so set the level back to info afterwards."
	case step == "git_ms" && strings.TrimSpace(app.GeneratePaths) == "" && filterHelps(app):
		value, _ := suggestPaths(firstGitSource(app))
		f.Fix = "Generating manifests is the slow part. Limit it to commits that touch this Application, and check what makes its templates slow."
		f.YAML = fmt.Sprintf("apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: %s\n  namespace: %s\n  annotations:\n    argocd.argoproj.io/manifest-generate-paths: %q\n",
			app.Name, app.Namespace, value)
		f.Risk = "Medium. If a path is missing from the list, Argo CD keeps old manifests after a commit to it."
	default:
		f.Fix = stepAdvice(step)
		f.Risk = "No setting is suggested, because the right change depends on what the Application contains."
	}
	return f, true
}

// stepNames has the steps that do not contain each other. compare_app_state_ms,
// for example, includes git_ms, live_ms, diff_ms and health_ms.
var stepNames = map[string]string{
	"settings_ms":                  "reading settings",
	"git_ms":                       "getting the manifests from the repo-server",
	"dedup_ms":                     "removing duplicate resources",
	"live_ms":                      "reading the live state",
	"diff_ms":                      "comparing desired and live state",
	"sync_ms":                      "preparing the sync state",
	"health_ms":                    "assessing health",
	"set_app_managed_resources_ms": "storing the managed resources",
	"auto_sync_ms":                 "starting an automated sync",
	"persist_app_status_ms":        "saving the Application status",
}

func dominantStep(a *model.AppActivity) (string, float64) {
	best, total := "", 0.0
	for name := range stepNames {
		v := a.StepMs[name]
		total += v
		if v > a.StepMs[best] || (v == a.StepMs[best] && v > 0 && name < best) {
			best = name
		}
	}
	if total == 0 || a.StepMs[best] == 0 {
		return "", 0
	}
	return best, a.StepMs[best] / total
}

func stepAdvice(step string) string {
	switch step {
	case "git_ms":
		return "Generating manifests is the slow part. Look for slow templates, large charts or remote bases, and check the CPU of the repo-server."
	case "diff_ms", "live_ms", "health_ms", "set_app_managed_resources_ms", "dedup_ms", "sync_ms":
		return "The time grows with the number and size of the resources. Consider splitting this Application into smaller ones."
	case "persist_app_status_ms", "auto_sync_ms":
		return "Writing to the Kubernetes API is the slow part. Check the latency of the API server and the size of the Application status."
	}
	return "No single step stands out. Compare this Application with a normal one in the controller logs."
}

func topTrigger(a *model.AppActivity) (model.GroupKind, int) {
	var best model.GroupKind
	n := 0
	for gk, c := range a.RefreshedBy {
		if c > n || (c == n && gk.String() < best.String()) {
			best, n = gk, c
		}
	}
	return best, n
}

func firstGitSource(app model.Application) model.Source {
	for _, s := range app.Sources {
		if gitSource(s) {
			return s
		}
	}
	return model.Source{}
}

func filterHelps(app model.Application) bool {
	s := firstGitSource(app)
	return s.RepoURL != "" && !model.PinnedRevision(s.TargetRevision) && cleanPath(s.Path) != "."
}
