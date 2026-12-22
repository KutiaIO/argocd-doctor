package rules

import (
	"testing"

	"github.com/hmizael/argocd-doctor/internal/model"
)

func sharded(algorithm string, shards ...model.Shard) *model.Snapshot {
	s := healthy()
	s.Controllers, s.Shards, s.Config.ShardingAlgorithm = len(shards), shards, algorithm
	return s
}

func TestShardImbalance(t *testing.T) {
	hot := model.Shard{Name: "controller-0", Apps: 90, Clusters: []string{"a", "b", "c"}, ReconcileSeconds: 90}
	cold := model.Shard{Name: "controller-1", Apps: 10, Clusters: []string{"d"}, ReconcileSeconds: 10}

	f := one(t, ShardImbalance{}, sharded("", hot, cold))
	if f.Severity != High {
		t.Errorf("severity = %s", f.Severity)
	}
	contains(t, all(f), "controller-0 does 1.8x", "90%", "consistent-hashing", "legacy", "experimental")

	f = one(t, ShardImbalance{}, sharded("round-robin", hot, cold))
	contains(t, all(f), "does not read Secrets")
	if f.YAML != "" {
		t.Error("suggests an algorithm when another one was chosen on purpose")
	}
}

func TestShardWithOneClusterCannotBeDivided(t *testing.T) {
	f := one(t, ShardImbalance{}, sharded("",
		model.Shard{Name: "controller-0", Apps: 90, Clusters: []string{"a"}, ReconcileSeconds: 50},
		model.Shard{Name: "controller-1"}))
	contains(t, all(f), "cannot be divided", "1 shard has no Applications")
	if f.YAML != "" {
		t.Error("suggests YAML that would not help")
	}
}

func TestShardsUnevenApplicationsWithoutLoad(t *testing.T) {
	f := one(t, ShardImbalance{}, sharded("",
		model.Shard{Name: "controller-0", Apps: 90, Clusters: []string{"a", "b"}, ReconcileSeconds: 1},
		model.Shard{Name: "controller-1", Apps: 5, Clusters: []string{"c"}, ReconcileSeconds: 1}))
	if f.Severity != Low {
		t.Errorf("severity = %s", f.Severity)
	}
}

func TestShardsNoProblem(t *testing.T) {
	t.Run("small difference", func(t *testing.T) {
		none(t, ShardImbalance{}, sharded("",
			model.Shard{Name: "a", Apps: 60, ReconcileSeconds: 60}, model.Shard{Name: "b", Apps: 45, ReconcileSeconds: 45}))
	})
	t.Run("uneven but tiny", func(t *testing.T) {
		none(t, ShardImbalance{}, sharded("", model.Shard{Name: "a", Apps: 6, ReconcileSeconds: 1}, model.Shard{Name: "b"}))
	})
	t.Run("one pod", func(t *testing.T) {
		contains(t, none(t, ShardImbalance{}, sharded("", model.Shard{Name: "a", Apps: 500, ReconcileSeconds: 300})).Notes[0], "single pod")
	})
}

func TestShardsWithoutMetrics(t *testing.T) {
	s := healthy()
	s.Shards, s.ShardsReason = nil, "1 of 2 pods answered"
	wantSkipped(t, ShardImbalance{}, s, "1 of 2")
}
