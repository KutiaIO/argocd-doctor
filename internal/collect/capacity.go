package collect

import (
	"context"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/hmizael/argocd-doctor/internal/model"
)

// componentSelector has the names in the official manifests of v2.14 and v3,
// with and without high availability.
const componentSelector = "app.kubernetes.io/name in (argocd-application-controller, argocd-repo-server, argocd-server, argocd-redis, argocd-redis-ha, argocd-redis-ha-haproxy)"

// components counts the pods of each part of Argo CD and finds restarts.
func (c *collector) components(ctx context.Context) []model.Component {
	pods, err := c.pods(ctx, componentSelector)
	if err != nil {
		c.warn("The pods of Argo CD could not be listed.", err)
		return nil
	}
	return countComponents(pods)
}

func countComponents(pods []corev1.Pod) []model.Component {
	var out []model.Component
	index := map[string]int{}
	for _, pod := range pods {
		name := pod.Labels["app.kubernetes.io/name"]
		i, ok := index[name]
		if !ok {
			i = len(out)
			index[name] = i
			out = append(out, model.Component{Name: name})
		}
		out[i].Pods++
		for _, s := range pod.Status.ContainerStatuses {
			if t := s.LastTerminationState.Terminated; t != nil && s.RestartCount > 0 {
				out[i].Restarts = append(out[i].Restarts, model.Restart{Pod: pod.Name, Reason: t.Reason, At: t.FinishedAt.Time, Count: int(s.RestartCount)})
			}
		}
	}
	return out
}

func podNames(pods []corev1.Pod) []string {
	out := make([]string, len(pods))
	for i, p := range pods {
		out[i] = p.Name
	}
	return out
}

// addLimits completes the measured load with what each pod is allowed to use.
func addLimits(c *model.Capacity, cfg model.Config, controllers, repoServers []corev1.Pod) {
	containers := map[string]corev1.Container{}
	for _, p := range controllers {
		containers[p.Name] = mainContainer(p, "application-controller")
	}
	for _, p := range repoServers {
		containers[p.Name] = mainContainer(p, "repo-server")
	}
	for i := range c.Controllers {
		l := &c.Controllers[i]
		ctr := containers[l.Pod]
		l.CPU.Limit = ctr.Resources.Limits.Cpu().AsApproximateFloat64()
		l.Reconcile.Processors = setting(ctr, "status-processors", "ARGOCD_APPLICATION_CONTROLLER_STATUS_PROCESSORS", cfg.StatusProcessors)
		l.Operations.Processors = setting(ctr, "operation-processors", "ARGOCD_APPLICATION_CONTROLLER_OPERATION_PROCESSORS", cfg.OperationProcessors)
	}
	for i := range c.RepoServers {
		l := &c.RepoServers[i]
		ctr := containers[l.Pod]
		l.CPU.Limit = ctr.Resources.Limits.Cpu().AsApproximateFloat64()
		l.Parallelism = max(0, setting(ctr, "parallelismlimit", "ARGOCD_REPO_SERVER_PARALLELISM_LIMIT", cfg.RepoParallelismLimit))
	}
}

// setting follows the order of Argo CD: a flag, a variable of the container,
// and then the ConfigMap, which the manifests turn into the same variable.
func setting(ctr corev1.Container, flag, env string, configured int) int {
	args := append(append([]string(nil), ctr.Command...), ctr.Args...)
	for i, a := range args {
		name, value, inline := strings.Cut(a, "=")
		if name != "--"+flag {
			continue
		}
		if !inline && i+1 < len(args) {
			value = args[i+1]
		}
		if n, err := strconv.Atoi(value); err == nil {
			return n
		}
	}
	for _, e := range ctr.Env {
		if n, err := strconv.Atoi(e.Value); e.Name == env && err == nil {
			return n
		}
	}
	return configured
}
