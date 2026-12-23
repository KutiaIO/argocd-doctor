package anonymize

import (
	"strings"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

// freeKeys are maps whose keys are chosen by people. The other parts of a field
// path come from the schema of the type, and stay readable like the type itself.
var freeKeys = map[string]bool{
	"annotations": true, "labels": true, "matchLabels": true, "nodeSelector": true, "selector": true,
	"data": true, "binaryData": true, "stringData": true,
}

// knownManagers are programs of Kubernetes and Argo CD, which reveal nothing.
var knownManagers = map[string]bool{
	"kube-controller-manager": true, "kube-scheduler": true, "kube-apiserver": true, "kubelet": true,
	"cloud-controller-manager": true, "cluster-autoscaler": true, "vpa-recommender": true, "vpa-updater": true,
	"kubectl": true, "kubectl-client-side-apply": true, "kubectl-edit": true, "kubectl-patch": true, "kubectl-replace": true,
	"kubectl-create": true, "kubectl-annotate": true, "kubectl-label": true, "kubectl-rollout": true, "kubectl-set": true,
	"helm": true, "argocd-controller": true, "argocd-application-controller": true, "argocd-server": true,
	"argocd-applicationset-controller": true, "argocd-image-updater": true,
}

func inspection(in *model.Inspection, app func(string) string, cluster, resource, namespace namer) {
	keys, managers := map[string]bool{}, map[string]bool{}
	each := func(use func(*model.FieldChange)) {
		for i := range in.Kinds {
			for j := range in.Kinds[i].Patterns {
				fields := in.Kinds[i].Patterns[j].Fields
				for k := range fields {
					use(&fields[k])
				}
			}
		}
		for i := range in.Resources {
			for _, list := range [][]model.FieldChange{in.Resources[i].Drifted, in.Resources[i].Changes} {
				for k := range list {
					use(&list[k])
				}
			}
		}
	}
	each(func(c *model.FieldChange) {
		for i := range c.Path {
			if private(c.Path, i) {
				keys[c.Path[i]] = true
			}
		}
		managers[c.Writer.Manager] = true
	})
	key, manager := newNamer("key", keys), newNamer("program", managers)
	each(func(c *model.FieldChange) {
		path := make(model.FieldPath, len(c.Path))
		for i, s := range c.Path {
			path[i] = s
			if private(c.Path, i) {
				path[i] = key.get(s)
			}
		}
		c.Path = path
		if !knownManagers[c.Writer.Manager] {
			c.Writer.Manager = manager.get(c.Writer.Manager)
		}
	})
	for i := range in.Kinds {
		in.Kinds[i].Server = cluster.get(in.Kinds[i].Server)
	}
	for i := range in.Resources {
		r := &in.Resources[i]
		r.App, r.Server = app(r.App), cluster.get(r.Server)
		r.Ref.Name, r.Ref.Namespace = resource.get(r.Ref.Name), namespace.get(r.Ref.Namespace)
	}
}

// private tells whether a part of a path is a key that a person chose. Keys that
// are not plain identifiers, such as example.com/owner, never come from a schema.
func private(p model.FieldPath, i int) bool {
	if p[i] == model.AnyElement {
		return false
	}
	return (i > 0 && freeKeys[p[i-1]]) || strings.ContainsAny(p[i], "./-_ ")
}
