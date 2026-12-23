package rules

import (
	"fmt"
	"sort"
	"strings"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

const (
	maxInspectedKinds     = 10
	maxInspectedResources = 30
	maxShownFields        = 5
	minFieldShare         = 0.05 // rarer fields are not worth ignoring
)

// InspectPlan chooses what --inspect watches: the noisy types of rule 1, and
// the resources that the self-heal conflicts of rule 4 keep correcting.
func InspectPlan(s *model.Snapshot) model.InspectPlan {
	var plan model.InspectPlan
	if s.Events.Available {
		for _, k := range noisyKinds(s) {
			for _, server := range k.servers {
				if len(plan.Kinds) < maxInspectedKinds {
					plan.Kinds = append(plan.Kinds, model.KindTarget{Server: server, GroupKind: k.gk})
				}
			}
		}
	}
	haveLogs := reconcileUnavailable(s) == ""
	for _, app := range s.Apps {
		if !app.SelfHeal || !app.LastSync.Automated {
			continue
		}
		if _, conflict := healFinding(s, app, haveLogs); !conflict {
			continue
		}
		for _, ref := range app.LastSync.Resources {
			if len(plan.Resources) < maxInspectedResources {
				plan.Resources = append(plan.Resources, model.ResourceTarget{App: app.Key(), Server: destination(s, app), Ref: ref})
			}
		}
	}
	return plan
}

// destination returns the address of the cluster, or its name when the address
// is not known.
func destination(s *model.Snapshot, app model.Application) string {
	switch {
	case app.Server != "":
		return app.Server
	case app.Cluster == "in-cluster":
		return model.InCluster
	}
	for server, name := range s.ClusterNames {
		if name == app.Cluster {
			return server
		}
	}
	return app.Cluster
}

// observation is what --inspect saw of a noisy type, over all clusters.
type observation struct {
	evidence       []string
	notes          []string
	fields         []model.FieldPath // worth ignoring, the most frequent first
	covered        float64           // share of the updates that only change those fields or ignored ones
	outsideStatus  bool              // some of the fields are not in status
	applied        bool              // some fields are in the applied manifest, so they are not in fields
	alreadyIgnored bool              // every update only changed what Argo CD ignores
}

func (o observation) coverage() string {
	if len(o.fields) == 0 {
		return ""
	}
	return fmt.Sprintf(" With this YAML, Argo CD would ignore %.0f%% of the updates that were seen.", o.covered*100)
}

func (o observation) risk() string {
	if !o.outsideStatus {
		return ""
	}
	return " Some of these fields are outside status, so check that you do not need Argo CD to notice changes in them."
}

func observe(s *model.Snapshot, k *noisyKind) observation {
	var o observation
	if !s.Inspection.Requested {
		return o
	}
	ignored := func(p model.FieldPath) bool {
		return s.Config.IgnoreUpdatesEnabled && s.Config.IgnoreAllStatus && p.Within("status")
	}
	var patterns []model.UpdatePattern
	updates, inspected := 0, 0
	for _, i := range s.Inspection.Kinds {
		if i.GroupKind != k.gk {
			continue
		}
		inspected++
		where := fmt.Sprintf("cluster %s", clusterName(s, i.Server))
		if i.Reason != "" {
			o.notes = append(o.notes, fmt.Sprintf("%s was not inspected in %s. %s", k.gk, where, i.Reason))
			continue
		}
		text := fmt.Sprintf("Watching it for %s in %s showed %s", duration(s.Inspection.Duration), where, plural(i.Updates, "update", "updates"))
		if i.Updates > 0 {
			text += " of " + plural(i.Objects, "resource", "resources")
		}
		if i.Created+i.Deleted > 0 {
			text += fmt.Sprintf(", %d created and %d deleted. Ignoring updates does not help with those", i.Created, i.Deleted)
		}
		o.evidence = append(o.evidence, text+".")
		updates += i.Updates
		patterns = append(patterns, i.Patterns...)
	}
	if inspected < len(k.servers) {
		o.notes = append(o.notes, fmt.Sprintf("%s was not inspected in every cluster, because only %d types are watched in one scan.", k.gk, maxInspectedKinds))
	}
	if updates == 0 {
		return o
	}

	type field struct {
		path    model.FieldPath
		count   int
		applied bool
		writers map[string]int
	}
	byPath := map[string]*field{}
	onlyMetadata := 0
	for _, p := range patterns {
		if len(p.Fields) == 0 {
			onlyMetadata += p.Count
		}
		counted := map[string]bool{}
		for _, c := range p.Fields {
			id := c.Path.String()
			f := byPath[id]
			if f == nil {
				f = &field{path: c.Path, writers: map[string]int{}}
				byPath[id] = f
			}
			f.writers[c.Writer.String()] += p.Count
			f.applied = f.applied || c.Applied
			if !counted[id] {
				counted[id] = true
				f.count += p.Count
			}
		}
	}
	fields := make([]*field, 0, len(byPath))
	for _, f := range byPath {
		fields = append(fields, f)
	}
	sort.Slice(fields, func(i, j int) bool {
		if fields[i].count != fields[j].count {
			return fields[i].count > fields[j].count
		}
		return fields[i].path.String() < fields[j].path.String()
	})
	percent := func(n int) float64 { return float64(n) / float64(updates) * 100 }
	if onlyMetadata > 0 {
		o.evidence = append(o.evidence, fmt.Sprintf("%.0f%% of the updates changed no field that Argo CD compares.", percent(onlyMetadata)))
	}
	chosen := map[string]bool{}
	for i, f := range fields {
		if i < maxShownFields {
			text := fmt.Sprintf("The field %s changed in %.0f%% of the updates. Written by %s.", f.path, percent(f.count), mostFrequent(f.writers))
			if f.applied {
				text += " It is part of an applied manifest, so it should not be ignored."
			}
			o.evidence = append(o.evidence, text)
		} else if i == maxShownFields {
			o.evidence = append(o.evidence, fmt.Sprintf("%s changed less often.", plural(len(fields)-i, "other field", "other fields")))
		}
		if ignored(f.path) {
			continue
		}
		if f.applied {
			o.applied = true
		} else if percent(f.count) >= minFieldShare*100 {
			chosen[f.path.String()] = true
			o.fields = append(o.fields, f.path)
			o.outsideStatus = o.outsideStatus || !f.path.Within("status")
		}
	}
	covered, already := 0, 0
	for _, p := range patterns {
		all, before := true, true
		for _, c := range p.Fields {
			before = before && ignored(c.Path)
			all = all && (ignored(c.Path) || chosen[c.Path.String()])
		}
		if all {
			covered += p.Count
		}
		if before {
			already += p.Count
		}
	}
	o.covered = float64(covered) / float64(updates)
	o.alreadyIgnored = already == updates
	return o
}

func mostFrequent(counts map[string]int) string {
	names := make([]string, 0, len(counts))
	for n := range counts {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if counts[names[i]] != counts[names[j]] {
			return counts[names[i]] > counts[names[j]]
		}
		return names[i] < names[j]
	})
	if len(names) > 3 {
		names = append(names[:3:3], "others")
	}
	return strings.Join(names, ", ")
}

type ignoredResource struct {
	kind   model.GroupKind
	fields []model.FieldPath
}

func ignoreDifferencesYAML(resources []ignoredResource) string {
	var b strings.Builder
	for _, r := range resources {
		fmt.Fprintf(&b, "    - group: %q\n      kind: %s\n%s", r.kind.Group, r.kind.Kind, indent(6, ignoredFields(r.fields)))
	}
	return b.String()
}

// conflict is what --inspect found about the resources of one Application.
type conflict struct {
	evidence  []string
	ignored   []ignoredResource
	scaled    bool              // the only conflict is over the number of replicas
	rewritten bool              // the only differences are amounts written in another form
	drifted   []ignoredResource // fields that differ although no other program wrote them
}

func fieldList(paths []model.FieldPath) string {
	shown := make([]string, 0, maxShownFields)
	for _, p := range paths[:min(len(paths), maxShownFields)] {
		shown = append(shown, p.String())
	}
	text := strings.Join(shown, ", ")
	if n := len(paths) - len(shown); n > 0 {
		text += " and " + plural(n, "other field", "other fields")
	}
	return text
}

// conflicts looks for fields that Argo CD sets and another program changes.
func conflicts(s *model.Snapshot, app string) conflict {
	var out conflict
	byKind := map[model.GroupKind]int{}
	added := map[string]bool{}
	others := false
	for _, r := range s.Inspection.Resources {
		if r.App != app {
			continue
		}
		name := r.Ref.GroupKind.String() + " " + r.Ref.Name
		if r.Reason != "" {
			out.evidence = append(out.evidence, fmt.Sprintf("%s was not inspected. %s", name, r.Reason))
			continue
		}
		// Argo CD sets a field when it is in what it last applied, or when it was
		// seen writing it.
		argo, writers := map[string]bool{}, map[string]map[string]int{}
		paths := map[string]model.FieldPath{}
		scale := map[string]bool{}
		note := func(c model.FieldChange) {
			id := c.Path.String()
			if writers[id] == nil {
				writers[id] = map[string]int{}
			}
			paths[id] = c.Path
			writers[id][c.Writer.String()]++
			scale[id] = scale[id] || c.Writer.Subresource == "scale"
		}
		var ownDrift, sameAmount []model.FieldPath
		for _, c := range r.Drifted {
			if c.SameAmount {
				sameAmount = append(sameAmount, c.Path)
				continue
			}
			argo[c.Path.String()] = true
			if c.Writer.ArgoCD() {
				ownDrift = append(ownDrift, c.Path)
			} else {
				note(c)
			}
		}
		for _, c := range r.Changes {
			if c.Writer.ArgoCD() {
				argo[c.Path.String()] = true
			} else {
				note(c)
			}
		}
		ids := make([]string, 0, len(writers))
		for id := range writers {
			if argo[id] {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		switch {
		case len(ids) > 0:
		case len(ownDrift) > 0:
			out.drifted = append(out.drifted, ignoredResource{r.Ref.GroupKind, ownDrift})
			out.evidence = append(out.evidence, fmt.Sprintf("%s differs from what Argo CD applied in %s, but no other program wrote the difference. "+
				"An admission webhook that changes the request of Argo CD can cause this, and so can a list in Git that repeats a name.", name, fieldList(ownDrift)))
		case len(sameAmount) > 0:
			out.rewritten = true
		default:
			out.evidence = append(out.evidence, fmt.Sprintf("No program changed a field that Argo CD sets in %s during the %s of inspection.", name, duration(s.Inspection.Duration)))
		}
		if len(sameAmount) > 0 {
			out.evidence = append(out.evidence, fmt.Sprintf("%s has the same amount that Argo CD applied, written in another form, in %s. "+
				"Argo CD sees both as equal in the types of Kubernetes, unless the manifest also has a field that this version of Argo CD does not know, such as one from a newer Kubernetes. Then it compares the text.", name, fieldList(sameAmount)))
		}
		for i, id := range ids {
			if i < maxShownFields {
				out.evidence = append(out.evidence, fmt.Sprintf("In %s, Argo CD sets the field %s, and it is also written by %s.", name, id, mostFrequent(writers[id])))
			} else if i == maxShownFields {
				out.evidence = append(out.evidence, fmt.Sprintf("%s has %s in conflict.", name, plural(len(ids)-i, "other field", "other fields")))
			}
			if id == ".spec.replicas" && scale[id] {
				out.scaled = true
			} else {
				others = true
			}
			if key := r.Ref.GroupKind.String() + id; !added[key] {
				added[key] = true
				at, ok := byKind[r.Ref.GroupKind]
				if !ok {
					at = len(out.ignored)
					byKind[r.Ref.GroupKind] = at
					out.ignored = append(out.ignored, ignoredResource{kind: r.Ref.GroupKind})
				}
				out.ignored[at].fields = append(out.ignored[at].fields, paths[id])
			}
		}
	}
	out.scaled = out.scaled && !others
	return out
}
