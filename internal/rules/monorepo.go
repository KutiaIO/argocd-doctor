package rules

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

// Thresholds of rule 2, in Applications without the annotation per repository.
const (
	monorepoMinApps    = 5
	monorepoMediumApps = 20
	monorepoHighApps   = 100
)

// Monorepo finds repositories shared by Applications that do not say which
// paths they depend on.
type Monorepo struct{}

func (Monorepo) ID() string   { return "2" }
func (Monorepo) Name() string { return "Monorepo without path filter" }
func (Monorepo) Description() string {
	return "Applications that share a repository and regenerate manifests on every commit, for lack of the manifest-generate-paths annotation."
}

type repoGroup struct {
	repo      string
	paths     map[string]bool
	apps      map[string]bool
	missing   []missingPath
	revisions map[string]bool
}

type missingPath struct {
	app      model.Application
	path     string
	suggest  string
	external bool // value files from another source
}

func (Monorepo) Evaluate(s *model.Snapshot) Result {
	groups := map[string]*repoGroup{}
	hydrated := 0
	for _, app := range s.Apps {
		if app.Hydrated {
			hydrated++ // Argo CD already filters the synced path of hydrated Applications
			continue
		}
		for _, src := range app.Sources {
			if !gitSource(src) || model.PinnedRevision(src.TargetRevision) {
				continue
			}
			key := model.NormalizeRepo(src.RepoURL)
			g := groups[key]
			if g == nil {
				g = &repoGroup{repo: src.RepoURL, paths: map[string]bool{}, apps: map[string]bool{}, revisions: map[string]bool{}}
				groups[key] = g
			}
			p := cleanPath(src.Path)
			g.paths[p] = true
			alreadyMissing := len(g.missing) > 0 && g.missing[len(g.missing)-1].app.Key() == app.Key()
			g.apps[app.Key()] = true
			g.revisions[revision(src)] = true
			// At the repository root every commit is relevant, so a filter has no effect.
			if strings.TrimSpace(app.GeneratePaths) == "" && p != "." && !alreadyMissing {
				suggest, external := suggestPaths(src)
				g.missing = append(g.missing, missingPath{app, p, suggest, external})
			}
		}
	}

	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var res Result
	for _, key := range keys {
		if g := groups[key]; len(g.missing) >= monorepoMinApps && len(g.paths) > 1 {
			res.Findings = append(res.Findings, monorepoFinding(s, key, g))
		}
	}
	if hydrated > 0 {
		res.Notes = append(res.Notes, plural(hydrated, "Application uses", "Applications use")+" the source hydrator and did not need this check.")
	}
	return res
}

func monorepoFinding(s *model.Snapshot, key string, g *repoGroup) Finding {
	n := len(g.missing)
	f := Finding{
		Subject:  g.repo,
		Measure:  &Measure{float64(n), "Applications without a path filter"},
		Severity: Low,
		Title:    fmt.Sprintf("%d Applications in %s have no path filter", n, g.repo),
		Evidence: []string{fmt.Sprintf("%d of the %d Applications in this repository lack a manifest-generate-paths annotation. They use %s and %s.",
			n, len(g.apps), plural(len(g.paths), "path", "different paths"), plural(len(g.revisions), "revision", "revisions"))},
		Impact: fmt.Sprintf("Estimate: one commit makes Argo CD regenerate the manifests of up to %d Applications, even if it touches only one of them.", n),
	}
	switch {
	case n >= monorepoHighApps:
		f.Severity = High
	case n >= monorepoMediumApps:
		f.Severity = Medium
	}

	var manifestMs []float64
	fromSet := map[string]int{}
	external := 0
	for _, m := range g.missing {
		if a := s.Logs.Apps[m.app.Key()]; a != nil {
			manifestMs = append(manifestMs, a.ManifestMs...)
		}
		if m.app.ApplicationSet != "" {
			fromSet[m.app.Namespace+"/"+m.app.ApplicationSet]++
		}
		if m.external {
			external++
		}
		f.Affected = append(f.Affected, fmt.Sprintf("%s (path %s, suggested value %q)", m.app.Key(), m.path, m.suggest))
	}
	sort.Strings(f.Affected)
	if len(manifestMs) > 0 {
		f.Evidence = append(f.Evidence, fmt.Sprintf("Their manifest step took a median of %s and up to %s in the logs. This includes cached results.",
			millis(Median(manifestMs)), millis(maximum(manifestMs))))
	}
	for _, r := range s.GitRequests {
		if model.NormalizeRepo(r.Repo) == key && r.PerHour > 0 {
			f.Evidence = append(f.Evidence, fmt.Sprintf("The repo-server makes %s %s requests/hour to this repository.", Number(r.PerHour), r.Type))
		}
	}

	example := g.missing[0]
	f.Fix = "Add the annotation, with every path that the manifests depend on. \".\" means the path of the Application itself."
	if set := largest(fromSet); set != "" {
		namespace, name, _ := strings.Cut(set, "/")
		for _, m := range g.missing {
			if m.app.ApplicationSet == name && m.app.Namespace == namespace {
				example = m
				break
			}
		}
		f.Evidence = append(f.Evidence, fmt.Sprintf("%s created by an ApplicationSet, so the annotation goes in its template.",
			plural(sum(fromSet), "of them is", "of them are")))
		f.YAML = fmt.Sprintf(`apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata:
  name: %s
  namespace: %s
spec:
  template:
    metadata:
      annotations:
        argocd.argoproj.io/manifest-generate-paths: %q
`, name, namespace, example.suggest)
	} else {
		f.YAML = fmt.Sprintf(`# Example for one Application. The list of affected Applications has the value for each.
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: %s
  namespace: %s
  annotations:
    argocd.argoproj.io/manifest-generate-paths: %q
`, example.app.Name, example.app.Namespace, example.suggest)
	}
	f.Risk = "Medium. If a path is missing from the list, Argo CD keeps old manifests after a commit to it. " +
		"The suggested values include Helm value files, but not Kustomize bases or local charts outside the path of the Application. Check those first."
	if external > 0 {
		f.Risk += fmt.Sprintf(" %s value files from another source, which the suggestion does not cover.", plural(external, "Application uses", "Applications use"))
	}
	return f
}

func maximum(v []float64) float64 {
	m := 0.0
	for _, x := range v {
		m = max(m, x)
	}
	return m
}

func sum(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

func largest(m map[string]int) string {
	best := ""
	for k, v := range m {
		if best == "" || v > m[best] || (v == m[best] && k < best) {
			best = k
		}
	}
	return best
}

func gitSource(s model.Source) bool {
	return s.Chart == "" && s.Ref == "" && s.RepoURL != "" && !strings.HasPrefix(s.RepoURL, "oci://")
}

func revision(s model.Source) string {
	if s.TargetRevision == "" {
		return "HEAD"
	}
	return s.TargetRevision
}

func cleanPath(p string) string { return path.Clean(strings.TrimPrefix(p, "/")) }

// suggestPaths covers the path of the source and the Helm value files outside
// it. external is true when a value file comes from another source.
func suggestPaths(s model.Source) (value string, external bool) {
	out := []string{"."}
	for _, f := range s.ValueFiles {
		switch {
		case strings.HasPrefix(f, "$"):
			external = true
		case strings.Contains(f, "://"):
		case strings.HasPrefix(f, "/"):
			out = append(out, f)
		case strings.HasPrefix(path.Clean(f), "../"):
			out = append(out, path.Clean(f))
		}
	}
	return strings.Join(out, ";"), external
}
