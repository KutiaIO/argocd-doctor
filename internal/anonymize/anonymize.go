// Package anonymize replaces names in a snapshot with stable placeholders. It
// runs before the rules, so no original name can reach a report.
package anonymize

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/hmizael/argocd-doctor/internal/model"
)

type namer struct {
	prefix string
	names  map[string]string
}

func newNamer(prefix string, values map[string]bool) namer {
	keys := make([]string, 0, len(values))
	for v := range values {
		if v != "" {
			keys = append(keys, v)
		}
	}
	sort.Strings(keys)
	n := namer{prefix, map[string]string{}}
	for i, k := range keys {
		n.names[k] = fmt.Sprintf("%s-%03d", prefix, i+1)
	}
	return n
}

// get never returns an unknown value as it is.
func (n namer) get(v string) string {
	if v == "" {
		return ""
	}
	if name, ok := n.names[v]; ok {
		return name
	}
	return n.prefix + "-unknown"
}

// Snapshot changes snap in place. Resource types stay readable, because the
// suggested configuration needs them.
func Snapshot(snap *model.Snapshot) {
	set := func() map[string]bool { return map[string]bool{} }
	apps, namespaces, appSets, repos, paths, revisions := set(), set(), set(), set(), set(), set()
	clusters, resources := set(), set()

	namespaces[snap.Namespace] = true
	for _, a := range snap.Apps {
		clusters[a.Server], clusters[a.Cluster] = true, true
		apps[a.Name], namespaces[a.Namespace], appSets[a.ApplicationSet] = true, true, true
		for _, s := range a.Sources {
			repos[s.RepoURL], paths[s.Path], revisions[s.TargetRevision] = true, true, true
		}
		for _, r := range a.LastSync.Resources {
			resources[r.Name] = true
			namespaces[r.Namespace] = true
		}
	}
	for _, k := range snap.Inspection.Kinds {
		clusters[k.Server] = true
	}
	for _, r := range snap.Inspection.Resources {
		clusters[r.Server], resources[r.Ref.Name], namespaces[r.Ref.Namespace] = true, true, true
	}
	for _, s := range snap.AppSets {
		appSets[s.Name], namespaces[s.Namespace] = true, true
	}
	for key, a := range snap.Logs.Apps {
		namespace, name, _ := strings.Cut(key, "/")
		namespaces[namespace], apps[name] = true, true
		for target := range a.AutoSyncs {
			revisions[target] = true
		}
	}
	for _, g := range snap.GitRequests {
		repos[g.Repo] = true
	}
	for _, e := range snap.Events.Rates {
		clusters[e.Server] = true
	}
	for server := range snap.ClusterNames {
		clusters[server] = true
	}
	for _, s := range snap.Shards {
		for _, c := range s.Clusters {
			clusters[c] = true
		}
	}

	app, namespace, appSet := newNamer("app", apps), newNamer("namespace", namespaces), newNamer("appset", appSets)
	appPath, rev := newNamer("path", paths), newRevisionNamer(revisions)
	cluster, resource := newNamer("cluster", clusters), newNamer("resource", resources)
	repo := newRepoNamer(repos)

	snap.Context = "anonymized"
	snap.Namespace = namespace.get(snap.Namespace)
	for i := range snap.Apps {
		a := &snap.Apps[i]
		a.Name, a.Namespace, a.ApplicationSet = app.get(a.Name), namespace.get(a.Namespace), appSet.get(a.ApplicationSet)
		a.Server, a.Cluster = cluster.get(a.Server), cluster.get(a.Cluster)
		if strings.TrimSpace(a.GeneratePaths) != "" {
			a.GeneratePaths = "path"
		}
		for j := range a.Sources {
			s := &a.Sources[j]
			s.RepoURL, s.TargetRevision = repo(s.RepoURL), rev(s.TargetRevision)
			if strings.Trim(s.Path, "./") != "" {
				s.Path = appPath.get(s.Path)
			}
			if s.Chart != "" {
				s.Chart = "chart"
			}
			if s.Ref != "" {
				s.Ref = "ref"
			}
			for k, f := range s.ValueFiles {
				s.ValueFiles[k] = valueFile(f, k)
			}
		}
		for j := range a.LastSync.Resources {
			r := &a.LastSync.Resources[j]
			r.Name, r.Namespace = resource.get(r.Name), namespace.get(r.Namespace)
		}
	}
	for i := range snap.AppSets {
		s := &snap.AppSets[i]
		s.Name, s.Namespace = appSet.get(s.Name), namespace.get(s.Namespace)
	}
	logs := make(map[string]*model.AppActivity, len(snap.Logs.Apps))
	for key, a := range snap.Logs.Apps {
		ns, name, _ := strings.Cut(key, "/")
		syncs := make(map[string]int, len(a.AutoSyncs))
		for target, n := range a.AutoSyncs {
			syncs[rev(target)] += n
		}
		a.AutoSyncs = syncs
		logs[namespace.get(ns)+"/"+app.get(name)] = a
	}
	snap.Logs.Apps = logs
	for i := range snap.GitRequests {
		snap.GitRequests[i].Repo = repo(snap.GitRequests[i].Repo)
	}
	for i := range snap.Events.Rates {
		snap.Events.Rates[i].Server = cluster.get(snap.Events.Rates[i].Server)
	}
	snap.ClusterNames = nil
	for i := range snap.Shards {
		snap.Shards[i].Name = fmt.Sprintf("shard-%d", i)
		for j, c := range snap.Shards[i].Clusters {
			snap.Shards[i].Clusters[j] = cluster.get(c)
		}
	}
	capacity(&snap.Capacity)
	inspection(&snap.Inspection, func(key string) string {
		ns, name, _ := strings.Cut(key, "/")
		return namespace.get(ns) + "/" + app.get(name)
	}, cluster, resource, namespace)
	for i := range snap.Warnings {
		snap.Warnings[i].Detail = ""
	}
}

// newRepoNamer gives the HTTPS and SSH addresses of a repository the same name.
// The host stays a separate part, because rule 7 compares repositories on it.
func newRepoNamer(repos map[string]bool) func(string) string {
	normalized, hosts := map[string]bool{}, map[string]bool{}
	for r := range repos {
		normalized[model.NormalizeRepo(r)] = true
		hosts[model.RepoHost(r)] = true
	}
	n, host := newNamer("repo", normalized), newNamer("host", hosts)
	return func(r string) string {
		if r == "" {
			return ""
		}
		name := n.get(model.NormalizeRepo(r))
		if h := host.get(model.RepoHost(r)); h != "" {
			name = h + "/" + name
		}
		if strings.HasPrefix(r, "oci://") {
			return "oci://" + name
		}
		return name
	}
}

// valueFile keeps only what rule 2 looks at: where the file is relative to the
// Application.
func valueFile(f string, i int) string {
	name := fmt.Sprintf("values-%d.yaml", i+1)
	switch {
	case strings.HasPrefix(f, "$"):
		return "$ref/" + name
	case strings.Contains(f, "://"):
		return "https://anonymized/" + name
	case strings.HasPrefix(f, "/"):
		return "/" + name
	case strings.HasPrefix(path.Clean(f), "../"):
		return "../" + name
	}
	return name
}

// newRevisionNamer keeps "", HEAD and the difference between moving and pinned
// revisions, since pinned ones do not count in rule 2.
func newRevisionNamer(revisions map[string]bool) func(string) string {
	n := newNamer("revision", revisions)
	return func(r string) string {
		if r == "" || r == "HEAD" {
			return r
		}
		name := n.get(r)
		if model.PinnedRevision(r) {
			return "0.0.0-" + name
		}
		return name
	}
}
