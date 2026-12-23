package model

import (
	"net/url"
	"regexp"
	"strings"
)

var (
	commitSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	exactTag  = regexp.MustCompile(`^v?\d+\.\d+\.\d+([-+][\w.+-]+)?$`)
)

// PinnedRevision reports whether a target revision stays the same when someone
// commits: a full commit SHA, or a tag that is an exact version.
func PinnedRevision(revision string) bool {
	return commitSHA.MatchString(revision) || exactTag.MatchString(revision)
}

// NormalizeRepo makes the HTTPS and SSH addresses of a repository equal.
func NormalizeRepo(repo string) string {
	r := strings.ToLower(strings.TrimSpace(repo))
	if !strings.Contains(r, "://") {
		if host, p, ok := strings.Cut(r, ":"); ok {
			r = "ssh://" + host + "/" + p
		}
	}
	if u, err := url.Parse(r); err == nil && u.Host != "" {
		r = u.Hostname() + "/" + strings.Trim(u.Path, "/")
	}
	return strings.TrimSuffix(strings.TrimSuffix(r, "/"), ".git")
}

// RepoHost returns the host of a repository address, or "" without one.
func RepoHost(repo string) string {
	host, _, ok := strings.Cut(NormalizeRepo(repo), "/")
	if !ok {
		return ""
	}
	return host
}
