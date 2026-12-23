// Package model holds the data collected from an Argo CD installation. Rules
// only see this data, never the cluster, so they can be tested with fixtures.
package model

import (
	"regexp"
	"strings"
	"time"

	"github.com/gobwas/glob"
)

// GroupKind identifies a Kubernetes resource type. Group is empty for core.
type GroupKind struct {
	Group string
	Kind  string
}

// String returns "Kind" for core types and "group/Kind" for the others.
func (gk GroupKind) String() string {
	if gk.Group == "" {
		return gk.Kind
	}
	return gk.Group + "/" + gk.Kind
}

// Snapshot is everything a scan collected.
type Snapshot struct {
	Context      string
	Namespace    string
	ArgoVersion  string
	Controllers  int     // application controller pods found
	Shards       []Shard // load of each controller pod, empty if unknown
	ShardsReason string  // why Shards is empty
	Apps         []Application
	AppSets      []ApplicationSet
	Config       Config
	Events       Events
	GitRequests  []GitRequests
	ClusterNames map[string]string // server URL to cluster name
	Logs         Logs
	Inspection   Inspection
	Capacity     Capacity
	Warnings     []Warning
}

// Warning reports data that could not be collected. Detail can hold names and
// addresses, so --anonymize drops it.
type Warning struct {
	Message string
	Detail  string
}

// Application is the part of an Argo CD Application that the rules need.
type Application struct {
	Namespace      string
	Name           string
	ApplicationSet string // owning ApplicationSet, if any
	GeneratePaths  string // manifest-generate-paths annotation
	Hydrated       bool   // uses spec.sourceHydrator
	Sources        []Source
	Server         string      // destination cluster, empty when only its name is known
	Cluster        string      // destination cluster name, when the Application uses it
	Managed        []GroupKind // types listed in status.resources
	SelfHeal       bool        // automated sync with self-heal is on
	LastSync       LastSync

	Resources  int               // entries in status.resources
	KindCounts map[GroupKind]int // the same, by type
	Namespaces int               // different namespaces among them
}

// LastSync describes the most recent sync operation, from status.operationState.
type LastSync struct {
	Automated    bool
	HealAttempts int // autoHealAttemptsCount
	FinishedAt   time.Time
	Resources    []ResourceRef // resources a self-heal sync was limited to
}

// ResourceRef names one resource.
type ResourceRef struct {
	GroupKind GroupKind
	Namespace string // empty for cluster-scoped resources
	Name      string
}

// Key returns namespace/name.
func (a Application) Key() string { return a.Namespace + "/" + a.Name }

// Source is one Application source.
type Source struct {
	RepoURL        string
	Path           string
	TargetRevision string
	Chart          string
	Ref            string
	ValueFiles     []string
}

// ApplicationSet is the part of an ApplicationSet that the rules need.
type ApplicationSet struct {
	Namespace     string
	Name          string
	GeneratePaths string // annotation in spec.template
}

// Config holds the settings read from argocd-cm and argocd-cmd-params-cm.
type Config struct {
	Known bool // false when argocd-cm could not be read

	Exclusions           []ResourceFilter
	IgnoreUpdatesEnabled bool
	IgnoreAllStatus      bool               // /status is ignored for every type
	IgnoreRules          map[GroupKind]bool // types with their own ignoreResourceUpdates

	StatusProcessors     int // of each controller pod
	OperationProcessors  int
	RepoParallelismLimit int // 0 means no limit
	LsRemoteLimit        int // concurrent ls-remote requests, 0 means no limit

	ControllerLogLevel string
	AppNamespaces      []string
	ShardingAlgorithm  string // empty means the default, legacy
}

// Shard is the load of one application controller pod.
type Shard struct {
	Name             string
	Apps             int
	Clusters         []string // server URLs
	Objects          float64  // resources held in the cluster caches
	ReconcileSeconds float64  // time spent reconciling, per minute
	EventsPerMinute  float64
}

// ResourceFilter is one entry of resource.exclusions.
type ResourceFilter struct {
	APIGroups []string `json:"apiGroups,omitempty"`
	Kinds     []string `json:"kinds,omitempty"`
	Clusters  []string `json:"clusters,omitempty"`
}

// Match follows Argo CD: an empty list matches everything, groups and clusters
// are globs, and kinds are exact names or "*".
func (f ResourceFilter) Match(gk GroupKind, server string) bool {
	return matchAny(f.APIGroups, gk.Group, GlobMatch) &&
		matchAny(f.Kinds, gk.Kind, func(p, s string) bool { return p == "*" || p == s }) &&
		matchAny(f.Clusters, server, GlobMatch)
}

func matchAny(patterns []string, value string, match func(pattern, value string) bool) bool {
	for _, p := range patterns {
		if match(p, value) {
			return true
		}
	}
	return len(patterns) == 0
}

// GlobMatch uses the same glob library as Argo CD.
func GlobMatch(pattern, value string) bool {
	g, err := glob.Compile(pattern)
	return err == nil && g.Match(value)
}

// NamespaceMatch follows application.namespaces: globs, or /regular expressions/.
func NamespaceMatch(patterns []string, namespace string) bool {
	for _, p := range patterns {
		if len(p) > 2 && strings.HasPrefix(p, "/") && strings.HasSuffix(p, "/") {
			if re, err := regexp.Compile(p[1 : len(p)-1]); err == nil && re.MatchString(namespace) {
				return true
			}
			continue
		}
		if GlobMatch(p, namespace) {
			return true
		}
	}
	return false
}

// Events holds the resource event rates of argocd_cluster_events_total.
type Events struct {
	Available bool
	Reason    string // why it is not available
	Source    string // "controller endpoints" or "Prometheus"
	Window    time.Duration
	Rates     []EventRate
}

// EventRate is the event rate of one type in one cluster, over all shards.
type EventRate struct {
	Server    string
	GroupKind GroupKind
	PerMinute float64
	Excluded  bool // already matched by resource.exclusions
}

// GitRequests has the Git requests of one type to one repository, over all
// repo-servers: argocd_git_request_total and argocd_git_request_duration_seconds.
type GitRequests struct {
	Repo        string
	Type        string // "fetch" or "ls-remote"
	PerHour     float64
	MeanSeconds float64
	Samples     int  // requests behind MeanSeconds, 0 when it is unknown
	SinceStart  bool // MeanSeconds covers the life of the pods, not the window
}

// Logs holds what was extracted from the application controller logs.
type Logs struct {
	Available     bool
	Reason        string
	Lines         int
	Span          time.Duration // longest period covered by a pod
	RefreshLogged bool          // refresh causes appear at the current log level
	DebugLogged   bool
	Interval      time.Duration           // between periodic refreshes, 0 when none was logged
	HardInterval  time.Duration           // the same for periodic hard refreshes
	Apps          map[string]*AppActivity // by namespace/name
}

// AppActivity is the reconciliation activity of one Application.
type AppActivity struct {
	Count       int
	PerHour     float64
	TotalMs     float64
	ByLevel     map[int][]float64  // comparison level to durations in ms
	StepMs      map[string]float64 // total time by reconciliation step
	ManifestMs  []float64          // manifests_ms of each "GetRepoObjs stats"
	RefreshedBy map[GroupKind]int  // refreshes requested by resource type
	AutoSyncs   map[string]int     // automated syncs started, by target revision
	Periodic    Refreshes          // reconciliations that only happened because time passed
	Hard        Refreshes          // the same, for periodic hard refreshes
}

// Refreshes counts reconciliations with the same cause.
type Refreshes struct {
	Count          int
	Ms             float64
	PerHour        float64
	SecondsPerHour float64
}

// NewAppActivity returns an empty AppActivity.
func NewAppActivity() *AppActivity {
	return &AppActivity{
		ByLevel:     map[int][]float64{},
		StepMs:      map[string]float64{},
		RefreshedBy: map[GroupKind]int{},
		AutoSyncs:   map[string]int{},
	}
}
