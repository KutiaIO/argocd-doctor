package rules

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/hmizael/argocd-doctor/internal/model"
)

// Thresholds of rule 7, in seconds per request. They are heuristics: Argo CD
// documents no normal duration.
const (
	slowFetch    = 5.0
	slowLsRemote = 2.0
	slowGitHigh  = 3.0 // times the threshold
	slowGitMin   = 3   // requests, to have a meaningful mean
)

// SlowGit finds repositories where the Git server or the size of the repository
// makes Argo CD wait.
type SlowGit struct{}

func (SlowGit) ID() string   { return "7" }
func (SlowGit) Name() string { return "Slow Git" }
func (SlowGit) Description() string {
	return "Repositories where Git requests take too long, which can look like a slow repo-server, and whether the repository or the Git server is the likely cause."
}

// repoTimes has the measured Git requests of one repository.
type repoTimes struct {
	repo, host      string
	fetch, lsRemote model.GitRequests // Samples is 0 when it was not measured
}

func (r repoTimes) slowFetch() bool    { return r.fetch.MeanSeconds >= slowFetch }
func (r repoTimes) slowLsRemote() bool { return r.lsRemote.MeanSeconds >= slowLsRemote }
func (r repoTimes) slow() bool         { return r.slowFetch() || r.slowLsRemote() }

// heavy tells that only fetches are slow. An ls-remote transfers no content, so
// the server is fine and the repository has too much data.
func (r repoTimes) heavy() bool {
	return r.slowFetch() && !r.slowLsRemote() && r.lsRemote.Samples > 0
}

// score is how far the repository is above the thresholds.
func (r repoTimes) score() float64 {
	return max(r.fetch.MeanSeconds/slowFetch, r.lsRemote.MeanSeconds/slowLsRemote)
}

func gitTimes(s *model.Snapshot) []repoTimes {
	index := map[string]int{}
	var out []repoTimes
	for _, g := range s.GitRequests {
		if g.Samples < slowGitMin {
			continue
		}
		key := model.NormalizeRepo(g.Repo)
		i, ok := index[key]
		if !ok {
			i = len(out)
			index[key] = i
			out = append(out, repoTimes{repo: g.Repo, host: model.RepoHost(g.Repo)})
		}
		// The HTTPS and SSH addresses of a repository can both be in use.
		t := &out[i].fetch
		if g.Type != "fetch" {
			t = &out[i].lsRemote
		}
		if t.Samples == 0 || g.MeanSeconds > t.MeanSeconds {
			*t = g
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].score() > out[j].score() })
	return out
}

func slowRepos(s *model.Snapshot) []repoTimes {
	var out []repoTimes
	for _, r := range gitTimes(s) {
		if r.slow() {
			out = append(out, r)
		}
	}
	return out
}

func (SlowGit) Evaluate(s *model.Snapshot) Result {
	times := gitTimes(s)
	if len(times) == 0 {
		if len(s.GitRequests) > 0 {
			return skipped(fmt.Sprintf("No repository has the %d Git requests that a mean needs. Use a longer window, such as --since 24h with Prometheus.", slowGitMin))
		}
		return skipped("The metrics have no Git requests, so their duration is unknown.")
	}
	slow, fast := map[string][]repoTimes{}, map[string]int{}
	var hosts []string
	var heavy []repoTimes
	for _, r := range times {
		if !r.slow() || r.heavy() {
			fast[r.host]++
			if r.heavy() {
				heavy = append(heavy, r)
			}
			continue
		}
		if len(slow[r.host]) == 0 {
			hosts = append(hosts, r.host)
		}
		slow[r.host] = append(slow[r.host], r)
	}
	busy := false
	for _, p := range s.Capacity.RepoServers {
		busy = busy || atLimit(p.CPU)
	}
	var res Result
	res.Unchecked = unmeasured(s, times)
	if n := len(res.Unchecked); n > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("%s fewer than %d Git requests, too few to measure. Use a longer window to check.", plural(n, "repository had", "repositories had"), slowGitMin))
	}
	for _, r := range heavy {
		res.Findings = append(res.Findings, slowGitFinding(s, "", []repoTimes{r}, fast[r.host]-1, busy))
	}
	for _, host := range hosts {
		repos := slow[host]
		// When most repositories of a server are slow, their size is not the cause.
		if host != "" && len(repos) > 1 && len(repos) > fast[host] {
			res.Findings = append(res.Findings, slowGitFinding(s, host, repos, fast[host], busy))
			continue
		}
		for _, r := range repos {
			res.Findings = append(res.Findings, slowGitFinding(s, "", []repoTimes{r}, fast[host], busy))
		}
	}
	return res
}

// unmeasured returns the repositories in use that have no mean.
func unmeasured(s *model.Snapshot, times []repoTimes) []string {
	seen := map[string]bool{}
	for _, r := range times {
		seen[model.NormalizeRepo(r.repo)] = true
	}
	var out []string
	miss := func(repo string) {
		if key := model.NormalizeRepo(repo); !seen[key] {
			seen[key] = true
			out = append(out, repo)
		}
	}
	for _, g := range s.GitRequests {
		miss(g.Repo)
	}
	for _, a := range s.Apps {
		for _, src := range a.Sources {
			if src.Chart == "" && src.RepoURL != "" && !strings.HasPrefix(src.RepoURL, "oci://") {
				miss(src.RepoURL)
			}
		}
	}
	sort.Strings(out)
	return out
}

// slowGitFinding reports one repository, or a whole server when host is set.
func slowGitFinding(s *model.Snapshot, host string, repos []repoTimes, fast int, busy bool) Finding {
	worst := repos[0]
	f := Finding{
		Subject: worst.repo, Severity: Medium,
		Title:   fmt.Sprintf("Git requests to %s are slow", worst.repo),
		Measure: &Measure{worst.lsRemote.MeanSeconds, "s per ls-remote"},
	}
	if worst.slowFetch() {
		f.Measure = &Measure{worst.fetch.MeanSeconds, "s per fetch"}
	}
	if worst.score() >= slowGitHigh {
		f.Severity = High
	}
	for i, r := range repos {
		if i < maxShownFields {
			prefix := ""
			if host != "" {
				prefix = r.repo + ": "
			}
			for _, g := range []model.GitRequests{r.fetch, r.lsRemote} {
				if g.Samples > 0 {
					f.Evidence = append(f.Evidence, prefix+gitEvidence(g))
				}
			}
		}
		if host != "" {
			f.Affected = append(f.Affected, r.repo)
		}
	}
	perHour := 0.0
	for _, r := range repos {
		perHour += (r.fetch.PerHour*r.fetch.MeanSeconds + r.lsRemote.PerHour*r.lsRemote.MeanSeconds) / 60
	}
	wait := worst.lsRemote.MeanSeconds
	if worst.slowFetch() {
		wait = worst.fetch.MeanSeconds
	}
	f.Impact = fmt.Sprintf("A new commit waits about %s s for this step before Argo CD can compare it.", Number(wait))
	if perHour >= 1 {
		f.Impact += fmt.Sprintf(" The repo-server spends %s minutes/hour waiting for these requests.", Number(perHour))
	}
	limit := s.Config.LsRemoteLimit
	if worst.slowLsRemote() && limit > 0 {
		f.Evidence = append(f.Evidence, fmt.Sprintf("Only %s can run at the same time, because of reposerver.git.lsremote.parallelism.limit. The time above includes the wait for it.", plural(limit, "ls-remote", "ls-remotes")))
	}
	f.Risk = "No setting is suggested, because the cause is outside Argo CD."

	switch {
	case busy:
		f.Severity = Low
		f.Fix = "The repo-server is at its CPU limit, and that also makes Git slow, because Git runs inside it. Fix the repo-server first, with the finding of rule 6, and scan again."
		f.Risk = "See the finding of rule 6."
	case host != "":
		f.Subject, f.Title = host, fmt.Sprintf("The Git server %s is slow for %d repositories", host, len(repos))
		f.Evidence = append(f.Evidence, fmt.Sprintf("%d of the %d measured repositories on this server are slow to answer, so the size of one repository is not the cause.", len(repos), len(repos)+fast))
		f.Fix = "Check the Git server and the network between it and the cluster: latency, proxy, DNS and rate limits. To confirm, time a git ls-remote from the cluster and from another network."
	case worst.heavy():
		f.Evidence = append(f.Evidence, "The server answers ls-remote quickly, so the amount of data in the repository is the likely cause.")
		shallowClone(s, &f, worst.repo)
	case !worst.slowLsRemote() && fast > 0: // the ls-remote was not measured
		f.Evidence = append(f.Evidence, othersAreFast(fast)+" The amount of data in this one is the likely cause.")
		shallowClone(s, &f, worst.repo)
	case !worst.slowLsRemote():
		f.Fix = "Check the Git server and the network between it and the cluster first. If they are fast, the history or the large files of this repository are the likely cause."
	case limit > 0:
		f.Fix = "Raise the limit of concurrent ls-remotes, or check the Git server if it is slow without that wait."
		f.YAML = fmt.Sprintf("# argocd-cmd-params-cm. Restart the repo-server to apply it.\ndata:\n  reposerver.git.lsremote.parallelism.limit: \"%d\"\n", limit*2)
		f.Risk = "Low to medium. The Git server receives more requests at the same time, and it can have a rate limit."
	case fast > 0:
		f.Evidence = append(f.Evidence, othersAreFast(fast))
		f.Fix = "An ls-remote only lists branches and tags, so look for what is different in this repository: a very large number of branches and tags, or an address that goes through another proxy or port."
	default:
		f.Fix = "An ls-remote only lists branches and tags, so check the Git server and the network between it and the cluster: latency, proxy, DNS and rate limits. A repository with a very large number of branches and tags is also slow to list."
	}
	if !busy && f.YAML == "" {
		f.Fix += " More repo-server replicas would not make these requests faster."
	}
	return f
}

func othersAreFast(n int) string {
	return plural(n, "other repository on the same server is", "other repositories on the same server are") + " not slow to answer."
}

// shallowClone suggests to fetch less history, which Argo CD can do from v3.3.
func shallowClone(s *model.Snapshot, f *Finding, repo string) {
	if !atLeastVersion(s.ArgoVersion, 3, 3) {
		f.Fix = "Reduce what each fetch transfers: move large files out of the repository, or split it. From v3.3, Argo CD can also clone without the history, with the depth option of the repository."
		return
	}
	f.Fix = "Clone only the latest commit, with the depth option of the repository. It helps most in the first clone after a repo-server restarts. If it is already set, or if later fetches are also slow, large files that change often are the likely cause."
	f.YAML = fmt.Sprintf("# Add this key to the Secret that declares the repository in Argo CD:\n# %s\nstringData:\n  depth: \"1\"\n", repo)
	f.Risk = "Low. The Git server has to allow fetching a single commit, so try it on one repository first. argocd-doctor does not read Secrets, so it cannot tell whether this is already set."
}

func gitEvidence(g model.GitRequests) string {
	period := "in the measured period"
	if g.SinceStart {
		period = "since the repo-server pods started"
	}
	article := "A"
	if g.Type != "fetch" {
		article = "An"
	}
	return fmt.Sprintf("%s %s takes %s s on average, over %s %s.", article, g.Type, Number(g.MeanSeconds), plural(g.Samples, "request", "requests"), period)
}

// atLeastVersion compares a version such as v3.6.7. An unknown one is not.
func atLeastVersion(version string, major, minor int) bool {
	parts := strings.SplitN(strings.TrimPrefix(version, "v"), ".", 3)
	if len(parts) < 2 {
		return false
	}
	a, err1 := strconv.Atoi(parts[0])
	b, err2 := strconv.Atoi(parts[1])
	return err1 == nil && err2 == nil && (a > major || a == major && b >= minor)
}
