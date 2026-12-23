package rules

import (
	"fmt"
	"sort"

	"github.com/hmizael/argocd-doctor/internal/model"
)

// Thresholds of rule 5.
const (
	shardRatio       = 1.5  // busiest shard compared with the mean
	shardHighLoad    = 60.0 // seconds of reconciliation per minute
	shardMinLoad     = 5.0  // below this, an imbalance does not matter
	shardMinApps     = 20
	defaultAlgorithm = "legacy"
)

// ShardImbalance finds controller shards that do much more work than the others.
type ShardImbalance struct{}

func (ShardImbalance) ID() string   { return "5" }
func (ShardImbalance) Name() string { return "Unbalanced shards" }
func (ShardImbalance) Description() string {
	return "Application controller shards that do much more work than the others, or none."
}

func (ShardImbalance) Evaluate(s *model.Snapshot) Result {
	if s.Controllers < 2 {
		return Result{Notes: []string{"The application controller has a single pod, so there is no sharding to check."}}
	}
	if len(s.Shards) == 0 {
		return skipped(s.ShardsReason)
	}
	shards := append([]model.Shard(nil), s.Shards...)
	sort.Slice(shards, func(i, j int) bool { return shards[i].Name < shards[j].Name })

	var totalLoad float64
	var totalApps, idle int
	clusters := map[string]bool{}
	var evidence []string
	busiest, biggest := shards[0], shards[0]
	for _, sh := range shards {
		totalLoad += sh.ReconcileSeconds
		totalApps += sh.Apps
		if sh.Apps == 0 {
			idle++
		}
		for _, c := range sh.Clusters {
			clusters[c] = true
		}
		if sh.ReconcileSeconds > busiest.ReconcileSeconds {
			busiest = sh
		}
		if sh.Apps > biggest.Apps {
			biggest = sh
		}
		evidence = append(evidence, fmt.Sprintf("%s: %s, %s, %s s of reconciliation/min, %s events/min, %.0f cached resources.",
			sh.Name, plural(sh.Apps, "Application", "Applications"), plural(len(sh.Clusters), "cluster", "clusters"),
			Number(sh.ReconcileSeconds), Number(sh.EventsPerMinute), sh.Objects))
	}
	n := float64(len(shards))
	loadRatio, appRatio := 0.0, 0.0
	if totalLoad > 0 {
		loadRatio = busiest.ReconcileSeconds / (totalLoad / n)
	}
	if totalApps > 0 {
		appRatio = float64(biggest.Apps) / (float64(totalApps) / n)
	}
	byLoad := loadRatio >= shardRatio && busiest.ReconcileSeconds >= shardMinLoad
	byApps := appRatio >= shardRatio && totalApps >= shardMinApps
	if !byLoad && !byApps {
		return Result{}
	}

	hot, f := busiest, Finding{Subject: "controller shards", Severity: Medium, Evidence: evidence}
	if byLoad {
		f.Measure = &Measure{loadRatio, "times the average work"}
		f.Title = fmt.Sprintf("%s does %sx the average work of a shard", hot.Name, Number(loadRatio))
		f.Impact = fmt.Sprintf("%.0f%% of the reconciliation time falls on this shard, so its Applications wait while others have room.", 100*hot.ReconcileSeconds/totalLoad)
		if hot.ReconcileSeconds >= shardHighLoad {
			f.Severity = High
		}
	} else {
		hot = biggest
		f.Measure = &Measure{appRatio, "times the average number of Applications"}
		f.Severity = Low
		f.Title = fmt.Sprintf("%s has %sx the average number of Applications", hot.Name, Number(appRatio))
		f.Impact = "The measured load does not show a bottleneck now. It can appear when many Applications change at once."
	}

	algorithm := s.Config.ShardingAlgorithm
	if algorithm == "" {
		algorithm = defaultAlgorithm
	}
	f.Evidence = append(f.Evidence, fmt.Sprintf("Sharding algorithm: %s. %s in %d shards, %d without Applications.",
		algorithm, plural(len(clusters), "cluster", "clusters"), len(shards), idle))
	switch {
	case len(hot.Clusters) <= 1:
		f.Fix = "Argo CD assigns whole clusters to shards, and this shard has only one, so its work cannot be divided. " +
			"More replicas or another algorithm would not help. Reduce the work of this cluster, for example with the findings of the other rules, or raise the CPU and processors of the controller."
		f.Risk = "No setting is suggested, because sharding cannot fix this case."
		if idle > 0 {
			f.Fix += fmt.Sprintf(" %s no Applications and could be removed.", plural(idle, "shard has", "shards have"))
		}
	case algorithm == defaultAlgorithm:
		f.Fix = "The legacy algorithm assigns clusters by ID and ignores their size. Consistent hashing takes the number of Applications of each cluster into account."
		f.YAML = "# argocd-cmd-params-cm. Restart the application controller to apply it.\ndata:\n  controller.sharding.algorithm: consistent-hashing\n"
		f.Risk = "Medium. Argo CD documents this algorithm as experimental. Clusters move between shards, and each one that moves rebuilds its cache, so apply it at a quiet time."
	default:
		f.Fix = "Assign the heaviest clusters by hand, with the shard field of each cluster Secret. This tool does not read Secrets, so it cannot tell whether some are already assigned."
		f.Risk = "Medium. Clusters that move rebuild their cache, and assigned clusters no longer move when shards change."
	}
	return Result{Findings: []Finding{f}}
}
