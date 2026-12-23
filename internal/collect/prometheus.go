package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hmizael/argocd-doctor/internal/model"
)

// prometheus reads metrics from a Prometheus-compatible HTTP API.
type prometheus struct {
	baseURL  string
	token    string
	selector string // extra label matchers, such as cluster="prod"
	window   time.Duration
	client   *http.Client
}

type promSample struct {
	labels map[string]string
	value  float64
}

func (p *prometheus) query(ctx context.Context, expr string) ([]promSample, error) {
	u, err := url.Parse(strings.TrimRight(p.baseURL, "/") + "/api/v1/query")
	if err != nil {
		return nil, err
	}
	u.RawQuery = url.Values{"query": {expr}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return nil, err
	}
	var out struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			Result []struct {
				Metric map[string]string  `json:"metric"`
				Value  [2]json.RawMessage `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("Prometheus answered HTTP %d with a body that is not a query result", resp.StatusCode)
	}
	if out.Status != "success" {
		return nil, fmt.Errorf("Prometheus answered HTTP %d: %s", resp.StatusCode, out.Error)
	}
	samples := make([]promSample, 0, len(out.Data.Result))
	for _, r := range out.Data.Result {
		var text string
		if err := json.Unmarshal(r.Value[1], &text); err != nil {
			return nil, err
		}
		v, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, err
		}
		samples = append(samples, promSample{r.Metric, v})
	}
	return samples, nil
}

func (p *prometheus) metric(name string, matchers ...string) string {
	if p.selector != "" {
		matchers = append(matchers, p.selector)
	}
	return name + "{" + strings.Join(matchers, ",") + "}"
}

func (p *prometheus) increase(name string, matchers ...string) string {
	return fmt.Sprintf("increase(%s[%ds])", p.metric(name, matchers...), int(p.window.Seconds()))
}

// collect runs the queries. One Prometheus often holds several Argo CD
// installations, and mixing them would give wrong results, so it stops when the
// selector matches more than one.
func (p *prometheus) collect(ctx context.Context, controllerPods, repoPods []string) (*metricsResult, error) {
	// Events are the only series here without a namespace label of their own, so
	// the namespace is always the one of the scraped pod.
	events, err := p.query(ctx, "count by (cluster, namespace, job) ("+p.metric(metricEvents)+")")
	if err != nil {
		return nil, err
	}
	if len(events) == 0 {
		return nil, fmt.Errorf("no %s series match the selector {%s}", metricEvents, p.selector)
	}
	if len(events) > 1 {
		var found []string
		for _, s := range events {
			found = append(found, fmt.Sprintf("{cluster=%q, namespace=%q, job=%q}", s.labels["cluster"], s.labels["namespace"], s.labels["job"]))
		}
		sort.Strings(found)
		return nil, fmt.Errorf("the metrics come from more than one Argo CD installation: %s; choose one with --prometheus-selector", strings.Join(found, ", "))
	}

	r := newMetricsResult()
	minutes := p.window.Minutes()
	shards := map[string]*model.Shard{}
	live := false // when true, only pods that are still scraped are shards
	shard := func(l map[string]string) *model.Shard {
		name := l["pod"]
		if name == "" {
			name = l["instance"]
		}
		if shards[name] == nil {
			if live {
				return &model.Shard{} // a pod that is gone, such as before a rollout
			}
			shards[name] = &model.Shard{Name: name}
		}
		return shards[name]
	}
	const by = "by (pod, instance) ("
	// A shard without clusters has no argocd_* series to count, but every
	// controller exposes the depth of its queue.
	queues, err := p.query(ctx, "count "+by+p.metric(metricQueue, queueMatcher)+")")
	if err != nil {
		return nil, err
	}
	for _, q := range queues {
		shard(q.labels)
	}
	live = len(queues) > 0

	// Only pods that run now count, and only when the scrape adds a "pod" label.
	controllers, repoServers := map[string]*model.ControllerLoad{}, map[string]*model.RepoServerLoad{}
	controller := func(l map[string]string) *model.ControllerLoad {
		if c := controllers[l["pod"]]; c != nil {
			return c
		}
		return &model.ControllerLoad{}
	}
	repoServer := func(l map[string]string) *model.RepoServerLoad {
		if s := repoServers[l["pod"]]; s != nil {
			return s
		}
		return &model.RepoServerLoad{}
	}
	for _, q := range queues {
		if name := q.labels["pod"]; slices.Contains(controllerPods, name) {
			controllers[name] = &model.ControllerLoad{Pod: name}
		}
	}
	for _, name := range repoPods {
		repoServers[name] = &model.RepoServerLoad{Pod: name}
	}
	queue := func(l map[string]string) *model.QueueLoad {
		if l["name"] == operationQueue {
			return &controller(l).Operations
		}
		return &controller(l).Reconcile
	}
	const byQueue = "sum by (pod, name) ("
	queueNames := fmt.Sprintf(`name=~"%s|%s"`, reconcileQueue, operationQueue)
	seconds := p.window.Seconds()
	quoted := make([]string, 0, len(controllerPods)+len(repoPods))
	for _, name := range append(append([]string(nil), controllerPods...), repoPods...) {
		quoted = append(quoted, regexp.QuoteMeta(name))
	}
	pods := fmt.Sprintf("pod=~%q", strings.Join(quoted, "|"))
	seen := map[string]bool{} // repo-servers with metrics

	queries := []struct {
		expr string
		use  func(promSample)
	}{
		{"sum by (pod, instance, server, group, kind) (" + p.increase(metricEvents) + ")", func(s promSample) {
			key := eventKey{s.labels["server"], model.GroupKind{Group: s.labels["group"], Kind: s.labels["kind"]}}
			r.events[key] += s.value / minutes
			shard(s.labels).EventsPerMinute += s.value / minutes
		}},
		{"count " + by + p.metric(metricAppInfo) + ")", func(s promSample) { shard(s.labels).Apps += int(s.value) }},
		{"sum " + by + p.metric(metricObjects) + ")", func(s promSample) { shard(s.labels).Objects += s.value }},
		{"sum " + by + p.increase(metricReconcile+"_sum") + ")", func(s promSample) {
			shard(s.labels).ReconcileSeconds += s.value / minutes
		}},
		{"count by (pod, instance, server, name) (" + p.metric(metricClusterInfo) + ")", func(s promSample) {
			sh := shard(s.labels)
			sh.Clusters = append(sh.Clusters, s.labels["server"])
			if s.labels["name"] != "" {
				r.clusterNames[s.labels["server"]] = s.labels["name"]
			}
		}},
		{"sum by (repo, request_type) (" + p.increase(metricGit) + ")", func(s promSample) {
			r.git[gitKey{s.labels["repo"], s.labels["request_type"]}] += s.value / p.window.Hours()
		}},
		{"sum by (repo, request_type) (" + p.increase(metricGitTime+"_sum") + ")", func(s promSample) {
			key := gitKey{s.labels["repo"], s.labels["request_type"]}
			t := r.gitTime[key]
			t.window.seconds += s.value
			r.gitTime[key] = t
		}},
		{"sum by (repo, request_type) (" + p.increase(metricGitTime+"_count") + ")", func(s promSample) {
			key := gitKey{s.labels["repo"], s.labels["request_type"]}
			t := r.gitTime[key]
			t.window.count += s.value
			r.gitTime[key] = t
		}},
		{byQueue + p.increase(metricQueueWork+"_sum", queueNames) + ")", func(s promSample) { queue(s.labels).Busy = s.value / seconds }},
		{byQueue + p.increase(metricQueueWait+"_count", queueNames) + ")", func(s promSample) { queue(s.labels).PerMinute = s.value / minutes }},
		// The query above comes first, because this one divides by its result.
		{byQueue + p.increase(metricQueueWait+"_sum", queueNames) + ")", func(s promSample) {
			if q := queue(s.labels); q.PerMinute > 0 {
				q.Wait = s.value / (q.PerMinute * minutes)
			}
		}},
		{"sum by (pod) (" + p.increase(metricCPU, pods) + ")", func(s promSample) {
			controller(s.labels).CPU.Used = s.value / seconds
			repoServer(s.labels).CPU.Used = s.value / seconds
			seen[s.labels["pod"]] = true
		}},
		{fmt.Sprintf("sum by (pod) (avg_over_time(%s[%ds]))", p.metric(metricPending), int(seconds)), func(s promSample) {
			repoServer(s.labels).Pending = s.value
			seen[s.labels["pod"]] = true
		}},
		{fmt.Sprintf("sum by (pod) (%s) / sum by (pod) (%s)", p.increase(metricLimitWait+"_sum"), p.increase(metricLimitWait+"_count")), func(s promSample) {
			if s.value > 0 { // NaN without requests
				repoServer(s.labels).LimitWait = s.value
			}
		}},
	}
	for _, q := range queries {
		samples, err := p.query(ctx, q.expr)
		if err != nil {
			return nil, err
		}
		for _, s := range samples {
			q.use(s)
		}
	}
	for _, sh := range shards {
		sort.Strings(sh.Clusters)
		r.shards = append(r.shards, *sh)
	}
	for _, name := range controllerPods {
		if c := controllers[name]; c != nil {
			r.controllers = append(r.controllers, *c)
		}
	}
	for _, name := range repoPods {
		if seen[name] {
			r.repoServers = append(r.repoServers, *repoServers[name])
		}
	}
	sort.Slice(r.shards, func(i, j int) bool { return r.shards[i].Name < r.shards[j].Name })
	return r, nil
}
