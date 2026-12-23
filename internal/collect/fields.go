package collect

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

const lastApplied = "kubectl.kubernetes.io/last-applied-configuration"

// ignoredMetadata lists what Argo CD always leaves out when it compares two
// versions of a resource, and the annotation that repeats the whole resource.
var ignoredMetadata = []model.FieldPath{
	{"metadata", "resourceVersion"},
	{"metadata", "generation"},
	{"metadata", "managedFields"},
	{"metadata", "annotations", lastApplied},
}

// location is an exact place in a resource: map keys and list indexes.
type location []any

func (l location) path() model.FieldPath {
	p := make(model.FieldPath, len(l))
	for i, s := range l {
		if key, ok := s.(string); ok {
			p[i] = key
		} else {
			p[i] = model.AnyElement
		}
	}
	return p
}

func (l location) child(step any) location { return append(l[:len(l):len(l)], step) }

// changedFields compares two versions of a resource and returns the deepest
// fields that differ. A list that changed its length counts as one field.
func changedFields(before, after map[string]any) []location {
	var out []location
	walkChanges(nil, before, after, false, &out)
	return out
}

// driftedFields returns the fields of applied that have another value in live.
// Fields that only exist in live are defaults or belong to others.
func driftedFields(applied, live map[string]any) []location {
	var out []location
	walkChanges(nil, applied, live, true, &out)
	return out
}

func walkChanges(at location, a, b any, subset bool, out *[]location) {
	for _, p := range ignoredMetadata {
		if len(at) == len(p) && reflect.DeepEqual(at.path(), p) {
			return
		}
	}
	switch x := a.(type) {
	case map[string]any:
		if y, ok := b.(map[string]any); ok {
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			if !subset {
				for k := range y {
					if _, both := x[k]; !both {
						keys = append(keys, k)
					}
				}
			}
			sort.Strings(keys)
			for _, k := range keys {
				vx, inX := x[k]
				vy, inY := y[k]
				if inX && inY {
					walkChanges(at.child(k), vx, vy, subset, out)
				} else if !(subset && empty(vx)) {
					walkMissing(at.child(k), out)
				}
			}
			return
		}
	case []any:
		if y, ok := b.([]any); ok && len(x) == len(y) {
			for i := range x {
				walkChanges(at.child(i), x[i], y[i], subset, out)
			}
			return
		}
	}
	if !equalValues(a, b) {
		*out = append(*out, at)
	}
}

func walkMissing(at location, out *[]location) {
	for _, p := range ignoredMetadata {
		if reflect.DeepEqual(at.path(), p) {
			return
		}
	}
	*out = append(*out, at)
}

// empty values are dropped by the API server, so their absence is no drift.
func empty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case map[string]any:
		return len(x) == 0
	case []any:
		return len(x) == 0
	}
	return false
}

// equalValues ignores how a number was decoded.
func equalValues(a, b any) bool {
	if x, ok := toFloat(a); ok {
		y, ok := toFloat(b)
		return ok && x == y
	}
	return reflect.DeepEqual(a, b)
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// drift compares a resource with what client-side apply recorded. It returns
// nothing for resources that use server-side apply.
func drift(live *unstructured.Unstructured) []model.FieldChange {
	applied := appliedManifest(live)
	if applied == nil {
		return nil
	}
	var other, same []location
	for _, f := range driftedFields(applied, live.Object) {
		if sameAmount(applied, live.Object, f) {
			same = append(same, f)
		} else {
			other = append(other, f)
		}
	}
	out := attribute(live, other)
	// Containers share one path, so a real difference in any of them wins.
	different := map[string]bool{}
	for _, c := range out {
		different[c.Path.String()] = true
	}
	for _, c := range attribute(live, same) {
		if !different[c.Path.String()] {
			c.SameAmount = true
			out = append(out, c)
		}
	}
	return out
}

// sameAmount tells whether two versions of a resource request or limit are the
// same amount. The API server rewrites amounts, for example 1000m as 1.
func sameAmount(applied, live any, field location) bool {
	if len(field) < 3 || field[len(field)-3] != "resources" || (field[len(field)-2] != "limits" && field[len(field)-2] != "requests") {
		return false
	}
	a, okA := amount(applied, field)
	b, okB := amount(live, field)
	return okA && okB && a.Cmp(b) == 0
}

func amount(value any, field location) (resource.Quantity, bool) {
	v, ok := lookup(value, field)
	if !ok {
		return resource.Quantity{}, false
	}
	switch v.(type) {
	case string, int64, float64:
		q, err := resource.ParseQuantity(fmt.Sprint(v))
		return q, err == nil
	}
	return resource.Quantity{}, false
}

// appliedManifest returns what client-side apply recorded, or nil.
func appliedManifest(obj *unstructured.Unstructured) map[string]any {
	var out map[string]any
	if json.Unmarshal([]byte(obj.GetAnnotations()[lastApplied]), &out) != nil {
		return nil
	}
	return out
}

// has tells whether a manifest sets a field.
func has(value any, field location) bool {
	_, ok := lookup(value, field)
	return ok
}

func lookup(value any, field location) (any, bool) {
	for _, step := range field {
		switch at := step.(type) {
		case string:
			m, _ := value.(map[string]any)
			next, ok := m[at]
			if !ok {
				return nil, false
			}
			value = next
		case int:
			list, _ := value.([]any)
			if at >= len(list) {
				return nil, false
			}
			value = list[at]
		}
	}
	return value, true
}

// attribute finds who last wrote each field, and merges list elements.
func attribute(obj *unstructured.Unstructured, fields []location) []model.FieldChange {
	owners := parseOwners(obj.GetManagedFields())
	applied := appliedManifest(obj)
	var out []model.FieldChange
	seen := map[string]bool{}
	for _, f := range fields {
		c := model.FieldChange{Path: f.path(), Writer: owners.of(obj.Object, f)}
		// Argo CD writes what it applies, except in an Application, where the
		// controller also keeps its own state.
		ownState := obj.GetKind() == "Application" && strings.HasPrefix(obj.GetAPIVersion(), "argoproj.io/") && c.Writer.Manager == "argocd-application-controller"
		c.Applied = has(applied, f) || (c.Writer.ArgoCD() && !ownState && !c.Path.Within("status"))
		if key := c.Path.String() + "\x00" + c.Writer.String(); !seen[key] {
			seen[key] = true
			out = append(out, c)
		}
	}
	return out
}

type owner struct {
	writer model.Writer
	time   time.Time
	fields map[string]any
}

type owners []owner

func parseOwners(entries []metav1.ManagedFieldsEntry) owners {
	var out owners
	for _, e := range entries {
		o := owner{writer: model.Writer{Manager: e.Manager, Subresource: e.Subresource}}
		if e.FieldsV1 == nil || json.Unmarshal(e.FieldsV1.Raw, &o.fields) != nil {
			continue
		}
		if e.Time != nil {
			o.time = e.Time.Time
		}
		out = append(out, o)
	}
	return out
}

// of returns the writer that owns the field. An owner of the field itself wins
// over the owner of a map or list around it, and then the most recent one wins.
// A field that was removed has no owner, so its writer is unknown.
func (os owners) of(obj map[string]any, field location) model.Writer {
	var best owner
	bestDepth := 0
	for _, o := range os {
		depth := ownedDepth(o.fields, obj, field)
		if depth > bestDepth || (depth > 0 && depth == bestDepth && o.time.After(best.time)) {
			best, bestDepth = o, depth
		}
	}
	return best.writer
}

// ownedDepth returns how many steps of the path the owner has, up to the last
// one, or 0 when the path leaves what it owns. It follows the FieldsV1 format:
// "f:name" for a map key, and "k:{...}", "v:value" or "i:index" for a list
// element. An entry without children ends the path.
func ownedDepth(fields map[string]any, value any, field location) int {
	if len(field) == 0 {
		return 0
	}
	step := field[0]
	descend := func(entry, child any) int {
		next, ok := entry.(map[string]any)
		if !ok {
			return 0
		}
		if len(field) == 1 || len(next) == 0 {
			return 1
		}
		if depth := ownedDepth(next, child, field[1:]); depth > 0 {
			return depth + 1
		}
		return 0
	}
	if key, ok := step.(string); ok {
		m, _ := value.(map[string]any)
		return descend(fields["f:"+key], m[key])
	}
	i := step.(int)
	list, _ := value.([]any)
	if i >= len(list) {
		return 0
	}
	for name, entry := range fields {
		if matchesElement(name, list[i], i) {
			return descend(entry, list[i])
		}
	}
	return 0
}

func matchesElement(name string, element any, index int) bool {
	kind, text, _ := strings.Cut(name, ":")
	switch kind {
	case "i":
		return text == strconv.Itoa(index)
	case "v":
		var v any
		return json.Unmarshal([]byte(text), &v) == nil && equalValues(v, element)
	case "k":
		var keys map[string]any
		m, ok := element.(map[string]any)
		if !ok || json.Unmarshal([]byte(text), &keys) != nil {
			return false
		}
		for k, v := range keys {
			if !equalValues(v, m[k]) {
				return false
			}
		}
		return true
	}
	return false
}
