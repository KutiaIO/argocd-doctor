package rules

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hmizael/argocd-doctor/internal/model"
)

// Thresholds of rule 6. They are heuristics: Argo CD documents no limit.
const (
	queueBusyShare  = 0.80 // processors working, on average
	queueWait       = 5.0  // seconds waiting for a processor, on average
	queueMinPerMin  = 5.0  // below this, a few slow items can explain the wait
	cpuShare        = 0.80 // of the CPU limit
	repoPending     = 5.0  // requests in progress or waiting, for each repo-server
	repoLimitWait   = 1.0  // seconds waiting for the parallelism limit, on average
	manifestShare   = 0.50 // of the reconciliation steps
	restartRecent   = 7 * 24 * time.Hour
	defaultReplicas = 1
)

// CapacityLimit finds the component that limits Argo CD, and says whether the
// fix is more processors, more repo-servers, shards or high availability.
type CapacityLimit struct{}

func (CapacityLimit) ID() string   { return "6" }
func (CapacityLimit) Name() string { return "Capacity and high availability" }
func (CapacityLimit) Description() string {
	return "Components of Argo CD that are at their limit or that crash, and whether more processors, repo-server replicas, shards or the high availability manifests would help."
}

func (CapacityLimit) Evaluate(s *model.Snapshot) Result {
	var res Result
	c := s.Capacity
	res.Notes = append(res.Notes, availabilityNote(c)...)
	repo, repoLimited := repoServerFinding(s)
	if repoLimited {
		res.Findings = append(res.Findings, repo)
	}
	for _, q := range []struct {
		subject, work, key string
		standard           int
		load               func(model.ControllerLoad) model.QueueLoad
	}{
		{"reconciliation queue", "compare Applications", "controller.status.processors", 20, func(l model.ControllerLoad) model.QueueLoad { return l.Reconcile }},
		{"sync queue", "sync Applications", "controller.operation.processors", 10, func(l model.ControllerLoad) model.QueueLoad { return l.Operations }},
	} {
		if f, ok := queueFinding(s, q.subject, q.work, q.key, q.standard, q.load, repoLimited); ok {
			res.Findings = append(res.Findings, f)
		}
	}
	res.Findings = append(res.Findings, restartFindings(c)...)
	if len(c.Controllers) == 0 || len(c.RepoServers) == 0 {
		missing := "the application controller"
		switch {
		case len(c.Controllers) == 0 && len(c.RepoServers) == 0:
			missing += " and the repo-server"
		case len(c.RepoServers) == 0:
			missing = "the repo-server"
		}
		reason := fmt.Sprintf("The load of %s is unknown, because its metrics are missing or have no \"pod\" label.", missing)
		if len(res.Findings) == 0 {
			return Result{Status: Skipped, Reason: reason, Notes: res.Notes}
		}
		res.Notes = append(res.Notes, reason)
	}
	return res
}

func atLimit(c model.CPU) bool { return c.Limit > 0 && c.Used >= cpuShare*c.Limit }

func cpuEvidence(pod string, c model.CPU) string {
	if c.Limit <= 0 {
		return fmt.Sprintf("%s uses %s CPU cores and has no CPU limit.", pod, Number(c.Used))
	}
	return fmt.Sprintf("%s uses %s of the %s CPU cores of its limit (%.0f%%).", pod, Number(c.Used), Number(c.Limit), 100*c.Used/c.Limit)
}

func queueLimited(q model.QueueLoad) bool {
	waits := q.Wait >= queueWait && q.PerMinute >= queueMinPerMin
	return q.Processors > 0 && (waits || q.Busy >= queueBusyShare*float64(q.Processors))
}

func queueFinding(s *model.Snapshot, subject, work, key string, standard int, load func(model.ControllerLoad) model.QueueLoad, repoLimited bool) (Finding, bool) {
	var worst model.ControllerLoad
	score := 0.0
	for _, c := range s.Capacity.Controllers {
		q := load(c)
		if q.Processors <= 0 {
			continue
		}
		busy := q.Busy / float64(q.Processors)
		if queueLimited(q) && busy+q.Wait > score {
			worst, score = c, busy+q.Wait
		}
	}
	if score == 0 {
		return Finding{}, false
	}
	q := load(worst)
	busy := q.Busy / float64(q.Processors)
	f := Finding{
		Subject: subject, Severity: Medium,
		Title:   fmt.Sprintf("The %s of %s is at its limit", subject, worst.Pod),
		Measure: &Measure{q.Wait, "s of wait"},
		Evidence: []string{
			fmt.Sprintf("On average, %s of the %d processors that %s were busy (%.0f%%).", Number(q.Busy), q.Processors, work, busy*100),
			fmt.Sprintf("Each item waited %s s for a processor, on average, at %s items/min.", Number(q.Wait), Number(q.PerMinute)),
			cpuEvidence(worst.Pod, worst.CPU),
		},
		Impact: fmt.Sprintf("Applications wait about %s s in this queue before Argo CD starts to work on them.", Number(q.Wait)),
	}
	if busy >= queueBusyShare && q.Wait >= queueWait {
		f.Severity = High
	}
	clusters := 0
	for _, sh := range s.Shards {
		if sh.Name == worst.Pod {
			clusters = len(sh.Clusters)
		}
	}
	share := 0.0
	if subject == "reconciliation queue" {
		share = manifestTime(s)
	}
	if share >= manifestShare {
		f.Evidence = append(f.Evidence, fmt.Sprintf("Getting manifests from the repo-server takes %.0f%% of the time of the reconciliation steps.", share*100))
	}
	switch {
	case atLimit(worst.CPU):
		f.Fix = "The CPU is the limit, so more processors would not help. Reduce the work with the other findings, or raise the CPU limit of the controller."
		if clusters > 1 {
			f.Fix += fmt.Sprintf(" This pod manages %d clusters, so more controller shards can also divide the work.", clusters)
		} else if clusters == 1 {
			f.Fix += " More shards would not help, because this pod manages a single cluster and a cluster cannot be divided."
		}
		f.Fix += " The high availability manifests do not help here, because they also run a single controller."
		f.Risk = "Low. The controller restarts when its limit changes, and rebuilds its caches."
	case subject == "reconciliation queue" && repoLimited:
		f.Fix = "The processors wait for the repo-server, which is at its limit too. Fix the repo-server first, with its own finding. More processors would only send it more requests."
		f.Risk = "No setting of the controller is suggested, because it is not the cause."
	default:
		f.Fix = "Give the controller more processors. For 1000 Applications, the Argo CD documentation uses 50 to compare and 25 to sync."
		f.YAML = fmt.Sprintf("# argocd-cmd-params-cm. Restart the application controller to apply it.\ndata:\n  %s: \"%d\"\n", key, max(q.Processors*2, standard))
		f.Risk = "Low to medium. More processors use more CPU and memory, and send more requests to the repo-server and to the Kubernetes API."
		if slow := slowRepos(s); share >= manifestShare && len(slow) > 0 {
			f.Fix = "Fix the slow Git of rule 7 first, because the processors spend most of their time waiting for manifests. If the queue is still long after that, give the controller more processors. For 1000 Applications, the Argo CD documentation uses 50 to compare and 25 to sync."
		}
		if share >= manifestShare {
			f.Risk += " The repo-server can become the next limit, so scan again after the change."
		}
	}
	return f, true
}

// manifestTime is the share of the reconciliation steps spent on the
// repo-server, over all Applications in the logs.
func manifestTime(s *model.Snapshot) float64 {
	manifests, total := 0.0, 0.0
	for _, a := range s.Logs.Apps {
		for step := range stepNames {
			total += a.StepMs[step]
		}
		manifests += a.StepMs["git_ms"]
	}
	if total == 0 {
		return 0
	}
	return manifests / total
}

func repoServerFinding(s *model.Snapshot) (Finding, bool) {
	pods := s.Capacity.RepoServers
	pending := 0.0
	var evidence []string
	busyCPU, limitWait, parallelism := false, 0.0, 0
	for _, p := range pods {
		pending += p.Pending
		busyCPU = busyCPU || atLimit(p.CPU)
		limitWait, parallelism = max(limitWait, p.LimitWait), max(parallelism, p.Parallelism)
		evidence = append(evidence, cpuEvidence(p.Pod, p.CPU))
	}
	if len(pods) == 0 {
		return Finding{}, false
	}
	each := pending / float64(len(pods))
	waiting := limitWait >= repoLimitWait
	if each < repoPending && !waiting && !busyCPU {
		return Finding{}, false
	}
	// Before v3.5 no metric shows this wait, but requests above the limit have to
	// wait for it.
	held := parallelism > 0 && (waiting || each > float64(parallelism))
	f := Finding{
		Subject: "repo-server", Severity: Medium, Title: "The repo-server is at its limit",
		Measure: &Measure{each, "requests in progress for each repo-server"},
		Evidence: append([]string{fmt.Sprintf("%s requests were in progress or waiting, on average, for each of the %s.",
			Number(each), plural(len(pods), "repo-server pod", "repo-server pods"))}, evidence...),
		Impact: "Reconciliations and syncs wait for their manifests.",
	}
	if len(pods) == 1 {
		f.Evidence[0] = fmt.Sprintf("%s requests were in progress or waiting, on average, in the only repo-server pod.", Number(each))
	}
	if busyCPU && (each >= repoPending || waiting) {
		f.Severity = High
	}
	if held && !waiting {
		f.Evidence = append(f.Evidence, fmt.Sprintf("Only %s at the same time, because of the parallelism limit.", plural(parallelism, "manifest is generated", "manifests are generated")))
	}
	if waiting {
		f.Evidence = append(f.Evidence, fmt.Sprintf("Requests waited %s s for the parallelism limit of %d, on average.", Number(limitWait), parallelism))
	}
	if held && !busyCPU {
		f.Fix = "The parallelism limit holds requests back while there is CPU left. Raise it, or add repo-server replicas."
		f.YAML = fmt.Sprintf("# argocd-cmd-params-cm. Restart the repo-server to apply it.\ndata:\n  reposerver.parallelism.limit: \"%d\"\n", parallelism*2)
		f.Risk = "Medium. This limit protects the repo-server from running out of memory, so watch its memory after the change."
		return f, true
	}
	if slow := slowRepos(s); len(slow) > 0 && !busyCPU {
		f.Evidence = append(f.Evidence, "Git requests are slow, as rule 7 shows, and each one counts here until it ends.")
		f.Fix = "Fix the slow Git of rule 7 first, and scan again. These requests wait for the Git server and not for the CPU of the repo-server, so more replicas would hardly help."
		f.Risk = "No setting of the repo-server is suggested, because it is not the cause."
		return f, true
	}
	f.Fix = "Add repo-server replicas. If rule 2 has a finding, fix it too, since it is a common cause of needless manifest generation."
	if !highlyAvailable(s.Capacity) {
		f.Fix += " This is the case where the high availability manifests also help with speed, because they run 2 repo-servers. Use them if you also want Argo CD to survive the loss of a node. Otherwise, more replicas are enough."
	}
	f.YAML = fmt.Sprintf("# Patch for the argocd-repo-server Deployment\nspec:\n  replicas: %d\n", max(len(pods)+1, 2))
	f.Risk = "Low. Each replica needs its own CPU, memory and disk, and clones the repositories again."
	return f, true
}

func component(c model.Capacity, name string) model.Component {
	for _, x := range c.Components {
		if x.Name == name {
			return x
		}
	}
	return model.Component{Name: name}
}

func highlyAvailable(c model.Capacity) bool {
	return component(c, "argocd-redis-ha").Pods > 1 && component(c, "argocd-repo-server").Pods > 1 && component(c, "argocd-server").Pods > 1
}

// single returns the parts that stop working when one pod stops, among those
// that the high availability manifests replicate.
func single(c model.Capacity) []string {
	var out []string
	for _, name := range []string{"argocd-repo-server", "argocd-server", "argocd-redis"} {
		if component(c, name).Pods == defaultReplicas {
			out = append(out, name)
		}
	}
	return out
}

func availabilityNote(c model.Capacity) []string {
	names := single(c)
	if len(names) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%s with a single pod: %s. The Argo CD documentation recommends the high availability manifests for production. "+
		"They protect against the loss of a pod or node, need at least 3 nodes and still run a single application controller, so they are not a fix for a slow controller.",
		plural(len(names), "component runs", "components run"), strings.Join(names, ", "))}
}

func restartFindings(c model.Capacity) []Finding {
	var out []Finding
	for _, comp := range c.Components {
		var recent []model.Restart
		memory := false
		for _, r := range comp.Restarts {
			if time.Since(r.At) <= restartRecent {
				recent = append(recent, r)
				memory = memory || r.Reason == "OOMKilled"
			}
		}
		if len(recent) == 0 {
			continue
		}
		sort.Slice(recent, func(i, j int) bool { return recent[i].At.After(recent[j].At) })
		f := Finding{
			Subject: "restarts of " + comp.Name, Severity: Low, Title: comp.Name + " restarted recently",
			Impact: "While a pod restarts, the work that it does stops or moves to the other pods.",
			Fix:    "Find the reason in the log of the previous container, with kubectl logs --previous.",
			Risk:   "No setting is suggested, because the cause is not known.",
		}
		restarts := 0
		for i, r := range recent {
			restarts += r.Count
			if i < maxShownFields {
				f.Evidence = append(f.Evidence, fmt.Sprintf("%s stopped %s ago with reason %s. It restarted %s since it was created.",
					r.Pod, duration(time.Since(r.At)), orUnknown(r.Reason), plural(r.Count, "time", "times")))
			}
		}
		f.Measure = &Measure{float64(restarts), "restarts"}
		if memory {
			f.Severity, f.Title = High, comp.Name+" ran out of memory"
			f.Fix = "Raise the memory limit of this component."
			switch comp.Name {
			case "argocd-application-controller":
				f.Fix += " Excluding resource types that you do not need also reduces its memory, as does dividing several clusters between shards."
			case "argocd-repo-server":
				f.Fix += " You can also limit how many manifests it generates at the same time, with reposerver.parallelism.limit."
			}
			f.Risk = "Low. The pods restart when the limit changes, and the node needs the extra memory."
		}
		if comp.Pods == defaultReplicas && comp.Name != "argocd-application-controller" {
			f.Evidence = append(f.Evidence, "It runs a single pod, so nothing replaces it during a restart.")
			f.Fix += " After that, consider the high availability manifests: this is the problem that they solve."
			if !memory {
				f.Severity = Medium
			}
		}
		out = append(out, f)
	}
	return out
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
