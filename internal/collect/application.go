package collect

import (
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

type rawSource struct {
	RepoURL        string `json:"repoURL"`
	Path           string `json:"path"`
	TargetRevision string `json:"targetRevision"`
	Chart          string `json:"chart"`
	Ref            string `json:"ref"`
	Helm           *struct {
		ValueFiles []string `json:"valueFiles"`
	} `json:"helm"`
}

type rawResource struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
	Name  string `json:"name"`

	Namespace string `json:"namespace"` // only in status.resources
}

// rawApplication lists the only fields that are read. Helm parameters and
// inline values can hold credentials, so they are left out on purpose.
type rawApplication struct {
	Spec struct {
		Destination struct {
			Server string `json:"server"`
			Name   string `json:"name"`
		} `json:"destination"`
		Source         *rawSource     `json:"source"`
		Sources        []rawSource    `json:"sources"`
		SourceHydrator map[string]any `json:"sourceHydrator"`
		SyncPolicy     *struct {
			Automated *struct {
				Enabled  *bool `json:"enabled"` // v3 only
				SelfHeal *bool `json:"selfHeal"`
			} `json:"automated"`
		} `json:"syncPolicy"`
	} `json:"spec"`
	Status struct {
		Resources      []rawResource `json:"resources"`
		OperationState *struct {
			FinishedAt string `json:"finishedAt"`
			Operation  struct {
				InitiatedBy struct {
					Automated bool `json:"automated"`
				} `json:"initiatedBy"`
				Sync *struct {
					AutoHealAttemptsCount int64         `json:"autoHealAttemptsCount"`
					Resources             []rawResource `json:"resources"`
				} `json:"sync"`
			} `json:"operation"`
		} `json:"operationState"`
	} `json:"status"`
}

func parseApplication(u unstructured.Unstructured) (model.Application, error) {
	var raw rawApplication
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &raw); err != nil {
		return model.Application{}, fmt.Errorf("%s/%s: %w", u.GetNamespace(), u.GetName(), err)
	}
	app := model.Application{
		Namespace:     u.GetNamespace(),
		Name:          u.GetName(),
		GeneratePaths: u.GetAnnotations()[annotationGeneratePaths],
		Hydrated:      raw.Spec.SourceHydrator != nil,
		Server:        raw.Spec.Destination.Server,
		Cluster:       raw.Spec.Destination.Name,
	}
	for _, o := range u.GetOwnerReferences() {
		if o.Kind == "ApplicationSet" {
			app.ApplicationSet = o.Name
		}
	}
	sources := raw.Spec.Sources
	if len(sources) == 0 && raw.Spec.Source != nil {
		sources = []rawSource{*raw.Spec.Source}
	}
	for _, s := range sources {
		src := model.Source{RepoURL: model.RepoWithoutLogin(s.RepoURL), Path: s.Path, TargetRevision: s.TargetRevision, Chart: s.Chart, Ref: s.Ref}
		if s.Helm != nil {
			src.ValueFiles = s.Helm.ValueFiles
		}
		app.Sources = append(app.Sources, src)
	}
	if p := raw.Spec.SyncPolicy; p != nil && p.Automated != nil {
		on := func(b *bool, unset bool) bool {
			if b == nil {
				return unset
			}
			return *b
		}
		app.SelfHeal = on(p.Automated.SelfHeal, false) && on(p.Automated.Enabled, true)
	}
	app.Resources = len(raw.Status.Resources)
	app.KindCounts = map[model.GroupKind]int{}
	namespaces := map[string]bool{}
	for _, r := range raw.Status.Resources {
		gk := model.GroupKind{Group: r.Group, Kind: r.Kind}
		if app.KindCounts[gk] == 0 {
			app.Managed = append(app.Managed, gk)
		}
		app.KindCounts[gk]++
		if r.Namespace != "" {
			namespaces[r.Namespace] = true
		}
	}
	app.Namespaces = len(namespaces)
	if op := raw.Status.OperationState; op != nil {
		app.LastSync.Automated = op.Operation.InitiatedBy.Automated
		app.LastSync.FinishedAt, _ = time.Parse(time.RFC3339, op.FinishedAt)
		if s := op.Operation.Sync; s != nil {
			app.LastSync.HealAttempts = int(s.AutoHealAttemptsCount)
			for _, r := range s.Resources {
				app.LastSync.Resources = append(app.LastSync.Resources, model.ResourceRef{
					GroupKind: model.GroupKind{Group: r.Group, Kind: r.Kind}, Name: r.Name, Namespace: namespaceOf(r, raw.Status.Resources),
				})
			}
		}
	}
	return app, nil
}

// namespaceOf completes a resource of a self-heal sync, which Argo CD records
// without its namespace.
func namespaceOf(r rawResource, managed []rawResource) string {
	for _, m := range managed {
		if m.Group == r.Group && m.Kind == r.Kind && m.Name == r.Name {
			return m.Namespace
		}
	}
	return ""
}
