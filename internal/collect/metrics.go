package collect

import (
	"io"
	"sort"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	prommodel "github.com/prometheus/common/model"

	"github.com/hmizael/argocd-doctor/internal/model"
)

// Metric names. Checked in v2.14.21, v3.4.19, v3.5.13 and v3.6.7
// (controller/metrics and reposerver/metrics).
const (
	metricEvents      = "argocd_cluster_events_total"
	metricClusterInfo = "argocd_cluster_info" // the "name" label only exists in v3
	metricObjects     = "argocd_cluster_api_resource_objects"
	metricAppInfo     = "argocd_app_info"
	metricReconcile   = "argocd_app_reconcile"
	metricGit         = "argocd_git_request_total"
	metricQueue       = "workqueue_depth"
	queueMatcher      = `name="app_reconciliation_queue"`
)

type eventKey struct {
	server string
	gk     model.GroupKind
}

type gitKey struct{ repo, kind string }

// podMetrics is one reading of the metrics endpoint of a pod.
type podMetrics struct {
	at           time.Time
	apps         int
	clusters     map[string]string // server to name
	objects      float64
	reconcileSum float64
	events       map[eventKey]float64
	git          map[gitKey]float64
}

func parseMetrics(r io.Reader, at time.Time) (*podMetrics, error) {
	parser := expfmt.NewTextParser(prommodel.UTF8Validation)
	families, err := parser.TextToMetricFamilies(r)
	if err != nil {
		return nil, err
	}
	m := &podMetrics{
		at: at, clusters: map[string]string{}, events: map[eventKey]float64{}, git: map[gitKey]float64{},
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
		m.git[gitKey{l["repo"], l["request_type"]}] += v.GetCounter().GetValue()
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
	clusterNames map[string]string
	shards       []model.Shard
}

func newMetricsResult() *metricsResult {
	return &metricsResult{
		events: map[eventKey]float64{}, git: map[gitKey]float64{}, clusterNames: map[string]string{},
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
}

// addRepoServer adds the change between two readings of one repo-server pod.
func (r *metricsResult) addRepoServer(before, after *podMetrics) {
	hours := after.at.Sub(before.at).Hours()
	if hours <= 0 {
		return
	}
	for key, value := range after.git {
		r.git[key] += increase(before.git[key], value) / hours
	}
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
		out = append(out, model.GitRequests{Repo: key.repo, Type: key.kind, PerHour: rate})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Repo+out[i].Type < out[j].Repo+out[j].Type })
	return out
}
