package rules

import (
	"strings"
	"testing"

	"github.com/hmizael/argocd-doctor/internal/model"
)

func unfiltered(n int) *model.Snapshot {
	s := healthy()
	for i := range n {
		s.Apps[i].GeneratePaths = ""
	}
	return s
}

func TestMonorepoFinding(t *testing.T) {
	s := unfiltered(20)
	// The SSH address is the same repository.
	s.Apps[0].Sources[0].RepoURL = "git@git.example.com:org/mono.git"
	s.Apps[1].Sources[0].ValueFiles = []string{"values.yaml", "../../shared/v.yaml", "/env/prod.yaml", "https://example.com/v.yaml"}
	s.Apps[2].Sources[0].ValueFiles = []string{"$values/v.yaml"}
	s.Logs.Apps[s.Apps[0].Key()].ManifestMs = []float64{100, 300, 5000}
	s.GitRequests = []model.GitRequests{{Repo: "https://git.example.com/org/mono", Type: "fetch", PerHour: 12}}
	f := one(t, Monorepo{}, s)
	if f.Severity != Medium || len(f.Affected) != 20 {
		t.Errorf("severity %s, %d affected", f.Severity, len(f.Affected))
	}
	contains(t, all(f), "20 of the 20", "manifest-generate-paths", "12 fetch requests/hour", "5.0 s", "1 Application uses value files from another source")
	contains(t, strings.Join(f.Affected, "\n"), `".;../../shared/v.yaml;/env/prod.yaml"`)
}

func TestMonorepoFromApplicationSet(t *testing.T) {
	s := unfiltered(10)
	for i := range 10 {
		s.Apps[i].ApplicationSet = "teams"
	}
	f := one(t, Monorepo{}, s)
	contains(t, f.YAML, "kind: ApplicationSet", "name: teams", "template:")
}

func TestMonorepoNoProblem(t *testing.T) {
	cases := map[string]func(*model.Snapshot){
		"few Applications": func(s *model.Snapshot) { s.Apps = s.Apps[:4] },
		"one repository for each": func(s *model.Snapshot) {
			for i := range s.Apps {
				s.Apps[i].Sources[0].RepoURL += s.Apps[i].Name
			}
		},
		"same path": func(s *model.Snapshot) {
			for i := range s.Apps {
				s.Apps[i].Sources[0].Path = "chart"
			}
		},
		"repository root": func(s *model.Snapshot) {
			for i := range s.Apps {
				s.Apps[i].Sources[0].Path = "./"
			}
		},
		"pinned revisions": func(s *model.Snapshot) {
			for i := range s.Apps {
				s.Apps[i].Sources[0].TargetRevision = []string{"v1.2.3", strings.Repeat("a", 40)}[i%2]
			}
		},
		"Helm repository": func(s *model.Snapshot) {
			for i := range s.Apps {
				s.Apps[i].Sources[0].Chart = "nginx"
			}
		},
		"source hydrator": func(s *model.Snapshot) {
			for i := range s.Apps {
				s.Apps[i].Hydrated = true
			}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			s := unfiltered(20)
			change(s)
			none(t, Monorepo{}, s)
		})
	}
}

func TestMonorepoCountsMultiSourceApplicationOnce(t *testing.T) {
	s := unfiltered(20)
	for i := range s.Apps {
		s.Apps[i].Sources = append(s.Apps[i].Sources, model.Source{RepoURL: s.Apps[i].Sources[0].RepoURL, Path: "extra"})
	}
	if f := one(t, Monorepo{}, s); len(f.Affected) != 20 {
		t.Errorf("%d affected, want 20", len(f.Affected))
	}
}
