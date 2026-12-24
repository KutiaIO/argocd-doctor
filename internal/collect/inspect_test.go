package collect

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

func object(t *testing.T, doc string) *unstructured.Unstructured {
	t.Helper()
	data, err := yaml.YAMLToJSON([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{}
	if err := json.Unmarshal(data, &u.Object); err != nil {
		t.Fatal(err)
	}
	return u
}

func describe(changes []model.FieldChange) string {
	var out []string
	for _, c := range changes {
		text := c.Path.String() + " by " + c.Writer.String()
		if c.Applied {
			text += " applied"
		}
		out = append(out, text)
	}
	return strings.Join(out, "; ")
}

func TestChangedFields(t *testing.T) {
	before := object(t, `
metadata: {name: a, resourceVersion: "1", generation: 1, managedFields: [], annotations: {example.com/tick: "1", kubectl.kubernetes.io/last-applied-configuration: x}}
spec: {replicas: 1, same: 1}
status: {conditions: [{type: Ready, at: 1}, {type: Synced, at: 1}], list: [1], old: 1}
`)
	after := object(t, `
metadata: {name: a, resourceVersion: "2", generation: 2, annotations: {example.com/tick: "2", kubectl.kubernetes.io/last-applied-configuration: y}}
spec: {replicas: 2, same: 1.0}
status: {conditions: [{type: Ready, at: 2}, {type: Synced, at: 2}], list: [1, 2], new: {a: 1}}
`)
	want := `.metadata.annotations["example.com/tick"] by an unknown program; .spec.replicas by an unknown program; ` +
		`.status.conditions[]?.at by an unknown program; .status.list by an unknown program; .status.new by an unknown program; .status.old by an unknown program`
	if got := describe(attribute(after, changedFields(before.Object, after.Object))); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if got := changedFields(before.Object, before.Object); len(got) != 0 {
		t.Errorf("equal versions differ in %v", got)
	}
}

// fight is a real ConfigMap, right after another program changed it back. Argo
// CD still owns the map "data", but not the key in it.
const fight = `
apiVersion: v1
kind: ConfigMap
data: {v: operator}
metadata:
  name: fight
  namespace: demo
  resourceVersion: "1"
  annotations:
    kubectl.kubernetes.io/last-applied-configuration: |
      {"apiVersion":"v1","data":{"v":"git"},"kind":"ConfigMap","metadata":{"annotations":{},"name":"fight","namespace":"demo"}}
  managedFields:
  - manager: argocd-controller
    operation: Update
    time: "2026-12-23T01:17:18Z"
    fieldsV1: {"f:data": {}, "f:metadata": {"f:annotations": {".": {}}}}
  - manager: curl
    operation: Update
    time: "2026-12-23T01:17:12Z"
    fieldsV1: {"f:data": {"f:v": {}}}
`

func TestDriftNamesTheOtherWriter(t *testing.T) {
	if got := describe(drift(object(t, fight))); got != ".data.v by curl applied" {
		t.Errorf("got %q", got)
	}
	healthy := strings.Replace(fight, "{v: operator}", "{v: git}", 1)
	if got := describe(drift(object(t, healthy))); got != "" {
		t.Errorf("a resource equal to the applied manifest drifted: %q", got)
	}
	if got := drift(object(t, "{metadata: {name: server-side}, data: {v: x}}")); got != nil {
		t.Errorf("got %v without an applied manifest", got)
	}
}

func TestScaleSubresourceWithoutTime(t *testing.T) {
	u := object(t, `
metadata:
  annotations: {kubectl.kubernetes.io/last-applied-configuration: '{"spec":{"replicas":1,"template":{"containers":[{"name":"a","image":"x"}]}}}'}
  managedFields:
  - {manager: kube-controller-manager, subresource: scale, operation: Update, fieldsV1: {"f:spec": {"f:replicas": {}}}}
  - {manager: argocd-controller, operation: Update, time: "2026-01-01T00:00:00Z", fieldsV1: {"f:spec": {"f:template": {"f:containers": {'k:{"name":"a"}': {"f:name": {}}}}}}}
  - {manager: webhook, operation: Update, time: "2026-01-01T00:00:00Z", fieldsV1: {"f:spec": {"f:template": {"f:containers": {'k:{"name":"a"}': {"f:image": {}}}}}}}
spec: {replicas: 2, template: {containers: [{name: a, image: y, added: default}]}}
`)
	want := ".spec.replicas by kube-controller-manager (through the scale subresource) applied; .spec.template.containers[]?.image by webhook applied"
	if got := describe(drift(u)); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func inspector(t *testing.T, objects ...*unstructured.Unstructured) (*collector, *cluster, *fake.FakeDynamicClient) {
	t.Helper()
	gvk := schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Version: "v1"}})
	mapper.Add(gvk, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "Secret"}, meta.RESTScopeNamespace)
	var list []runtime.Object
	for _, o := range objects {
		list = append(list, o)
	}
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{{Version: "v1", Resource: "configmaps"}: "ConfigMapList"}, list...)
	return &collector{opts: Options{Inspect: 300 * time.Millisecond}}, &cluster{client: client, mapper: mapper}, client
}

// update waits for the watch to start, and then stores new versions.
func update(t *testing.T, client *fake.FakeDynamicClient, objects ...*unstructured.Unstructured) {
	go func() {
		time.Sleep(100 * time.Millisecond)
		for _, o := range objects {
			gvr := schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
			if _, err := client.Resource(gvr).Namespace("demo").Update(context.Background(), o, metav1.UpdateOptions{}); err != nil {
				t.Error(err)
			}
		}
	}()
}

func TestInspectResource(t *testing.T) {
	before := object(t, strings.Replace(fight, "{v: operator}", "{v: git}", 1))
	c, cl, client := inspector(t, before)
	update(t, client, object(t, fight))
	target := model.ResourceTarget{App: "argocd/fight", Ref: model.ResourceRef{GroupKind: model.GroupKind{Kind: "ConfigMap"}, Namespace: "demo", Name: "fight"}}
	got := c.inspectResource(context.Background(), cl, target)
	if got.Reason != "" || describe(got.Drifted) != ".data.v by curl applied" || describe(got.Changes) != ".data.v by curl applied" {
		t.Errorf("got %+v", got)
	}

	target.Ref.Name = "gone"
	if got := c.inspectResource(context.Background(), cl, target); !strings.Contains(got.Reason, "does not exist") {
		t.Errorf("reason = %q", got.Reason)
	}
}

func TestInspectKind(t *testing.T) {
	version := func(name, n string) *unstructured.Unstructured {
		return object(t, `{apiVersion: v1, kind: ConfigMap, metadata: {name: `+name+`, namespace: demo, resourceVersion: "`+n+`"}, data: {tick: "`+n+`"}}`)
	}
	same := version("a", "3")
	same.SetResourceVersion("4")
	c, cl, client := inspector(t, version("a", "1"), version("b", "1"))
	update(t, client, version("a", "2"), version("b", "2"), version("a", "3"), same)
	got := c.inspectKind(context.Background(), cl, model.KindTarget{GroupKind: model.GroupKind{Kind: "ConfigMap"}})
	if got.Reason != "" || got.Updates != 4 || got.Objects != 2 || len(got.Patterns) != 2 ||
		got.Patterns[0].Count != 3 || describe(got.Patterns[0].Fields) != ".data.tick by an unknown program" || len(got.Patterns[1].Fields) != 0 {
		t.Errorf("got %+v", got)
	}
}

func TestInspectFailures(t *testing.T) {
	c, cl, client := inspector(t)
	inspect := func(kind string) string {
		return c.inspectKind(context.Background(), cl, model.KindTarget{GroupKind: model.GroupKind{Kind: kind}}).Reason
	}
	if got := inspect("Secret"); !strings.Contains(got, "never reads Secrets") || len(client.Actions()) != 0 {
		t.Errorf("reason = %q, requests = %v", got, client.Actions())
	}
	if got := inspect("Unknown"); !strings.Contains(got, "does not serve") {
		t.Errorf("reason = %q", got)
	}
	client.PrependReactor("list", "*", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("no"))
	})
	if got := inspect("ConfigMap"); !strings.Contains(got, "no permission") {
		t.Errorf("reason = %q", got)
	}
	cl.reason = noContext
	if got := inspect("ConfigMap"); got != noContext {
		t.Errorf("reason = %q", got)
	}
}

func TestApplicationStateIsNotApplied(t *testing.T) {
	doc := `
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  annotations: {kubectl.kubernetes.io/last-applied-configuration: '{"spec":{"project":"a"}}'}
  managedFields:
  - {manager: argocd-application-controller, operation: Update, time: "2026-01-01T00:00:00Z", fieldsV1: {"f:operation": {}, "f:status": {"f:reconciledAt": {}}, "f:spec": {"f:project": {}}}}
spec: {project: a}
operation: {sync: {}}
status: {reconciledAt: x}
`
	fields := []location{{"operation"}, {"spec", "project"}, {"status", "reconciledAt"}}
	want := ".operation by argocd-application-controller; .spec.project by argocd-application-controller applied; .status.reconciledAt by argocd-application-controller"
	if got := describe(attribute(object(t, doc), fields)); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	other := strings.Replace(strings.Replace(doc, "argoproj.io/v1alpha1", "example.com/v1", 1), "kind: Application", "kind: Widget", 1)
	if got := describe(attribute(object(t, other), fields[:1])); got != ".operation by argocd-application-controller applied" {
		t.Errorf("got %s", got)
	}
}

func TestDriftInAmounts(t *testing.T) {
	workload := func(applied, live string) *unstructured.Unstructured {
		return object(t, `
metadata: {annotations: {kubectl.kubernetes.io/last-applied-configuration: '{"spec":{"containers":[{"resources":{"limits":`+applied+`}},{"resources":{"limits":{"cpu":"1000m"}}}]}}'}}
spec: {containers: [{resources: {limits: `+live+`}}, {resources: {limits: {cpu: "1"}}}]}
`)
	}
	for _, c := range []struct {
		applied, live string
		same          bool
	}{
		{`{"cpu":"1000m"}`, `{cpu: "1"}`, true},
		{`{"cpu":0.5}`, `{cpu: 500m}`, true},
		{`{"cpu":3}`, `{cpu: "3"}`, true},
		{`{"cpu":"1"}`, `{cpu: "2"}`, false},
	} {
		got := drift(workload(c.applied, c.live))
		if len(got) != 1 || got[0].SameAmount != c.same {
			t.Errorf("%s and %s: got %+v", c.applied, c.live, got)
		}
	}
}

// The API server only watches from recent versions, and a resource that did not
// change for long has an old one.
func TestInspectResourceThatChangedLongAgo(t *testing.T) {
	c, cl, client := inspector(t, object(t, fight))
	client.PrependReactor("list", "configmaps", func(clienttesting.Action) (bool, runtime.Object, error) {
		list := &unstructured.UnstructuredList{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMapList"}, Items: []unstructured.Unstructured{*object(t, fight)}}
		list.SetResourceVersion("900")
		return true, list, nil
	})
	from := ""
	client.PrependWatchReactor("configmaps", func(a clienttesting.Action) (bool, watch.Interface, error) {
		from = a.(clienttesting.WatchActionImpl).ListOptions.ResourceVersion
		if from != "900" {
			return true, nil, apierrors.NewResourceExpired("too old resource version")
		}
		return true, watch.NewFake(), nil
	})
	got := c.inspectResource(context.Background(), cl, model.ResourceTarget{Ref: model.ResourceRef{GroupKind: model.GroupKind{Kind: "ConfigMap"}, Namespace: "demo", Name: "fight"}})
	if got.Reason != "" || describe(got.Drifted) != ".data.v by curl applied" {
		t.Errorf("watched from %q: %+v", from, got)
	}
}
