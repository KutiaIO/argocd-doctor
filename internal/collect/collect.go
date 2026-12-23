// Package collect reads everything a scan needs from Kubernetes and,
// optionally, from Prometheus. It only sends GET requests.
package collect

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

const (
	annotationGeneratePaths = "argocd.argoproj.io/manifest-generate-paths"
	requestTimeout          = 60 * time.Second
	pageSize                = 250
)

var (
	applicationsGVR    = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	applicationSetsGVR = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applicationsets"}
	versionTag         = regexp.MustCompile(`^v?\d+\.\d+\.\d+`)
)

// Options selects what to scan and where the data comes from.
type Options struct {
	Kubeconfig         string
	Context            string
	Namespace          string
	ControllerSelector string
	RepoServerSelector string

	PrometheusURL       string // empty reads the metrics endpoint of each pod
	PrometheusTokenFile string
	PrometheusSelector  string

	Inspect         time.Duration // how long to watch problem resources, 0 to not do it
	InspectContexts []string      // CLUSTER=CONTEXT, for clusters other than the one of Argo CD

	Since    time.Duration // logs and Prometheus
	Sample   time.Duration // time between the two readings of the endpoints
	Progress func(string)
}

// Validate checks the options that do not need a cluster.
func (o Options) Validate() error {
	switch {
	case o.Namespace == "":
		return errors.New("the namespace cannot be empty")
	case o.Since < time.Minute:
		return errors.New("--since must be at least 1m")
	case o.PrometheusURL == "" && o.Sample < 5*time.Second:
		return errors.New("--sample must be at least 5s")
	case o.Inspect != 0 && o.Inspect < 5*time.Second:
		return errors.New("--inspect-duration must be at least 5s")
	}
	_, err := o.inspectContexts()
	return err
}

type collector struct {
	opts    Options
	kube    kubernetes.Interface
	dynamic dynamic.Interface
	prom    *http.Client

	mu       sync.Mutex
	warnings []model.Warning
}

// connect loads one kubeconfig context. Every request of the returned
// configuration goes through readOnlyTransport.
func connect(kubeconfig, name string) (*rest.Config, string, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = kubeconfig
	loader := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: name})
	cfg, err := loader.ClientConfig()
	if err != nil {
		return nil, "", fmt.Errorf("load kubeconfig: %w", err)
	}
	if name == "" {
		if raw, err := loader.RawConfig(); err == nil {
			name = raw.CurrentContext
		}
	}
	cfg.Wrap(func(next http.RoundTripper) http.RoundTripper { return readOnlyTransport{next} })
	cfg.QPS, cfg.Burst = 20, 40
	cfg.UserAgent = "argocd-doctor"
	return cfg, name, nil
}

// Collect connects to the cluster and takes a snapshot. When opts.Inspect is
// set, plan chooses what to watch from the data collected so far.
func Collect(ctx context.Context, opts Options, plan func(*model.Snapshot) model.InspectPlan) (*model.Snapshot, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	cfg, name, err := connect(opts.Kubeconfig, opts.Context)
	if err != nil {
		return nil, err
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(rest.CopyConfig(cfg))
	if err != nil {
		return nil, err
	}
	c := &collector{opts: opts, kube: kube, dynamic: dyn, prom: &http.Client{Timeout: requestTimeout}}
	snap, err := c.run(ctx)
	if err != nil {
		return nil, err
	}
	snap.Context = name
	if opts.Inspect > 0 {
		if err := c.inspect(ctx, cfg, snap, plan(snap)); err != nil {
			return nil, err
		}
		snap.Warnings = c.warnings
	}
	return snap, nil
}

func (c *collector) progress(format string, args ...any) {
	if c.opts.Progress != nil {
		c.opts.Progress(fmt.Sprintf(format, args...))
	}
}

func (c *collector) warn(message string, err error) {
	w := model.Warning{Message: message}
	if err != nil {
		w.Detail = err.Error()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.warnings = append(c.warnings, w)
}

func (c *collector) run(ctx context.Context) (*model.Snapshot, error) {
	controllers, err := c.pods(ctx, c.opts.ControllerSelector)
	if err != nil {
		return nil, fmt.Errorf("list application controller pods: %w", err)
	}
	if len(controllers) == 0 {
		return nil, fmt.Errorf("no running pod matches %q in namespace %q; check --namespace and --controller-selector",
			c.opts.ControllerSelector, c.opts.Namespace)
	}
	repoServers, err := c.pods(ctx, c.opts.RepoServerSelector)
	if err != nil || len(repoServers) == 0 {
		c.warn("No repo-server pod was found, so Git request counts are missing.", err)
	}

	snap := &model.Snapshot{
		Namespace: c.opts.Namespace, Controllers: len(controllers), ArgoVersion: argoVersion(controllers[0]),
	}
	if model.BeforeVersion(snap.ArgoVersion, 2, 12) || model.AtLeastVersion(snap.ArgoVersion, 3, 7) {
		c.warn(fmt.Sprintf("Argo CD %s is outside the versions that this tool was checked against, v2.12 to v3.6. "+
			"Check each suggestion in the documentation of your version.", snap.ArgoVersion), nil)
	}
	c.progress("Reading configuration, Applications and ApplicationSets")
	snap.Config = c.config(ctx, snap.ArgoVersion)
	if len(repoServers) > 0 {
		snap.Config.LsRemoteLimit = max(0, setting(mainContainer(repoServers[0], "repo-server"), "", "ARGOCD_GIT_LS_REMOTE_PARALLELISM_LIMIT", snap.Config.LsRemoteLimit))
	}
	if snap.Apps, err = c.applications(ctx, snap.Config); err != nil {
		return nil, fmt.Errorf("list Applications: %w", err)
	}
	snap.AppSets = c.applicationSets(ctx, snap.Config)

	snap.Capacity.Components = c.components(ctx)
	metrics, source, window, err := c.metrics(ctx, controllers, repoServers)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err != nil {
		reason := "The Argo CD metrics could not be read."
		c.warn(reason, err)
		snap.Events = model.Events{Reason: reason}
		snap.ShardsReason = reason
	} else {
		snap.Events = model.Events{Available: true, Source: source, Window: window, Rates: metrics.eventRates(snap.Config)}
		snap.GitRequests = metrics.gitRequests()
		snap.ClusterNames = metrics.clusterNames
		snap.Capacity.Controllers, snap.Capacity.RepoServers = metrics.controllers, metrics.repoServers
		addLimits(&snap.Capacity, snap.Config, controllers, repoServers)
		if len(metrics.shards) == len(controllers) {
			snap.Shards = metrics.shards
		} else {
			snap.ShardsReason = fmt.Sprintf("Metrics came from %d of %d application controller pods.", len(metrics.shards), len(controllers))
			c.warn(snap.ShardsReason+" Rule 5 needs all of them, and event rates may be too low.", nil)
		}
	}

	c.progress("Reading application controller logs of the last %s", c.opts.Since)
	snap.Logs = c.logs(ctx, controllers)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snap.Warnings = c.warnings
	return snap, nil
}

func (c *collector) pods(ctx context.Context, selector string) ([]corev1.Pod, error) {
	list, err := c.kube.CoreV1().Pods(c.opts.Namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	var out []corev1.Pod
	for _, p := range list.Items {
		if p.Status.Phase == corev1.PodRunning && p.DeletionTimestamp == nil {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// mainContainer finds the Argo CD container, since a pod can have sidecars.
func mainContainer(pod corev1.Pod, component string) corev1.Container {
	for _, ctr := range pod.Spec.Containers {
		if strings.Contains(ctr.Name, component) {
			return ctr
		}
	}
	return pod.Spec.Containers[0]
}

func argoVersion(pod corev1.Pod) string {
	image, _, _ := strings.Cut(mainContainer(pod, "application-controller").Image, "@")
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") && versionTag.MatchString(image[i+1:]) {
		return image[i+1:]
	}
	return ""
}

func (c *collector) config(ctx context.Context, version string) model.Config {
	read := func(name string) map[string]string {
		cm, err := c.kube.CoreV1().ConfigMaps(c.opts.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			c.warn("The ConfigMap "+name+" could not be read, so suggestions may repeat what is already configured.", err)
			return nil
		}
		return filterKeys(cm.Data)
	}
	cfg, warnings := parseConfig(read("argocd-cm"), read("argocd-cmd-params-cm"), version)
	for _, w := range warnings {
		c.warn(w.Message, errors.New(w.Detail))
	}
	return cfg
}

// list reads a custom resource from the Argo CD namespace, or from every
// namespace when application.namespaces allows others.
func (c *collector) list(ctx context.Context, gvr schema.GroupVersionResource, cfg model.Config, use func(unstructured.Unstructured)) error {
	namespace := c.opts.Namespace
	if len(cfg.AppNamespaces) > 0 {
		namespace = metav1.NamespaceAll
	}
	opts := metav1.ListOptions{Limit: pageSize}
	for {
		page, err := c.dynamic.Resource(gvr).Namespace(namespace).List(ctx, opts)
		if err != nil {
			return err
		}
		for _, item := range page.Items {
			ns := item.GetNamespace()
			if ns == c.opts.Namespace || model.NamespaceMatch(cfg.AppNamespaces, ns) {
				use(item)
			}
		}
		if opts.Continue = page.GetContinue(); opts.Continue == "" {
			return nil
		}
	}
}

func (c *collector) applications(ctx context.Context, cfg model.Config) ([]model.Application, error) {
	var out []model.Application
	err := c.list(ctx, applicationsGVR, cfg, func(u unstructured.Unstructured) {
		app, err := parseApplication(u)
		if err != nil {
			c.warn("An Application could not be parsed and was skipped.", err)
			return
		}
		out = append(out, app)
	})
	return out, err
}

func (c *collector) applicationSets(ctx context.Context, cfg model.Config) []model.ApplicationSet {
	var out []model.ApplicationSet
	err := c.list(ctx, applicationSetsGVR, cfg, func(u unstructured.Unstructured) {
		paths, _, _ := unstructured.NestedString(u.Object, "spec", "template", "metadata", "annotations", annotationGeneratePaths)
		out = append(out, model.ApplicationSet{Namespace: u.GetNamespace(), Name: u.GetName(), GeneratePaths: paths})
	})
	if err != nil {
		c.warn("ApplicationSets could not be read.", err)
	}
	return out
}

// metrics reads every source of metrics and returns the source name and window.
func (c *collector) metrics(ctx context.Context, controllers, repoServers []corev1.Pod) (*metricsResult, string, time.Duration, error) {
	if c.opts.PrometheusURL != "" {
		c.progress("Querying Prometheus for the last %s", c.opts.Since)
		p := &prometheus{baseURL: c.opts.PrometheusURL, selector: c.opts.PrometheusSelector, window: c.opts.Since, client: c.prom}
		if c.opts.PrometheusTokenFile != "" {
			token, err := os.ReadFile(c.opts.PrometheusTokenFile)
			if err != nil {
				return nil, "", 0, err
			}
			p.token = strings.TrimSpace(string(token))
		}
		r, err := p.collect(ctx, podNames(controllers), podNames(repoServers))
		return r, "Prometheus", c.opts.Since, err
	}

	c.progress("Reading metrics from %d controller and %d repo-server pods, twice, %s apart",
		len(controllers), len(repoServers), c.opts.Sample)
	read := func() (ctrl, repo []*podMetrics) {
		ctrl, repo = make([]*podMetrics, len(controllers)), make([]*podMetrics, len(repoServers))
		var wg sync.WaitGroup
		for i, pod := range controllers {
			wg.Go(func() { ctrl[i] = c.podMetrics(ctx, pod, "application-controller", 8082) })
		}
		for i, pod := range repoServers {
			wg.Go(func() { repo[i] = c.podMetrics(ctx, pod, "repo-server", 8084) })
		}
		wg.Wait()
		return ctrl, repo
	}
	ctrl1, repo1 := read()
	usable := false
	for _, m := range ctrl1 {
		usable = usable || m != nil
	}
	if !usable {
		return nil, "", 0, errors.New("no application controller pod answered on its metrics endpoint")
	}
	select {
	case <-ctx.Done():
		return nil, "", 0, ctx.Err()
	case <-time.After(c.opts.Sample):
	}
	ctrl2, repo2 := read()

	r := newMetricsResult()
	for i := range ctrl1 {
		if ctrl1[i] != nil && ctrl2[i] != nil {
			r.addController(controllers[i].Name, ctrl1[i], ctrl2[i])
		}
	}
	for i := range repo1 {
		if repo1[i] != nil && repo2[i] != nil {
			r.addRepoServer(repoServers[i].Name, repo1[i], repo2[i])
		}
	}
	if len(r.shards) == 0 {
		return nil, "", 0, errors.New("no application controller pod answered the second reading")
	}
	return r, "controller endpoints", c.opts.Sample, nil
}

// podMetrics reads one pod through the API server proxy, so nothing has to be
// exposed. It returns nil, and a warning, when the pod does not answer.
func (c *collector) podMetrics(ctx context.Context, pod corev1.Pod, component string, port int32) *podMetrics {
	for _, p := range mainContainer(pod, component).Ports {
		if p.Name == "metrics" {
			port = p.ContainerPort
		}
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	at := time.Now()
	body, err := c.kube.CoreV1().RESTClient().Get().Namespace(pod.Namespace).Resource("pods").
		Name(fmt.Sprintf("%s:%d", pod.Name, port)).SubResource("proxy").Suffix("metrics").Stream(ctx)
	if err == nil {
		defer body.Close()
		var m *podMetrics
		if m, err = parseMetrics(body, at); err == nil {
			return m
		}
	}
	c.warn("The metrics endpoint of a "+component+" pod could not be read.", fmt.Errorf("pod %s: %w", pod.Name, err))
	return nil
}

func (c *collector) logs(ctx context.Context, controllers []corev1.Pod) model.Logs {
	now := time.Now()
	since := metav1.NewTime(now.Add(-c.opts.Since))
	results := make([]*podLog, len(controllers))
	var wg sync.WaitGroup
	for i, pod := range controllers {
		wg.Go(func() {
			stream, err := c.kube.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, &corev1.PodLogOptions{
				Container: mainContainer(pod, "application-controller").Name, SinceTime: &since, Timestamps: true,
			}).Stream(ctx)
			if err == nil {
				defer stream.Close()
				results[i], err = parseLog(stream)
			}
			if err != nil {
				c.warn("The log of an application controller pod could not be read completely.", fmt.Errorf("pod %s: %w", pod.Name, err))
			}
		})
	}
	wg.Wait()
	var ok []*podLog
	for _, r := range results {
		if r != nil {
			ok = append(ok, r)
		}
	}
	if len(ok) == 0 {
		return model.Logs{Reason: "The application controller logs could not be read."}
	}
	return mergeLogs(ok, now)
}
