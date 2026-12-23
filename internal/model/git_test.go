package model

import "testing"

func TestRepoWithoutLogin(t *testing.T) {
	for in, want := range map[string]string{
		"https://git.example.com/org/mono.git":           "https://git.example.com/org/mono.git",
		"https://org@git.example.com/org/mono":           "https://git.example.com/org/mono",
		"https://bot:hunter2@git.example.com/org/mono":   "https://git.example.com/org/mono",
		"https://bot:100%hunter2@git.example.com/o/mono": "https://git.example.com/o/mono",
		"ssh://git@git.example.com/org/mono":             "ssh://git@git.example.com/org/mono",
		"git@git.example.com:org/mono.git":               "git@git.example.com:org/mono.git",
	} {
		if got := RepoWithoutLogin(in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

func TestVersions(t *testing.T) {
	for v, before := range map[string]bool{"v2.12.3": true, "2.13.9": true, "v2.14.0": false, "v3.0.0": false, "": false, "latest": false} {
		if got := BeforeVersion(v, 2, 14); got != before {
			t.Errorf("BeforeVersion(%q) = %v", v, got)
		}
	}
}
