package rules

import (
	"strings"
	"testing"
	"time"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

var (
	argoCD   = model.Writer{Manager: "argocd-controller"}
	operator = model.Writer{Manager: "acme-operator"}
	scaler   = model.Writer{Manager: "kube-controller-manager", Subresource: "scale"}
)

func change(w model.Writer, path ...string) model.FieldChange {
	return model.FieldChange{Path: path, Writer: w}
}

// watched is a noisy managed type, with what --inspect saw of it.
func watched(gk model.GroupKind, patterns ...model.UpdatePattern) *model.Snapshot {
	s := noisy(gk, 700)
	s.Logs.RefreshLogged = false
	i := model.KindInspection{Server: server, GroupKind: gk, Objects: 2, Patterns: patterns}
	for _, p := range patterns {
		i.Updates += p.Count
	}
	s.Inspection = model.Inspection{Requested: true, Duration: time.Minute, Kinds: []model.KindInspection{i}}
	return s
}

func TestInspectionFillsTheNoisyField(t *testing.T) {
	f := one(t, NoisyResource{}, watched(deployment,
		model.UpdatePattern{Count: 90, Fields: []model.FieldChange{change(operator, "metadata", "annotations", "acme.io/tick"), change(operator, "status", "x")}},
		model.UpdatePattern{Count: 8, Fields: []model.FieldChange{change(operator, "spec", "list", model.AnyElement, "at")}},
		model.UpdatePattern{Count: 2, Fields: []model.FieldChange{change(operator, "spec", "rare")}}))
	contains(t, all(f), "100 updates of 2 resources", `.metadata.annotations["acme.io/tick"] changed in 90%`, "Written by acme-operator",
		"- /metadata/annotations/acme.io~1tick", "jqPathExpressions", ".spec.list[]?.at", "ignore 98% of the updates", "outside status")
	if strings.Contains(f.YAML, "rare") || strings.Contains(f.YAML, "/status") || strings.Contains(f.YAML, "REPLACE") {
		t.Errorf("ignores too much:\n%s", f.YAML)
	}
}

func TestInspectionDoesNotIgnoreAppliedFields(t *testing.T) {
	c := change(operator, "data", "v")
	c.Applied = true
	f := one(t, NoisyResource{}, watched(configMap, model.UpdatePattern{Count: 50, Fields: []model.FieldChange{c}}))
	contains(t, all(f), "should not be ignored", "part of applied manifests")
	if f.YAML != "" {
		t.Errorf("suggests:\n%s", f.YAML)
	}
}

func TestInspectionWhenStatusIsAlreadyIgnored(t *testing.T) {
	status := model.UpdatePattern{Count: 50, Fields: []model.FieldChange{change(operator, "status", "n")}}
	f := one(t, NoisyResource{}, watched(deployment, status, model.UpdatePattern{Count: 50}))
	contains(t, all(f), "nothing left to ignore", "50% of the updates changed no field")
	if f.YAML != "" {
		t.Errorf("suggests:\n%s", f.YAML)
	}

	// Pods are not tracked, so the rule needs the annotation to take effect.
	f = one(t, NoisyResource{}, watched(model.GroupKind{Kind: "Pod"}, status))
	contains(t, f.YAML, "ignore-resource-updates")
	if strings.Contains(f.YAML, "customizations") {
		t.Errorf("repeats a rule that exists:\n%s", f.YAML)
	}

	s := watched(deployment, status)
	s.Config.IgnoreAllStatus = false
	contains(t, one(t, NoisyResource{}, s).YAML, "ignoreResourceUpdates.all")
}

func TestInspectionWithoutUpdates(t *testing.T) {
	s := watched(deployment)
	s.Inspection.Kinds[0].Created, s.Inspection.Kinds[0].Deleted = 40, 40
	contains(t, all(one(t, NoisyResource{}, s)), "0 updates, 40 created and 40 deleted", "does not help", "/REPLACE/WITH/FIELD")

	s.Inspection.Kinds[0].Reason = "This user has no permission."
	res := evaluate(t, NoisyResource{}, s)
	contains(t, strings.Join(res.Notes, "\n"), "was not inspected", "no permission")
}

// disputed is a self-heal conflict, with what --inspect saw of the resource.
func disputed(gk model.GroupKind, drifted, changes []model.FieldChange) *model.Snapshot {
	ref := model.ResourceRef{GroupKind: gk, Name: "web"}
	s := healing(20, ref)
	s.Inspection = model.Inspection{Requested: true, Duration: time.Minute, Resources: []model.ResourceInspection{
		{App: "argocd/app-02", Server: server, Ref: ref, Drifted: drifted, Changes: changes},
		{App: "argocd/other", Server: server, Ref: ref, Drifted: []model.FieldChange{change(operator, "data", "other")}},
	}}
	return s
}

func TestInspectionNamesTheConflict(t *testing.T) {
	drifted := one(t, SelfHealConflict{}, disputed(configMap, []model.FieldChange{change(operator, "data", "v")}, nil))
	contains(t, all(drifted), "In ConfigMap web, Argo CD sets the field .data.v, and it is also written by acme-operator", "- /data/v")

	seen := one(t, SelfHealConflict{}, disputed(configMap, nil, []model.FieldChange{
		change(argoCD, "data", "v"), change(operator, "data", "v"), change(operator, "data", "unrelated")}))
	contains(t, all(seen), ".data.v, and it is also written by acme-operator")
	for _, f := range []Finding{drifted, seen} {
		if strings.Contains(all(f), "unrelated") || strings.Contains(all(f), "other\n") || strings.Contains(f.YAML, "REPLACE") {
			t.Errorf("got:\n%s", all(f))
		}
	}
}

func TestInspectionProvesTheAutoscaler(t *testing.T) {
	s := disputed(deployment, []model.FieldChange{change(scaler, "spec", "replicas")}, nil)
	f := one(t, SelfHealConflict{}, s)
	contains(t, all(f), "remove spec.replicas", "through the scale subresource", "- /spec/replicas")
	if strings.Contains(all(f), "likely cause") {
		t.Error("still calls it a guess")
	}
}

func TestInspectionWithoutAnotherWriter(t *testing.T) {
	f := one(t, SelfHealConflict{}, disputed(configMap, nil, []model.FieldChange{change(operator, "data", "unrelated")}))
	contains(t, all(f), "No program changed a field that Argo CD sets", "/REPLACE/WITH/FIELD")

	f = one(t, SelfHealConflict{}, disputed(configMap, []model.FieldChange{change(argoCD, "data", "v")}, nil))
	contains(t, all(f), "applied in .data.v, but no other program wrote the difference", "webhook", "- /data/v", "Keep only the fields")
	if strings.Contains(all(f), "REPLACE") || strings.Contains(all(f), "--inspect") {
		t.Errorf("asks for what was already done:\n%s", all(f))
	}

	s := disputed(configMap, nil, nil)
	s.Inspection.Resources[0].Reason = "The resource does not exist any more."
	contains(t, all(one(t, SelfHealConflict{}, s)), "was not inspected")
}

func TestInspectPlan(t *testing.T) {
	if p := InspectPlan(healthy()); len(p.Kinds)+len(p.Resources) != 0 {
		t.Errorf("a healthy installation needs no inspection: %+v", p)
	}
	s := healing(20, model.ResourceRef{GroupKind: configMap, Namespace: "demo", Name: "settings"})
	s.Events.Rates = append(s.Events.Rates, model.EventRate{Server: "https://b", GroupKind: widget, PerMinute: 700})
	s.Apps[2].Cluster = "in-cluster"
	p := InspectPlan(s)
	if len(p.Kinds) != 1 || p.Kinds[0].Server != "https://b" || p.Kinds[0].GroupKind != widget {
		t.Errorf("kinds: %+v", p.Kinds)
	}
	if len(p.Resources) != 1 || p.Resources[0].Server != model.InCluster || p.Resources[0].Ref.Namespace != "demo" || p.Resources[0].App != "argocd/app-02" {
		t.Errorf("resources: %+v", p.Resources)
	}
	s.Apps[2].Cluster, s.ClusterNames = "prod", map[string]string{"https://p": "prod"}
	if got := InspectPlan(s).Resources[0].Server; got != "https://p" {
		t.Errorf("server = %s", got)
	}
}

func TestInspectionWithTheSameAmount(t *testing.T) {
	same := change(argoCD, "spec", "template", "spec", "containers", model.AnyElement, "resources", "limits", "cpu")
	same.SameAmount = true
	f := one(t, SelfHealConflict{}, disputed(deployment, []model.FieldChange{same}, nil))
	contains(t, all(f), "same amount", ".resources.limits.cpu", "with quotes, instead of 1000m or of the number 1", "does not know")
	if f.YAML != "" {
		t.Errorf("suggests to ignore an amount that did not change:\n%s", f.YAML)
	}

	// A real difference is still the one to act on.
	f = one(t, SelfHealConflict{}, disputed(deployment, []model.FieldChange{change(argoCD, "spec", "paused"), same}, nil))
	contains(t, all(f), "applied in .spec.paused, but", "same amount", "- /spec/paused")
	if strings.Contains(f.YAML, "cpu") {
		t.Errorf("got:\n%s", f.YAML)
	}
}
