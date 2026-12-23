package collect

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestReadOnlyTransport(t *testing.T) {
	sent := 0
	rt := readOnlyTransport{transportFunc(func(*http.Request) (*http.Response, error) {
		sent++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	cases := []struct {
		method, path string
		allowed      bool
	}{
		{"GET", "/api/v1/namespaces/argocd/configmaps/argocd-cm", true},
		{"GET", "/api/v1/namespaces/argocd/pods/x:8082/proxy/metrics", true},
		{"GET", "/api/v1/namespaces/secrets/pods", true},
		{"POST", "/api/v1/namespaces/argocd/configmaps", false},
		{"PATCH", "/apis/argoproj.io/v1alpha1/namespaces/argocd/applications/a", false},
		{"PUT", "/api/v1/namespaces/argocd/configmaps/argocd-cm", false},
		{"DELETE", "/api/v1/namespaces/argocd/pods/x", false},
		{"GET", "/api/v1/secrets", false},
		{"GET", "/api/v1/namespaces/argocd/secrets", false},
		{"GET", "/api/v1/namespaces/argocd/secrets/argocd-secret", false},
		{"GET", "/api/v1/watch/namespaces/argocd/secrets", false},
		{"GET", "/k8s/clusters/c-1/api/v1/namespaces/argocd/secrets", false}, // API behind a proxy
	}
	for _, c := range cases {
		before := sent
		req := httptest.NewRequest(c.method, "https://cluster"+c.path, nil)
		_, err := rt.RoundTrip(req)
		if (err == nil) != c.allowed || (sent > before) != c.allowed {
			t.Errorf("%s %s: err = %v, sent = %v, want allowed = %v", c.method, c.path, err, sent > before, c.allowed)
		}
	}
}

func TestFilterKeysDropsCredentials(t *testing.T) {
	got := filterKeys(map[string]string{
		"dex.config": "clientSecret: hunter2", "oidc.config": "clientSecret: hunter2", "url": "https://argocd",
		"resource.exclusions": "[]", "resource.customizations.ignoreResourceUpdates.all": "x",
	})
	if len(got) != 2 {
		t.Errorf("kept %v", got)
	}
}

func TestParseConfig(t *testing.T) {
	cfg, warnings := parseConfig(map[string]string{
		"resource.exclusions":                               "- apiGroups: ['*.example.com']\n  kinds: [Widget]\n  clusters: ['https://prod-*']\n",
		"resource.customizations.ignoreResourceUpdates.all": "jsonPointers: [/status]",
		"resource.customizations.ignoreResourceUpdates.external-secrets.io_ExternalSecret": "jqPathExpressions: [.status.refreshTime]",
		"resource.customizations.ignoreResourceUpdates.ConfigMap":                          "jsonPointers: [/data]",
		"resource.customizations": "apps/Deployment:\n  ignoreResourceUpdates: |\n    jsonPointers: [/spec/replicas]\n",
	}, map[string]string{"controller.log.level": "WARN", "application.namespaces": "team-*, /^ops-\\d+$/", "controller.sharding.algorithm": "round-robin"}, "v3.6.7")
	if len(warnings) != 0 {
		t.Fatal(warnings)
	}
	excluded := func(group, kind, server string) bool {
		for _, f := range cfg.Exclusions {
			if f.Match(model.GroupKind{Group: group, Kind: kind}, server) {
				return true
			}
		}
		return false
	}
	if !excluded("a.example.com", "Widget", "https://prod-1") || excluded("a.example.com", "Widget", "https://dev") ||
		excluded("a.example.com", "Gadget", "https://prod-1") || !excluded("", "Event", "x") || excluded("", "ConfigMap", "x") {
		t.Error("exclusions do not match like Argo CD")
	}
	if !cfg.Known || !cfg.IgnoreAllStatus || !cfg.IgnoreUpdatesEnabled || len(cfg.IgnoreRules) != 3 ||
		!cfg.IgnoreRules[model.GroupKind{Group: "apps", Kind: "Deployment"}] || cfg.ControllerLogLevel != "warn" || cfg.ShardingAlgorithm != "round-robin" {
		t.Errorf("got %+v", cfg)
	}
	for ns, want := range map[string]bool{"team-a": true, "ops-1": true, "ops-x": false, "other": false} {
		if model.NamespaceMatch(cfg.AppNamespaces, ns) != want {
			t.Errorf("namespace %s: want %v", ns, want)
		}
	}
}

func TestParseConfigDefaultsAndErrors(t *testing.T) {
	cfg, warnings := parseConfig(nil, nil, "")
	if cfg.Known || !cfg.IgnoreUpdatesEnabled || cfg.IgnoreAllStatus || len(warnings) != 0 {
		t.Errorf("got %+v, %v", cfg, warnings)
	}
	cfg, warnings = parseConfig(map[string]string{"resource.exclusions": "{", "resource.ignoreResourceUpdatesEnabled": "false"}, nil, "")
	if len(warnings) != 1 || cfg.IgnoreUpdatesEnabled {
		t.Errorf("got %+v, %v", cfg, warnings)
	}
}

func TestIgnoreUpdatesDefaultDependsOnVersion(t *testing.T) {
	for version, want := range map[string]bool{"v2.12.3": false, "v2.13.9": false, "v2.14.0": true, "v3.6.7": true, "": true} {
		if cfg, _ := parseConfig(map[string]string{}, nil, version); cfg.IgnoreUpdatesEnabled != want {
			t.Errorf("%q: enabled = %v, want %v", version, cfg.IgnoreUpdatesEnabled, want)
		}
	}
	if cfg, _ := parseConfig(map[string]string{"resource.ignoreResourceUpdatesEnabled": "true"}, nil, "v2.12.3"); !cfg.IgnoreUpdatesEnabled {
		t.Error("the setting must win over the default")
	}
}

func TestReportsHaveNoRepositoryLogin(t *testing.T) {
	u := unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"source": map[string]any{"repoURL": "https://bot:hunter2@git.example.com/mono", "path": "x"}}}}
	app, err := parseApplication(u)
	if err != nil || app.Sources[0].RepoURL != "https://git.example.com/mono" {
		t.Errorf("got %+v, %v", app.Sources, err)
	}
	if k := newGitKey(map[string]string{"repo": "https://token@git.example.com/mono", "request_type": "fetch"}); k != (gitKey{"https://git.example.com/mono", "fetch"}) {
		t.Errorf("got %+v", k)
	}
}

func parseLogFile(t *testing.T, name string) *podLog {
	t.Helper()
	f, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	p, err := parseLog(f)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The files in testdata come from real controllers of each version.
func TestParseRealLogs(t *testing.T) {
	text := parseLogFile(t, "controller-v2.14.21.log")
	app := text.apps["argocd/app1"]
	if text.lines != 6 || app == nil || app.Count != 4 || len(app.ByLevel[1]) != 4 || app.ByLevel[1][0] != 11204 {
		t.Fatalf("v2 text log: %+v", app)
	}
	if len(app.ManifestMs) != 2 || app.ManifestMs[0] != 1031 {
		t.Errorf("v2 manifests: %v", app.ManifestMs)
	}

	js := parseLogFile(t, "controller-v3.6.7.log")
	if a := js.apps["argocd/app1"]; a == nil || a.Count != 2 || a.StepMs["git_ms"] != 505 || a.RefreshedBy[model.GroupKind{Kind: "ConfigMap"}] != 1 {
		t.Errorf("v3 JSON log: %+v", a)
	}
	if a := js.apps["argocd/fight"]; a == nil || a.AutoSyncs["52086becb019752bbcaf3f7f78db2f1f968c608b"] != 2 {
		t.Errorf("the audit copy of each sync message must not count: %+v", a)
	}
	if !js.refreshSeen || text.refreshSeen || js.debugSeen {
		t.Error("wrong log level detection")
	}
}

func TestParseColoredAndBrokenLines(t *testing.T) {
	p, err := parseLog(strings.NewReader(strings.Join([]string{
		"2026-01-02T03:04:05Z \x1b[36mINFO\x1b[0m[2026-01-02T03:04:05Z] Reconciliation completed                      \x1b[36mapp-namespace\x1b[0m=argocd \x1b[36mapplication\x1b[0m=web \x1b[36mcomparison-level\x1b[0m=2 \x1b[36mtime_ms\x1b[0m=120",
		`2026-01-02T03:04:06Z {"msg":"Reconciliation completed","application":`,
		`2026-01-02T03:04:07Z time="x" level=info msg="Reconciliation completed" application="unterminated`,
		`not a log line`,
		``,
		`2026-01-02T03:04:08Z {"level":"debug","msg":"Requesting app refresh caused by object update","app-namespace":"argocd","application":"web","comparison-level":0,"kind":"Pod","api-version":"v1"}`,
		`2026-01-02T03:04:09Z {"level":"debug","msg":"Requesting app refresh caused by object update","app-namespace":"argocd","application":"web","comparison-level":1,"kind":"Deployment","api-version":"apps/v1"}`,
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	a := p.apps["argocd/web"]
	if a == nil || a.Count != 1 || a.ByLevel[2][0] != 120 || !p.debugSeen {
		t.Fatalf("got %+v", a)
	}
	if len(a.RefreshedBy) != 1 || a.RefreshedBy[model.GroupKind{Group: "apps", Kind: "Deployment"}] != 1 {
		t.Errorf("refreshes: %v", a.RefreshedBy)
	}
}

func TestMergeLogsUsesTheSpanOfEachPod(t *testing.T) {
	now := time.Now()
	pod := func(ago time.Duration, app string, n int) *podLog {
		a := model.NewAppActivity()
		a.Count = n
		return &podLog{first: now.Add(-ago), apps: map[string]*model.AppActivity{app: a}}
	}
	// The log of the second pod was rotated and only covers 15 minutes.
	got := mergeLogs([]*podLog{pod(time.Hour, "a/x", 30), pod(15*time.Minute, "a/y", 30), {}}, now)
	if got.Apps["a/x"].PerHour != 30 || got.Apps["a/y"].PerHour != 120 || got.Span != time.Hour {
		t.Errorf("got %v and %v per hour, span %v", got.Apps["a/x"].PerHour, got.Apps["a/y"].PerHour, got.Span)
	}
}

func parseMetricsFile(t *testing.T, name string, at time.Time) *podMetrics {
	t.Helper()
	f, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m, err := parseMetrics(f, at)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestParseRealMetrics(t *testing.T) {
	for _, version := range []string{"v2.14.21", "v3.6.7"} {
		t.Run(version, func(t *testing.T) {
			m := parseMetricsFile(t, "controller-"+version+".metrics", time.Now())
			if m.apps != 3 || m.objects == 0 || m.reconcileSum == 0 || len(m.clusters) != 1 ||
				m.events[eventKey{"https://kubernetes.default.svc", model.GroupKind{Group: "example.com", Kind: "Widget"}}] == 0 {
				t.Errorf("got %+v", m)
			}
			if git := parseMetricsFile(t, "repo-server-"+version+".metrics", time.Now()).git; git[gitKey{"git://172.18.0.1/mono.git", "fetch"}] == 0 {
				t.Errorf("git requests: %v", git)
			}
		})
	}
}

func TestShardsAreSummedAndRestartsHandled(t *testing.T) {
	start := time.Now()
	key := eventKey{"s", model.GroupKind{Kind: "Pod"}}
	reading := func(at time.Time, events, reconcile float64) *podMetrics {
		return &podMetrics{at: at, apps: 5, clusters: map[string]string{"s": "prod"}, events: map[eventKey]float64{key: events}, reconcileSum: reconcile}
	}
	r := newMetricsResult()
	r.addController("c-0", reading(start, 100, 10), reading(start.Add(2*time.Minute), 300, 30))
	r.addController("c-1", reading(start, 1000, 500), reading(start.Add(2*time.Minute), 20, 4)) // restarted
	if got := r.events[key]; got != 110 {
		t.Errorf("events/min = %v, want 100 + 10", got)
	}
	if len(r.shards) != 2 || r.shards[0].ReconcileSeconds != 10 || r.shards[1].ReconcileSeconds != 2 || r.clusterNames["s"] != "prod" {
		t.Errorf("got %+v", r.shards)
	}
	rates := r.eventRates(model.Config{Exclusions: []model.ResourceFilter{{Kinds: []string{"Pod"}}}})
	if len(rates) != 1 || !rates[0].Excluded {
		t.Errorf("got %+v", rates)
	}
}

func fakePrometheus(t *testing.T, installations int) *prometheus {
	t.Helper()
	type result struct {
		Metric map[string]string `json:"metric"`
		Value  [2]any            `json:"value"`
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer t0ken" {
			t.Errorf("unexpected request: %s, %v", r.Method, r.Header)
		}
		q := r.URL.Query().Get("query")
		var out []result
		add := func(v string, labels map[string]string) { out = append(out, result{labels, [2]any{0, v}}) }
		switch {
		case !strings.Contains(q, `cluster="prod"}`):
			t.Errorf("query without the selector: %s", q)
		case strings.HasPrefix(q, "count by (cluster, namespace, job)"):
			for i := range installations {
				add("9", map[string]string{"namespace": "argocd", "cluster": "prod", "job": string(rune('a' + i))})
			}
		case strings.Contains(q, metricQueueWork+"_sum"):
			add("7200", map[string]string{"pod": "c-0", "name": reconcileQueue})
			add("360", map[string]string{"pod": "c-0", "name": operationQueue})
			add("9999", map[string]string{"pod": "c-gone", "name": reconcileQueue})
		case strings.Contains(q, metricQueueWait+"_count"):
			add("600", map[string]string{"pod": "c-0", "name": reconcileQueue})
		case strings.Contains(q, metricQueueWait+"_sum"):
			add("1200", map[string]string{"pod": "c-0", "name": reconcileQueue})
		case strings.Contains(q, metricCPU):
			if !strings.Contains(q, `pod=~"c-0|c-1|r\\.0|r-silent"`) {
				t.Errorf("CPU of every process: %s", q)
			}
			add("1800", map[string]string{"pod": "c-0"})
			add("3600", map[string]string{"pod": "r.0"})
		case strings.Contains(q, metricPending):
			add("7", map[string]string{"pod": "r.0"})
		case strings.Contains(q, metricLimitWait):
			add("NaN", map[string]string{"pod": "r.0"})
		case strings.Contains(q, metricQueue):
			add("1", map[string]string{"pod": "c-0"})
			add("1", map[string]string{"pod": "c-1"})
			add("1", map[string]string{"pod": "c-idle"})
		case strings.Contains(q, metricEvents):
			add("60", map[string]string{"pod": "c-gone", "server": "s", "group": "", "kind": "Pod"})
			add("1200", map[string]string{"pod": "c-0", "server": "s", "group": "", "kind": "Pod"})
			add("600", map[string]string{"pod": "c-1", "server": "s", "group": "", "kind": "Pod"})
		case strings.Contains(q, metricAppInfo):
			add("7", map[string]string{"pod": "c-0"})
		case strings.Contains(q, metricReconcile+"_sum"):
			add("300", map[string]string{"pod": "c-0"})
		case strings.Contains(q, metricGitTime+"_sum"):
			add("60", map[string]string{"repo": "r", "request_type": "fetch"})
		case strings.Contains(q, metricGitTime+"_count"):
			add("10", map[string]string{"repo": "r", "request_type": "fetch"})
		case strings.Contains(q, metricGit):
			add("10", map[string]string{"repo": "r", "request_type": "fetch"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": out}})
	}))
	t.Cleanup(s.Close)
	return &prometheus{baseURL: s.URL + "/", token: "t0ken", selector: `cluster="prod"`, window: time.Hour, client: s.Client()}
}

func TestPrometheus(t *testing.T) {
	r, err := fakePrometheus(t, 1).collect(context.Background(), []string{"c-0", "c-1"}, []string{"r.0", "r-silent"})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.events[eventKey{"s", model.GroupKind{Kind: "Pod"}}]; got != 31 {
		t.Errorf("events/min = %v, want 31", got)
	}
	if len(r.shards) != 3 || r.shards[2].Name != "c-idle" || r.shards[0].Apps != 7 || r.shards[0].ReconcileSeconds != 5 || r.shards[1].EventsPerMinute != 10 || r.git[gitKey{"r", "fetch"}] != 10 {
		t.Errorf("got %+v", r)
	}
}

func TestPrometheusCapacity(t *testing.T) {
	r, err := fakePrometheus(t, 1).collect(context.Background(), []string{"c-0", "c-1"}, []string{"r.0", "r-silent"})
	if err != nil {
		t.Fatal(err)
	}
	want := model.ControllerLoad{Pod: "c-0", Reconcile: model.QueueLoad{Busy: 2, Wait: 2, PerMinute: 10}, Operations: model.QueueLoad{Busy: 0.1}, CPU: model.CPU{Used: 0.5}}
	if len(r.controllers) != 2 || r.controllers[0] != want || r.controllers[1] != (model.ControllerLoad{Pod: "c-1"}) {
		t.Errorf("controllers: %+v", r.controllers)
	}
	if len(r.repoServers) != 1 || r.repoServers[0] != (model.RepoServerLoad{Pod: "r.0", Pending: 7, CPU: model.CPU{Used: 1}}) {
		t.Errorf("repo-servers: %+v", r.repoServers)
	}
}

func TestPrometheusRefusesToMixInstallations(t *testing.T) {
	if _, err := fakePrometheus(t, 2).collect(context.Background(), []string{"c-0", "c-1"}, []string{"r.0", "r-silent"}); err == nil || !strings.Contains(err.Error(), "--prometheus-selector") {
		t.Errorf("err = %v", err)
	}
	if _, err := fakePrometheus(t, 0).collect(context.Background(), []string{"c-0", "c-1"}, []string{"r.0", "r-silent"}); err == nil || !strings.Contains(err.Error(), "no argocd_cluster_events_total") {
		t.Errorf("err = %v", err)
	}
}

func TestParseApplication(t *testing.T) {
	parse := func(doc string) model.Application {
		t.Helper()
		var u unstructured.Unstructured
		if err := yaml.Unmarshal([]byte(doc), &u.Object); err != nil {
			t.Fatal(err)
		}
		app, err := parseApplication(u)
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	app := parse(`
metadata:
  name: web
  namespace: team-a
  annotations: {argocd.argoproj.io/manifest-generate-paths: .;../base}
  ownerReferences: [{kind: ApplicationSet, name: teams}]
spec:
  destination: {server: https://b, namespace: x}
  sources:
    - {repoURL: https://git/a, path: x, helm: {valueFiles: [../v.yaml], parameters: [{name: password, value: hunter2}]}}
    - {repoURL: https://git/b, ref: values}
  syncPolicy: {automated: {selfHeal: true}}
status:
  resources: [{group: apps, kind: Deployment, name: a, namespace: x}, {group: apps, kind: Deployment, name: b}, {kind: Service, name: a}]
  operationState:
    finishedAt: "2026-01-02T03:04:05Z"
    operation: {initiatedBy: {automated: true}, sync: {autoHealAttemptsCount: 4, resources: [{group: apps, kind: Deployment, name: a}]}}
`)
	if app.Key() != "team-a/web" || app.ApplicationSet != "teams" || len(app.Sources) != 2 || app.Sources[0].ValueFiles[0] != "../v.yaml" ||
		len(app.Managed) != 2 || !app.SelfHeal || app.LastSync.HealAttempts != 4 || !app.LastSync.Automated || app.Server != "https://b" || app.LastSync.FinishedAt.IsZero() || len(app.LastSync.Resources) != 1 || app.LastSync.Resources[0].Namespace != "x" {
		t.Errorf("got %+v", app)
	}
	if app.Resources != 3 || app.KindCounts[model.GroupKind{Group: "apps", Kind: "Deployment"}] != 2 || app.Namespaces != 1 {
		t.Errorf("resources: %d in %d namespaces, %v", app.Resources, app.Namespaces, app.KindCounts)
	}
	if parse("spec: {source: {repoURL: r}, syncPolicy: {automated: {enabled: false, selfHeal: true}}}").SelfHeal {
		t.Error("self-heal does nothing when automated sync is disabled")
	}
	if a := parse("spec: {sourceHydrator: {drySource: {repoURL: r}}}"); !a.Hydrated || len(a.Sources) != 0 {
		t.Errorf("got %+v", a)
	}
}

func TestOptionsValidate(t *testing.T) {
	ok := Options{Namespace: "argocd", Since: time.Hour, Sample: time.Minute}
	if err := ok.Validate(); err != nil {
		t.Error(err)
	}
	for _, bad := range []Options{{Since: time.Hour, Sample: time.Minute}, {Namespace: "a", Sample: time.Minute}, {Namespace: "a", Since: time.Hour},
		{Namespace: "a", Since: time.Hour, Sample: time.Minute, Inspect: time.Second},
		{Namespace: "a", Since: time.Hour, Sample: time.Minute, InspectContexts: []string{"prod"}},
	} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}
