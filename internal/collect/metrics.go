package collect

import (
	"io"
	"math"
	"sort"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	prommodel "github.com/prometheus/common/model"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

// Metric names. Checked in v2.12.3, v2.14.21, v3.4.19, v3.5.13 and v3.6.7
// (controller/metrics and reposerver/metrics).
const (
	metricEvents      = "argocd_cluster_events_total"
	metricClusterInfo = "argocd_cluster_info" // the "name" label only exists in v3
	metricObjects     = "argocd_cluster_api_resource_objects"
	metricAppInfo     = "argocd_app_info"
	metricReconcile   = "argocd_app_reconcile"
	metricGit         = "argocd_git_request_total"
	metricGitTime     = "argocd_git_request_duration_seconds"
	metricPending     = "argocd_repo_pending_request_total"             // a gauge, in spite of its name
	metricLimitWait   = "argocd_repo_parallelism_wait_duration_seconds" // from v3.5
	metricCPU         = "process_cpu_seconds_total"
	metricQueue       = "workqueue_depth"
	metricQueueWait   = "workqueue_queue_duration_seconds"
	metricQueueWork   = "workqueue_work_duration_seconds"
	reconcileQueue    = "app_reconciliation_queue"
	operationQueue    = "app_operation_processing_queue"
	queueMatcher      = `name="app_reconciliation_queue"`
)

type eventKey struct {
	server string
	gk     model.GroupKind
}

type gitKey struct{ repo, kind string }

func newGitKey(labels map[string]string) gitKey {
	return gitKey{model.RepoWithoutLogin(labels["repo"]), labels["request_type"]}
}

// minWindowSamples is how many Git requests a short window needs for a mean.
// With fewer, the mean since the pods started says more.
const minWindowSamples = 5

// gitTimes is the duration of the requests in the window, and since the pods
// started when that is known.
type gitTimes struct{ window, start waitTotals }

// podMetrics is one reading of the metrics endpoint of a pod.
type podMetrics struct {
	at           time.Time
	apps         int
	clusters     map[string]string // server to name
	objects      float64
	reconcileSum float64
	events       map[eventKey]float64
	git          map[gitKey]float64
	gitTime      map[gitKey]waitTotals
	queues       map[string]queueTotals
	cpu          float64 // seconds
	pending      float64
	limitWait    waitTotals
}

// waitTotals are the sum and count of a histogram.
type waitTotals struct{ seconds, count float64 }

// mean returns the average between two readings.
func (w waitTotals) mean(after waitTotals) float64 {
	if n := increase(w.count, after.count); n > 0 {
		return increase(w.seconds, after.seconds) / n
	}
	return 0
}

type queueTotals struct {
	wait waitTotals
	work float64 // seconds
}

func (q queueTotals) load(after queueTotals, d time.Duration) model.QueueLoad {
	return model.QueueLoad{
		Busy:      increase(q.work, after.work) / d.Seconds(),
		Wait:      q.wait.mean(after.wait),
		PerMinute: increase(q.wait.count, after.wait.count) / d.Minutes(),
	}
}

func parseMetrics(r io.Reader, at time.Time) (*podMetrics, error) {
	parser := expfmt.NewTextParser(prommodel.UTF8Validation)
	families, err := parser.TextToMetricFamilies(r)
	if err != nil {
		return nil, err
	}
	m := &podMetrics{
		at: at, clusters: map[string]string{}, events: map[eventKey]float64{}, git: map[gitKey]float64{}, gitTime: map[gitKey]waitTotals{}, queues: map[string]queueTotals{},
	}
	each := func(name string, f func(labels map[string]string, metric *dto.Metric)) {
		for _, metric := range families[name].GetMetric() {
			labels := map[string]string{}
			for _, l := range metric.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			f(labels, metric)
		}
	}
	each(metricAppInfo, func(map[string]string, *dto.Metric) { m.apps++ })
	each(metricClusterInfo, func(l map[string]string, _ *dto.Metric) { m.clusters[l["server"]] = l["name"] })
	each(metricObjects, func(_ map[string]string, v *dto.Metric) { m.objects += v.GetGauge().GetValue() })
	each(metricReconcile, func(_ map[string]string, v *dto.Metric) { m.reconcileSum += v.GetHistogram().GetSampleSum() })
	each(metricEvents, func(l map[string]string, v *dto.Metric) {
		m.events[eventKey{l["server"], model.GroupKind{Group: l["group"], Kind: l["kind"]}}] += v.GetCounter().GetValue()
	})
	each(metricGit, func(l map[string]string, v *dto.Metric) {
		m.git[newGitKey(l)] += v.GetCounter().GetValue()
	})
	each(metricGitTime, func(l map[string]string, v *dto.Metric) {
		key := newGitKey(l)
		total := m.gitTime[key]
		m.gitTime[key] = waitTotals{total.seconds + v.GetHistogram().GetSampleSum(), total.count + float64(v.GetHistogram().GetSampleCount())}
	})
	each(metricQueueWait, func(l map[string]string, v *dto.Metric) {
		q := m.queues[l["name"]]
		q.wait = waitTotals{v.GetHistogram().GetSampleSum(), float64(v.GetHistogram().GetSampleCount())}
		m.queues[l["name"]] = q
	})
	each(metricQueueWork, func(l map[string]string, v *dto.Metric) {
		q := m.queues[l["name"]]
		q.work = v.GetHistogram().GetSampleSum()
		m.queues[l["name"]] = q
	})
	each(metricCPU, func(_ map[string]string, v *dto.Metric) { m.cpu = v.GetCounter().GetValue() })
	each(metricPending, func(_ map[string]string, v *dto.Metric) { m.pending += v.GetGauge().GetValue() })
	each(metricLimitWait, func(_ map[string]string, v *dto.Metric) {
		m.limitWait = waitTotals{v.GetHistogram().GetSampleSum(), float64(v.GetHistogram().GetSampleCount())}
	})
	return m, nil
}

// increase returns how much a counter grew. A lower second value means that the
// counter restarted from zero.
func increase(before, after float64) float64 {
	if after < before {
		return after
	}
	return after - before
}

// metricsResult is what both metric sources produce.
type metricsResult struct {
	events       map[eventKey]float64 // per minute
	git          map[gitKey]float64   // per hour
	gitTime      map[gitKey]gitTimes
	clusterNames map[string]string
	shards       []model.Shard
	controllers  []model.ControllerLoad
	repoServers  []model.RepoServerLoad
}

func newMetricsResult() *metricsResult {
	return &metricsResult{
		events: map[eventKey]float64{}, git: map[gitKey]float64{}, gitTime: map[gitKey]gitTimes{}, clusterNames: map[string]string{},
	}
}

// addController adds the change between two readings of one controller pod.
func (r *metricsResult) addController(pod string, before, after *podMetrics) {
	minutes := after.at.Sub(before.at).Minutes()
	if minutes <= 0 {
		return
	}
	shard := model.Shard{
		Name:             pod,
		Apps:             after.apps,
		Objects:          after.objects,
		ReconcileSeconds: increase(before.reconcileSum, after.reconcileSum) / minutes,
	}
	for server, name := range after.clusters {
		shard.Clusters = append(shard.Clusters, server)
		if name != "" {
			r.clusterNames[server] = name
		}
	}
	sort.Strings(shard.Clusters)
	for key, value := range after.events {
		rate := increase(before.events[key], value) / minutes
		r.events[key] += rate
		shard.EventsPerMinute += rate
	}
	r.shards = append(r.shards, shard)
	d := after.at.Sub(before.at)
	r.controllers = append(r.controllers, model.ControllerLoad{
		Pod:        pod,
		Reconcile:  before.queues[reconcileQueue].load(after.queues[reconcileQueue], d),
		Operations: before.queues[operationQueue].load(after.queues[operationQueue], d),
		CPU:        model.CPU{Used: increase(before.cpu, after.cpu) / d.Seconds()},
	})
}

// addRepoServer adds the change between two readings of one repo-server pod.
func (r *metricsResult) addRepoServer(pod string, before, after *podMetrics) {
	hours := after.at.Sub(before.at).Hours()
	if hours <= 0 {
		return
	}
	for key, value := range after.git {
		r.git[key] += increase(before.git[key], value) / hours
	}
	for key, value := range after.gitTime {
		t := r.gitTime[key]
		t.window.seconds += increase(before.gitTime[key].seconds, value.seconds)
		t.window.count += increase(before.gitTime[key].count, value.count)
		t.start.seconds += value.seconds
		t.start.count += value.count
		r.gitTime[key] = t
	}
	r.repoServers = append(r.repoServers, model.RepoServerLoad{
		Pod:       pod,
		Pending:   (before.pending + after.pending) / 2,
		LimitWait: before.limitWait.mean(after.limitWait),
		CPU:       model.CPU{Used: increase(before.cpu, after.cpu) / after.at.Sub(before.at).Seconds()},
	})
}

func (r *metricsResult) eventRates(cfg model.Config) []model.EventRate {
	var out []model.EventRate
	for key, rate := range r.events {
		if rate <= 0 {
			continue
		}
		e := model.EventRate{Server: key.server, GroupKind: key.gk, PerMinute: rate}
		for _, f := range cfg.Exclusions {
			e.Excluded = e.Excluded || f.Match(key.gk, key.server)
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.PerMinute != b.PerMinute {
			return a.PerMinute > b.PerMinute
		}
		return a.Server+a.GroupKind.String() < b.Server+b.GroupKind.String()
	})
	return out
}

func (r *metricsResult) gitRequests() []model.GitRequests {
	var out []model.GitRequests
	for key, rate := range r.git {
		g := model.GitRequests{Repo: key.repo, Type: key.kind, PerHour: rate}
		t := r.gitTime[key]
		w := t.window
		if w.count < minWindowSamples && t.start.count > w.count {
			w, g.SinceStart = t.start, true
		}
		if g.Samples = int(math.Round(w.count)); g.Samples > 0 {
			g.MeanSeconds = w.seconds / w.count
		}
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Repo+out[i].Type < out[j].Repo+out[j].Type })
	return out
}
