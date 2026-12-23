package rules

import (
	"strings"
	"testing"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

func noisy(gk model.GroupKind, rate float64) *model.Snapshot {
	s := healthy()
	s.Events.Rates = append(s.Events.Rates, model.EventRate{Server: server, GroupKind: gk, PerMinute: rate})
	return s
}

func TestNoisyUnmanagedTypeIsExcluded(t *testing.T) {
	s := noisy(widget, 700)
	s.ClusterNames = map[string]string{server: "prod"}
	f := one(t, NoisyResource{}, s)
	if f.Severity != High {
		t.Errorf("severity = %s", f.Severity)
	}
	contains(t, all(f), "resource.exclusions", `"Widget"`, `"example.com"`, server, "prod", "98%")
}

func TestNoisyManagedTypeIsNeverExcluded(t *testing.T) {
	s := noisy(widget, 700)
	s.Apps[3].Managed = append(s.Apps[3].Managed, widget)
	s.Logs.Apps[s.Apps[3].Key()].RefreshedBy[widget] = 90
	f := one(t, NoisyResource{}, s)
	contains(t, all(f), "must not be excluded", "ignoreResourceUpdates.example.com_Widget", "90 refreshes", "1 Application")
	if strings.Contains(f.YAML, "resource.exclusions") {
		t.Error("suggests excluding a type that an Application manages")
	}
}

func TestNoisyManagedTypeAlreadyIgnored(t *testing.T) {
	res := none(t, NoisyResource{}, noisy(deployment, 700))
	contains(t, strings.Join(res.Notes, "\n"), "already ignored")
}

func TestNoisyFixFollowsConfiguration(t *testing.T) {
	manage := func(s *model.Snapshot) { s.Logs.RefreshLogged = false }
	cases := []struct {
		name   string
		gk     model.GroupKind
		config func(*model.Config)
		want   string
	}{
		{"ignoring is off", deployment, func(c *model.Config) { c.IgnoreUpdatesEnabled = false }, "resource.ignoreResourceUpdatesEnabled"},
		{"status is not ignored, as in v2", deployment, func(c *model.Config) { c.IgnoreAllStatus = false }, "ignoreResourceUpdates.all"},
		{"rule exists", deployment, func(c *model.Config) { c.IgnoreRules[deployment] = true }, "already exists"},
		{"pods belong to workloads", model.GroupKind{Kind: "Pod"}, func(*model.Config) {}, "argocd.argoproj.io/ignore-resource-updates"},
		{"replica sets belong to workloads", model.GroupKind{Group: "apps", Kind: "ReplicaSet"}, func(*model.Config) {}, "argocd.argoproj.io/ignore-resource-updates"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := noisy(c.gk, 700)
			manage(s)
			c.config(&s.Config)
			f := one(t, NoisyResource{}, s)
			contains(t, all(f), c.want)
			if strings.Contains(f.YAML, "resource.exclusions") {
				t.Error("suggests an exclusion")
			}
		})
	}
}

func TestNoisyThresholds(t *testing.T) {
	none(t, NoisyResource{}, noisy(widget, 29)) // high share, low rate

	s := noisy(widget, 200) // low share
	s.Events.Rates = append(s.Events.Rates, model.EventRate{Server: server, GroupKind: model.GroupKind{Kind: "Endpoints"}, PerMinute: 5000, Excluded: true})
	one(t, NoisyResource{}, s) // excluded events do not count in the total

	s = noisy(widget, 250)
	for _, kind := range []string{"A", "B", "C", "D", "E"} {
		s.Events.Rates = append(s.Events.Rates, model.EventRate{Server: server, GroupKind: model.GroupKind{Group: "x", Kind: kind}, PerMinute: 250})
	}
	none(t, NoisyResource{}, s)
}

func TestNoisyJoinsClusters(t *testing.T) {
	s := noisy(widget, 100)
	s.Events.Rates = append(s.Events.Rates, model.EventRate{Server: "https://b", GroupKind: widget, PerMinute: 100})
	f := one(t, NoisyResource{}, s)
	if f.Severity != Medium {
		t.Errorf("severity = %s, want medium for the sum of both clusters", f.Severity)
	}
	contains(t, f.YAML, server, "https://b")
}

func TestNoisyWithoutMetrics(t *testing.T) {
	s := healthy()
	s.Events = model.Events{Reason: "no metrics"}
	wantSkipped(t, NoisyResource{}, s, "no metrics")
}

func TestNoisyBeforeIgnoringWasTheDefault(t *testing.T) {
	old := func(gk model.GroupKind) *model.Snapshot {
		s := noisy(gk, 50)
		s.ArgoVersion, s.Logs.RefreshLogged = "v2.12.3", false
		s.Config.IgnoreUpdatesEnabled, s.Config.IgnoreAllStatus = false, false
		return s
	}
	f := one(t, NoisyResource{}, old(deployment))
	contains(t, f.YAML, `resource.ignoreResourceUpdatesEnabled: "true"`, "ignoreResourceUpdates.all", "/status")
	if strings.Contains(f.YAML, "argoproj.io_Application") {
		t.Errorf("has a rule for another type:\n%s", f.YAML)
	}

	// The annotation for resources that workloads create came in v2.13.
	f = one(t, NoisyResource{}, old(model.GroupKind{Kind: "Pod"}))
	contains(t, f.Fix, "from v2.13 on")
	if f.YAML != "" {
		t.Errorf("suggests:\n%s", f.YAML)
	}
}

func TestNoisyApplications(t *testing.T) {
	s := noisy(application, 50)
	s.Apps[0].Managed = append(s.Apps[0].Managed, application)
	s.Logs.RefreshLogged, s.Config.IgnoreAllStatus = false, false
	f := one(t, NoisyResource{}, s)
	contains(t, f.YAML, "ignoreResourceUpdates.argoproj.io_Application", "'.operation'")
	if strings.Contains(all(f), "rule 4") {
		t.Error("blames a self-heal conflict that does not exist")
	}

	s.Logs.Apps["argocd/app-02"].AutoSyncs = map[string]int{"rev-a": 181}
	contains(t, all(one(t, NoisyResource{}, s)), "rule 4 found 180 repeated syncs/hour in 1 Application", "First fix what rule 4 reports")
}
