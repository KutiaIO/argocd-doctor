package model

import (
	"regexp"
	"strings"
	"time"
)

// InCluster is how Argo CD writes the address of the cluster where it runs.
const InCluster = "https://kubernetes.default.svc"

// AnyElement stands for every element of a list in a FieldPath.
const AnyElement = "[]"

// FieldPath locates a field of a resource. It never carries the field's value.
type FieldPath []string

var jqIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// String returns a jq path, such as .status.conditions[]?.lastProbeTime. The
// question mark keeps the expression valid when a resource lacks the list.
func (p FieldPath) String() string {
	var b strings.Builder
	for i, s := range p {
		switch {
		case s == AnyElement:
			b.WriteString("[]?")
		case jqIdentifier.MatchString(s):
			b.WriteString("." + s)
		default:
			if i == 0 {
				b.WriteString(".")
			}
			b.WriteString(`["` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"]`)
		}
	}
	return b.String()
}

// Pointer returns a JSON pointer. It fails for list elements, because a JSON
// pointer cannot stand for all of them.
func (p FieldPath) Pointer() (string, bool) {
	var b strings.Builder
	for _, s := range p {
		if s == AnyElement {
			return "", false
		}
		b.WriteString("/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(s))
	}
	return b.String(), true
}

// Within tells whether p is the field prefix, or inside it.
func (p FieldPath) Within(prefix ...string) bool {
	if len(p) < len(prefix) {
		return false
	}
	for i, s := range prefix {
		if p[i] != s {
			return false
		}
	}
	return true
}

// Writer is a program that changed a field, as recorded by the API server in
// metadata.managedFields. Programs choose their own name.
type Writer struct {
	Manager     string
	Subresource string
}

// ArgoCD tells whether the writer is the application controller.
func (w Writer) ArgoCD() bool {
	return w.Manager == "argocd-controller" || w.Manager == "argocd-application-controller"
}

func (w Writer) String() string {
	switch {
	case w.Manager == "":
		return "an unknown program"
	case w.Subresource != "":
		return w.Manager + " (through the " + w.Subresource + " subresource)"
	}
	return w.Manager
}

// FieldChange is a field that changed, and who changed it.
type FieldChange struct {
	Path    FieldPath
	Writer  Writer
	Applied bool // the field is in the manifest that was last applied

	// SameAmount is true when a drifted CPU or memory amount is equal to the
	// applied one and only written in another form, such as 1 for 1000m.
	SameAmount bool
}

// Inspection is what was seen by watching resources for a while. It holds the
// names of fields and never their values.
type Inspection struct {
	Requested bool
	Duration  time.Duration
	Kinds     []KindInspection     // for rule 1
	Resources []ResourceInspection // for rule 4
}

// KindInspection is the activity of one resource type in one cluster.
type KindInspection struct {
	Server    string
	GroupKind GroupKind
	Reason    string // why it could not be watched

	Updates  int // updates that could be compared with the previous version
	Objects  int // resources behind those updates
	Created  int
	Deleted  int
	Patterns []UpdatePattern
}

// UpdatePattern groups the updates that changed the same fields. No fields
// means that only metadata Argo CD always ignores has changed.
type UpdatePattern struct {
	Fields []FieldChange
	Count  int
}

// ResourceInspection is what happened to one resource that self-heal corrects.
type ResourceInspection struct {
	App     string // namespace/name
	Server  string
	Ref     ResourceRef
	Reason  string        // why it could not be inspected
	Drifted []FieldChange // fields that differ from what Argo CD last applied
	Changes []FieldChange // fields that changed while watching, each once
}

// KindTarget asks to watch a resource type.
type KindTarget struct {
	Server    string
	GroupKind GroupKind
}

// ResourceTarget asks to watch one resource.
type ResourceTarget struct {
	App    string
	Server string
	Ref    ResourceRef
}

// InspectPlan is what the rules want to know more about.
type InspectPlan struct {
	Kinds     []KindTarget
	Resources []ResourceTarget
}
