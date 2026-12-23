package rules

import (
	"strings"
	"testing"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

func git(repo, kind string, mean float64) model.GitRequests {
	return model.GitRequests{Repo: repo, Type: kind, PerHour: 60, MeanSeconds: mean, Samples: 60}
}

const slowRepo = "https://git.example.com/org/slow.git"

func TestSlowFetchOfOneRepository(t *testing.T) {
	s := healthy()
	s.ArgoVersion = "v3.6.7"
	s.GitRequests = append(s.GitRequests, git(slowRepo, "fetch", 9), git(slowRepo, "ls-remote", 0.2))
	f := one(t, SlowGit{}, s)
	contains(t, all(f), slowRepo, "9 s on average", "amount of data", `depth: "1"`, "does not read Secrets", "9.2 minutes/hour")
	if f.Subject != slowRepo || f.Severity != Medium || f.Measure.Value != 9 {
		t.Errorf("got %+v", f)
	}

	s.ArgoVersion = "v2.14.21" // no shallow clone
	f = one(t, SlowGit{}, s)
	contains(t, f.Fix, "From v3.3", "More repo-server replicas would not")
	if f.YAML != "" {
		t.Errorf("suggested an option that does not exist: %s", f.YAML)
	}
}

func TestSlowFetchWithoutLsRemote(t *testing.T) {
	s := healthy()
	s.ArgoVersion = "v3.6.7"
	s.GitRequests = append(s.GitRequests, git(slowRepo, "fetch", 9))
	contains(t, all(one(t, SlowGit{}, s)), "1 other repository on the same server is not slow", "depth")
	s.GitRequests = []model.GitRequests{git(slowRepo, "fetch", 9)}
	contains(t, one(t, SlowGit{}, s).Fix, "Git server and the network", "first")
}

func TestSlowGitServer(t *testing.T) {
	s := healthy()
	s.GitRequests = append(s.GitRequests,
		git(slowRepo, "ls-remote", 7), git("git@git.example.com:org/b.git", "ls-remote", 3), git("https://other.example.com/c.git", "ls-remote", 0.1))
	f := one(t, SlowGit{}, s)
	contains(t, all(f), "2 of the 3 measured", "size of one repository is not the cause")
	if f.Subject != "git.example.com" || len(f.Affected) != 2 || f.Severity != High {
		t.Errorf("got %+v", f)
	}
}

func TestSlowLsRemoteWithLimit(t *testing.T) {
	s := healthy()
	s.GitRequests = append(s.GitRequests, git(slowRepo, "ls-remote", 3))
	contains(t, one(t, SlowGit{}, s).Fix, "branches and tags")
	s.Config.LsRemoteLimit = 2
	contains(t, all(one(t, SlowGit{}, s)), "includes the wait", `lsremote.parallelism.limit: "4"`)
}

func TestBusyRepoServerIsNotSlowGit(t *testing.T) {
	s := healthy()
	s.GitRequests = append(s.GitRequests, git(slowRepo, "fetch", 9))
	s.Capacity.RepoServers[0].CPU = model.CPU{Used: 0.95, Limit: 1}
	f := one(t, SlowGit{}, s)
	contains(t, f.Fix, "rule 6")
	if f.Severity != Low || strings.Contains(f.Fix, "replicas") {
		t.Errorf("got %+v", f)
	}
	contains(t, one(t, CapacityLimit{}, s).Fix, "Add repo-server replicas")
}

func TestSlowGitExplainsPendingRequests(t *testing.T) {
	s := healthy()
	s.Capacity.RepoServers[0].Pending = 9
	contains(t, one(t, CapacityLimit{}, s).YAML, "replicas: 2")
	s.GitRequests = append(s.GitRequests, git(slowRepo, "fetch", 9))
	f := one(t, CapacityLimit{}, s)
	contains(t, f.Fix, "rule 7 first")
	if f.YAML != "" {
		t.Errorf("suggested more replicas: %s", f.YAML)
	}
}

func TestSlowGitNeedsSamples(t *testing.T) {
	s := healthy()
	few := git(slowRepo, "fetch", 30)
	few.Samples = 2
	s.GitRequests = append(s.GitRequests, few)
	s.Apps[0].Sources[0].RepoURL = "https://git.example.com/org/idle.git"
	s.Apps[1].Sources[0] = model.Source{RepoURL: "https://charts.example.com", Chart: "x"}
	res := none(t, SlowGit{}, s)
	if len(res.Notes) != 1 || strings.Join(res.Unchecked, " ") != "https://git.example.com/org/idle.git "+slowRepo {
		t.Errorf("unchecked %v, notes %v", res.Unchecked, res.Notes)
	}
	s.GitRequests = []model.GitRequests{few}
	wantSkipped(t, SlowGit{}, s, "3 Git requests")
	s.GitRequests = nil
	wantSkipped(t, SlowGit{}, s, "no Git requests")
}

func TestAtLeastVersion(t *testing.T) {
	for v, want := range map[string]bool{"v3.3.0": true, "v3.10.1": true, "v4.0.0": true, "v3.2.9": false, "v2.14.21": false, "": false, "latest": false} {
		if got := model.AtLeastVersion(v, 3, 3); got != want {
			t.Errorf("%q: got %v", v, got)
		}
	}
}

func TestHeavyRepositoryIsNotTheServer(t *testing.T) {
	s := healthy()
	s.GitRequests = append(s.GitRequests,
		git(slowRepo, "fetch", 12), git(slowRepo, "ls-remote", 0.1), git("https://git.example.com/org/lag.git", "fetch", 6), git("https://git.example.com/org/lag.git", "ls-remote", 6))
	res := evaluate(t, SlowGit{}, s)
	if len(res.Findings) != 2 {
		t.Fatalf("got %+v", res.Findings)
	}
	contains(t, all(res.Findings[0]), "lag.git", "2 other repositories on the same server are not slow", "branches and tags")
	contains(t, all(res.Findings[1]), slowRepo, "amount of data")
}

func TestSlowGitExplainsTheQueue(t *testing.T) {
	s := healthy()
	s.Capacity.Controllers[0].Reconcile.Busy = 20
	contains(t, one(t, CapacityLimit{}, s).Fix, "Give the controller more processors")
	s.GitRequests = append(s.GitRequests, git(slowRepo, "fetch", 9))
	contains(t, one(t, CapacityLimit{}, s).Fix, "rule 7 first")
}
