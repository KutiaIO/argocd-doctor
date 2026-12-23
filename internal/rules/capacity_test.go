package rules

import (
	"strings"
	"testing"
	"time"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

func quiet(pod string) model.ControllerLoad {
	return model.ControllerLoad{
		Pod: pod, CPU: model.CPU{Used: 0.2, Limit: 2},
		Reconcile:  model.QueueLoad{Processors: 20, Busy: 2, Wait: 0.05, PerMinute: 30},
		Operations: model.QueueLoad{Processors: 10, Busy: 0.1, Wait: 0.5, PerMinute: 1},
	}
}

// capacity is a healthy installation without high availability.
func capacity() *model.Snapshot {
	s := healthy()
	s.Capacity = model.Capacity{
		Controllers: []model.ControllerLoad{quiet("controller-0"), quiet("controller-1")},
		RepoServers: []model.RepoServerLoad{{Pod: "repo-0", Pending: 1, CPU: model.CPU{Used: 0.1, Limit: 1}}},
		Components: []model.Component{
			{Name: "argocd-application-controller", Pods: 2}, {Name: "argocd-repo-server", Pods: 1},
			{Name: "argocd-server", Pods: 1}, {Name: "argocd-redis", Pods: 1},
		},
	}
	return s
}

func TestCapacityNoProblem(t *testing.T) {
	contains(t, strings.Join(none(t, CapacityLimit{}, capacity()).Notes, "\n"),
		"3 components run with a single pod", "at least 3 nodes", "single application controller")

	ha := capacity()
	ha.Capacity.Components = []model.Component{{Name: "argocd-repo-server", Pods: 2}, {Name: "argocd-server", Pods: 2}, {Name: "argocd-redis-ha", Pods: 3}}
	if n := none(t, CapacityLimit{}, ha).Notes; len(n) != 0 {
		t.Errorf("notes for a highly available installation: %v", n)
	}

	s := capacity()
	s.Capacity.Controllers[0].Operations.Wait = 60 // one slow sync is not a full queue
	s.Capacity.Components[1].Restarts = []model.Restart{{Pod: "repo-0", Reason: "OOMKilled", At: time.Now().Add(-30 * 24 * time.Hour), Count: 1}}
	s.Capacity.RepoServers[0].CPU = model.CPU{Used: 8} // no limit to reach
	none(t, CapacityLimit{}, s)
}

func busyQueue() *model.Snapshot {
	s := capacity()
	s.Capacity.Controllers[1].Reconcile = model.QueueLoad{Processors: 20, Busy: 19, Wait: 12, PerMinute: 300}
	for _, a := range s.Logs.Apps {
		a.StepMs = map[string]float64{"git_ms": 100, "diff_ms": 900, "compare_app_state_ms": 1000}
	}
	return s
}

func TestCapacityNeedsProcessors(t *testing.T) {
	f := one(t, CapacityLimit{}, busyQueue())
	if f.Severity != High || f.Measure.Value != 12 {
		t.Errorf("got %+v", f)
	}
	contains(t, all(f), "reconciliation queue of controller-1", "19 of the 20", "95%", `controller.status.processors: "40"`)

	s := capacity()
	s.Capacity.Controllers[0].Operations = model.QueueLoad{Processors: 10, Busy: 9, Wait: 1, PerMinute: 30}
	f = one(t, CapacityLimit{}, s)
	if f.Severity != Medium {
		t.Errorf("severity = %s", f.Severity)
	}
	contains(t, all(f), "sync queue", `controller.operation.processors: "20"`)
}

func TestCapacityControllerCPU(t *testing.T) {
	s := busyQueue()
	s.Capacity.Controllers[1].CPU.Used = 1.9
	f := one(t, CapacityLimit{}, s)
	contains(t, all(f), "95%", "cannot be divided", "high availability manifests do not help")
	if f.YAML != "" {
		t.Errorf("suggests processors without CPU:\n%s", f.YAML)
	}
	s.Shards[1].Clusters = []string{"https://a", "https://b"}
	contains(t, all(one(t, CapacityLimit{}, s)), "manages 2 clusters", "more controller shards")
}

func TestCapacityControllerWaitsForRepoServer(t *testing.T) {
	s := busyQueue()
	for _, a := range s.Logs.Apps {
		a.StepMs["git_ms"] = 9000
	}
	// A repo-server with room left can answer more processors.
	contains(t, all(one(t, CapacityLimit{}, s)), "91% of the time", "next limit", `processors: "40"`)

	s.Capacity.RepoServers[0].Pending = 20
	res := evaluate(t, CapacityLimit{}, s)
	if len(res.Findings) != 2 {
		t.Fatalf("got %+v", res.Findings)
	}
	for _, f := range res.Findings {
		if f.Subject == "reconciliation queue" {
			contains(t, all(f), "Fix the repo-server first")
			if f.YAML != "" {
				t.Errorf("suggests processors:\n%s", f.YAML)
			}
		}
	}
	s = capacity()
	s.Capacity.Controllers[0].Reconcile = model.QueueLoad{Processors: 1, Busy: 1, Wait: 6, PerMinute: 200}
	contains(t, one(t, CapacityLimit{}, s).YAML, `processors: "20"`)
}

func TestCapacityRepoServer(t *testing.T) {
	s := capacity()
	s.Capacity.RepoServers[0].Pending = 12
	f := one(t, CapacityLimit{}, s)
	if f.Severity != Medium {
		t.Errorf("severity = %s", f.Severity)
	}
	contains(t, all(f), "12 requests", "high availability manifests also help", "replicas: 2")

	s.Capacity.RepoServers[0].CPU.Used = 0.95
	if f := one(t, CapacityLimit{}, s); f.Severity != High {
		t.Errorf("severity = %s", f.Severity)
	}

	s = capacity()
	s.Capacity.RepoServers[0].Parallelism, s.Capacity.RepoServers[0].LimitWait = 2, 3
	contains(t, all(one(t, CapacityLimit{}, s)), "waited 3 s", `reposerver.parallelism.limit: "4"`, "out of memory")

	s.Capacity.RepoServers[0] = model.RepoServerLoad{Pod: "repo-0", Pending: 9, Parallelism: 2} // as before v3.5
	contains(t, all(one(t, CapacityLimit{}, s)), "Only 2 manifests", `reposerver.parallelism.limit: "4"`)

	s = capacity()
	s.Capacity.Components = []model.Component{{Name: "argocd-repo-server", Pods: 2}, {Name: "argocd-server", Pods: 2}, {Name: "argocd-redis-ha", Pods: 3}}
	s.Capacity.RepoServers = []model.RepoServerLoad{{Pod: "repo-0", Pending: 9}, {Pod: "repo-1", Pending: 9}}
	f = one(t, CapacityLimit{}, s)
	contains(t, all(f), "2 repo-server pods", "replicas: 3")
	if strings.Contains(all(f), "high availability") {
		t.Error("suggests what is already installed")
	}
}

func TestCapacityRestarts(t *testing.T) {
	restart := func(component int, reason string) Finding {
		s := capacity()
		s.Capacity.Components[component].Restarts = []model.Restart{{Pod: "pod-0", Reason: reason, At: time.Now().Add(-2 * time.Hour), Count: 3}}
		return one(t, CapacityLimit{}, s)
	}
	f := restart(1, "OOMKilled")
	if f.Severity != High {
		t.Errorf("severity = %s", f.Severity)
	}
	contains(t, all(f), "argocd-repo-server ran out of memory", "restarted 3 times", "reposerver.parallelism.limit", "consider the high availability manifests")

	if f = restart(2, "Error"); f.Severity != Medium {
		t.Errorf("severity = %s", f.Severity)
	}
	f = restart(0, "Error")
	if f.Severity != Low || strings.Contains(all(f), "high availability") {
		t.Errorf("high availability does not replicate the controller:\n%s", all(f))
	}
}

func TestCapacityWithoutMetrics(t *testing.T) {
	s := capacity()
	s.Capacity.RepoServers = nil
	wantSkipped(t, CapacityLimit{}, s, "load of the repo-server is unknown")
	s.Capacity.Components[2].Restarts = []model.Restart{{Pod: "p", At: time.Now(), Count: 1}}
	s.Capacity.Controllers = nil
	res := evaluate(t, CapacityLimit{}, s)
	if res.Status != Problems || len(res.Findings) != 1 {
		t.Errorf("a restart is known without metrics: %+v", res)
	}
	contains(t, strings.Join(res.Notes, "\n"), "the application controller and the repo-server")
}
