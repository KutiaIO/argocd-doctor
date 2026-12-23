package collect

import (
	"math"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

func TestCapacityFromTwoReadings(t *testing.T) {
	start := time.Now()
	r := newMetricsResult()
	r.addController("c-0",
		&podMetrics{at: start, cpu: 10, queues: map[string]queueTotals{reconcileQueue: {wait: waitTotals{100, 10}, work: 50}}},
		&podMetrics{at: start.Add(time.Minute), cpu: 40, queues: map[string]queueTotals{reconcileQueue: {wait: waitTotals{160, 40}, work: 170}}})
	want := model.ControllerLoad{Pod: "c-0", Reconcile: model.QueueLoad{Busy: 2, Wait: 2, PerMinute: 30}, CPU: model.CPU{Used: 0.5}}
	if len(r.controllers) != 1 || r.controllers[0] != want {
		t.Errorf("got %+v", r.controllers)
	}
	r.addRepoServer("r-0", &podMetrics{at: start, pending: 4, limitWait: waitTotals{1, 1}}, &podMetrics{at: start.Add(time.Minute), pending: 8, cpu: 60, limitWait: waitTotals{7, 3}})
	if got := r.repoServers[0]; got.Pending != 6 || got.LimitWait != 3 || got.CPU.Used != 1 {
		t.Errorf("got %+v", got)
	}
}

func TestQueuesInRealMetrics(t *testing.T) {
	for _, version := range []string{"v2.14.21", "v3.6.7"} {
		m := parseMetricsFile(t, "capacity-controller-"+version+".metrics", time.Now())
		q := m.queues[reconcileQueue]
		if q.work <= 0 || q.wait.count <= 0 || q.wait.seconds <= 0 || m.cpu <= 0 || m.queues[operationQueue].wait.count <= 0 {
			t.Errorf("%s: got %+v, cpu %v", version, m.queues, m.cpu)
		}
		if repo := parseMetricsFile(t, "capacity-repo-server-"+version+".metrics", time.Now()); repo.cpu <= 0 || repo.pending <= 0 {
			t.Errorf("%s: cpu %v, pending %v", version, repo.cpu, repo.pending)
		}
	}
}

func TestLimits(t *testing.T) {
	pod := func(name string, ctr corev1.Container) corev1.Pod {
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.PodSpec{Containers: []corev1.Container{ctr}}}
	}
	cfg, _ := parseConfig(map[string]string{}, filterKeys(map[string]string{"controller.operation.processors": "25"}), "")
	c := model.Capacity{Controllers: []model.ControllerLoad{{Pod: "c-0"}, {Pod: "c-1"}}, RepoServers: []model.RepoServerLoad{{Pod: "r-0"}}}
	limits := corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1500m")}}
	addLimits(&c, cfg, []corev1.Pod{
		pod("c-0", corev1.Container{Name: "application-controller", Args: []string{"--status-processors", "50"}, Resources: limits}),
		pod("c-1", corev1.Container{Name: "application-controller", Command: []string{"argocd", "--status-processors=60"},
			Env: []corev1.EnvVar{{Name: "ARGOCD_APPLICATION_CONTROLLER_OPERATION_PROCESSORS", Value: "30"}}}),
	}, []corev1.Pod{pod("r-0", corev1.Container{Name: "repo-server"})})
	a, b := c.Controllers[0], c.Controllers[1]
	if a.Reconcile.Processors != 50 || a.Operations.Processors != 25 || math.Abs(a.CPU.Limit-1.5) > 1e-9 ||
		b.Reconcile.Processors != 60 || b.Operations.Processors != 30 || b.CPU.Limit != 0 || c.RepoServers[0].Parallelism != 0 {
		t.Errorf("got %+v", c)
	}
	if cfg.StatusProcessors != 20 {
		t.Errorf("default = %d", cfg.StatusProcessors)
	}
	cfg, _ = parseConfig(nil, filterKeys(map[string]string{"controller.status.processors": "7", "reposerver.parallelism.limit": "3"}), "")
	if cfg.StatusProcessors != 7 || cfg.RepoParallelismLimit != 3 {
		t.Errorf("got %+v", cfg)
	}
}

func TestCountComponents(t *testing.T) {
	pod := func(component string, restarts int32, last *corev1.ContainerStateTerminated) corev1.Pod {
		return corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: component + "-x", Labels: map[string]string{"app.kubernetes.io/name": component}},
			Status:     corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{RestartCount: restarts, LastTerminationState: corev1.ContainerState{Terminated: last}}}},
		}
	}
	got := countComponents([]corev1.Pod{
		pod("argocd-server", 0, nil), pod("argocd-server", 2, &corev1.ContainerStateTerminated{Reason: "OOMKilled"}), pod("argocd-redis", 0, nil)})
	if len(got) != 2 || got[0].Pods != 2 || len(got[0].Restarts) != 1 || got[0].Restarts[0].Count != 2 || got[0].Restarts[0].Reason != "OOMKilled" || len(got[1].Restarts) != 0 {
		t.Errorf("got %+v", got)
	}
}
