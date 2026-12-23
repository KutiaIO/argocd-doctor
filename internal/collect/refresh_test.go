package collect

import (
	"context"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

const heavyRepo = "git://172.18.0.1:9419/heavy.git"

func TestGitDurationInRealMetrics(t *testing.T) {
	for version, mean := range map[string]float64{"v2.14.21": 12.03, "v3.6.7": 9.73} {
		t.Run(version, func(t *testing.T) {
			at := time.Now()
			after := parseMetricsFile(t, "git-repo-server-"+version+".metrics", at)
			key := gitKey{heavyRepo, "fetch"}

			// Few requests in the window: the mean since the start says more.
			before := *after
			before.at = at.Add(-time.Minute)
			r := newMetricsResult()
			r.addRepoServer("repo-0", &before, after)
			got := find(t, r.gitRequests(), key)
			if math.Abs(got.MeanSeconds-mean) > 0.01 || !got.SinceStart || got.Samples < 12 || got.PerHour != 0 {
				t.Errorf("since the start: %+v", got)
			}

			// Enough requests: only the window counts.
			before.gitTime = map[gitKey]waitTotals{key: {after.gitTime[key].seconds - 12, after.gitTime[key].count - 6}}
			r = newMetricsResult()
			r.addRepoServer("repo-0", &before, after)
			if got = find(t, r.gitRequests(), key); math.Abs(got.MeanSeconds-2) > 0.01 || got.SinceStart || got.Samples != 6 {
				t.Errorf("in the window: %+v", got)
			}
		})
	}
}

func find(t *testing.T, requests []model.GitRequests, key gitKey) model.GitRequests {
	t.Helper()
	for _, g := range requests {
		if g.Repo == key.repo && g.Type == key.kind {
			return g
		}
	}
	t.Fatalf("%v is not in %+v", key, requests)
	return model.GitRequests{}
}

func TestPrometheusGitDuration(t *testing.T) {
	r, err := fakePrometheus(t, 1).collect(context.Background(), []string{"c-0", "c-1"}, []string{"r.0", "r-silent"})
	if err != nil {
		t.Fatal(err)
	}
	if got := find(t, r.gitRequests(), gitKey{"r", "fetch"}); got.MeanSeconds != 6 || got.Samples != 10 || got.SinceStart {
		t.Errorf("got %+v", got)
	}
}

func TestPeriodicRefreshesInRealLogs(t *testing.T) {
	want := map[string]map[string]int{ // Application to periodic and total
		"v2.14.21": {"argocd/app1": 1, "argocd/heavy": 1},
		"v3.6.7":   {"argocd/app1": 2, "argocd/heavy": 1},
	}
	for version, apps := range want {
		t.Run(version, func(t *testing.T) {
			f, err := os.Open("testdata/refresh-" + version + ".log")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			p, err := parseLog(f)
			if err != nil {
				t.Fatal(err)
			}
			logs := mergeLogs([]*podLog{p}, p.first.Add(time.Hour))
			if logs.Interval != 10*time.Second || logs.HardInterval != 0 {
				t.Errorf("interval %v, hard %v", logs.Interval, logs.HardInterval)
			}
			for key, n := range apps {
				a := logs.Apps[key]
				if a.Count != 2 || a.Periodic.Count != n || a.Periodic.PerHour != float64(n) || a.Periodic.Ms <= 0 || a.Periodic.Ms > a.TotalMs ||
					math.Abs(a.Periodic.SecondsPerHour-a.Periodic.Ms/1000) > 1e-9 {
					t.Errorf("%s: %+v", key, a)
				}
			}
		})
	}
}

func TestRefreshCauses(t *testing.T) {
	line := func(msg string) string {
		return `2026-12-23T01:00:00Z {"application":"a","app-namespace":"argocd","comparison-level":2,"time_ms":100,"msg":"` + msg + `"}` + "\n"
	}
	expired := func(kind, at, expiry string) string {
		return line("Refreshing app status (comparison expired, requesting " + kind + "refresh. reconciledAt: " + at + ", expiry: " + expiry + "), level (2)")
	}
	const at = "2026-12-23 00:58:00 +0000 UTC"
	done := line(msgReconciled)
	p, err := parseLog(strings.NewReader(
		expired("", "never", "2m0s") + done + // a new Application
			expired("", at, "3m0s") + done +
			expired("", at, "2m0s") + done + // the interval changed
			expired("hard ", at, "1h0m0s") + done +
			line("Refreshing app status (normal refresh requested), level (3)") + done +
			expired("", at, "2m0s") + line("Refreshing app status (spec.source differs), level (3)") + done + // the last cause counts
			done)) // the log starts after its cause
	if err != nil {
		t.Fatal(err)
	}
	a := p.apps["argocd/a"]
	if a.Count != 7 || a.Periodic.Count != 2 || a.Hard.Count != 1 || a.Hard.Ms != 100 || p.interval != 2*time.Minute || p.hardTime != time.Hour {
		t.Errorf("got %+v, interval %v, hard %v", a, p.interval, p.hardTime)
	}
}

func TestLsRemoteLimitIsKept(t *testing.T) {
	cfg, _ := parseConfig(nil, filterKeys(map[string]string{"reposerver.git.lsremote.parallelism.limit": "4"}), "")
	if cfg.LsRemoteLimit != 4 {
		t.Errorf("got %d", cfg.LsRemoteLimit)
	}
}
