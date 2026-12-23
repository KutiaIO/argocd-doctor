package collect

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"

	"github.com/KutiaIO/argocd-doctor/internal/model"
)

const (
	maxKnownObjects = 2000 // versions kept in memory for each type
	noContext       = "No kubeconfig context was given for this cluster. Use --inspect-context."
)

// inspectContexts splits CLUSTER=CONTEXT. CLUSTER is the address or the name
// that Argo CD uses.
func (o Options) inspectContexts() (map[string]string, error) {
	out := map[string]string{}
	for _, v := range o.InspectContexts {
		cluster, name, ok := strings.Cut(v, "=")
		if !ok || cluster == "" || name == "" {
			return nil, fmt.Errorf("--inspect-context %q must look like CLUSTER=CONTEXT", v)
		}
		out[strings.TrimSuffix(cluster, "/")] = name
	}
	return out, nil
}

// cluster is a connection used to inspect resources.
type cluster struct {
	client dynamic.Interface
	mapper meta.RESTMapper
	reason string // why it cannot be used
}

func newCluster(cfg *rest.Config) (*cluster, error) {
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	disc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &cluster{client: client, mapper: restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(disc))}, nil
}

// inspect watches the resources of the plan, all at the same time.
func (c *collector) inspect(ctx context.Context, home *rest.Config, snap *model.Snapshot, plan model.InspectPlan) error {
	snap.Inspection = model.Inspection{Requested: true, Duration: c.opts.Inspect}
	if len(plan.Kinds) == 0 && len(plan.Resources) == 0 {
		return nil
	}
	c.progress("Watching %d resource types and %d resources for %s", len(plan.Kinds), len(plan.Resources), c.opts.Inspect)

	contexts, err := c.opts.inspectContexts()
	if err != nil {
		return err
	}
	clusters := map[string]*cluster{}
	connectTo := func(server string) *cluster {
		if known := clusters[server]; known != nil {
			return known
		}
		cl, err := (*cluster)(nil), error(nil)
		name := contexts[strings.TrimSuffix(server, "/")]
		if name == "" {
			name = contexts[snap.ClusterNames[server]]
		}
		switch {
		case name != "":
			var cfg *rest.Config
			if cfg, _, err = connect(c.opts.Kubeconfig, name); err == nil {
				cl, err = newCluster(cfg)
			}
		case server == model.InCluster:
			cl, err = newCluster(home)
		default:
			cl = &cluster{reason: noContext}
		}
		if err != nil {
			c.warn("A cluster could not be inspected.", fmt.Errorf("%s: %w", server, err))
			cl = &cluster{reason: "The connection to this cluster failed."}
		}
		clusters[server] = cl
		return cl
	}

	kinds := make([]model.KindInspection, len(plan.Kinds))
	resources := make([]model.ResourceInspection, len(plan.Resources))
	var wg sync.WaitGroup
	for i, t := range plan.Kinds {
		cl := connectTo(t.Server)
		wg.Go(func() { kinds[i] = c.inspectKind(ctx, cl, t) })
	}
	for i, t := range plan.Resources {
		cl := connectTo(t.Server)
		wg.Go(func() { resources[i] = c.inspectResource(ctx, cl, t) })
	}
	wg.Wait()
	snap.Inspection.Kinds, snap.Inspection.Resources = kinds, resources
	return ctx.Err()
}

func (c *collector) resource(cl *cluster, gk model.GroupKind) (schema.GroupVersionResource, error) {
	m, err := cl.mapper.RESTMapping(schema.GroupKind{Group: gk.Group, Kind: gk.Kind})
	if err != nil {
		return schema.GroupVersionResource{}, err
	}
	if m.Resource.Group == "" && m.Resource.Resource == "secrets" {
		return schema.GroupVersionResource{}, errors.New("the tool never reads Secrets")
	}
	return m.Resource, nil
}

// reason explains a failure without names. The details go to a warning.
func (c *collector) reason(what string, gk model.GroupKind, err error) string {
	switch {
	case gk == model.GroupKind{Kind: "Secret"}:
		return "This tool never reads Secrets."
	case apierrors.IsForbidden(err):
		return "This user has no permission to get, list and watch this type."
	case apierrors.IsNotFound(err):
		return "The resource does not exist any more."
	case meta.IsNoMatchError(err):
		return "The cluster does not serve this type."
	}
	c.warn(what+" could not be inspected.", err)
	return "The request failed."
}

// inspectKind compares each update of a type with the version before it.
func (c *collector) inspectKind(ctx context.Context, cl *cluster, t model.KindTarget) model.KindInspection {
	out := model.KindInspection{Server: t.Server, GroupKind: t.GroupKind, Reason: cl.reason}
	if out.Reason != "" {
		return out
	}
	fail := func(err error) model.KindInspection {
		out.Reason = c.reason("The type "+t.GroupKind.String(), t.GroupKind, err)
		return out
	}
	gvr, err := c.resource(cl, t.GroupKind)
	if err != nil {
		return fail(err)
	}
	// One page is enough to start: other objects are compared from their second
	// update on.
	list, err := cl.client.Resource(gvr).List(ctx, metav1.ListOptions{Limit: pageSize})
	if err != nil {
		return fail(err)
	}
	known := make(map[string]*unstructured.Unstructured, len(list.Items))
	for i := range list.Items {
		known[objectKey(&list.Items[i])] = &list.Items[i]
	}
	objects := map[string]bool{}
	patterns := map[string]*model.UpdatePattern{}
	err = c.watch(ctx, cl.client.Resource(gvr), metav1.ListOptions{ResourceVersion: list.GetResourceVersion()}, func(e watch.EventType, obj *unstructured.Unstructured) {
		key := objectKey(obj)
		before := known[key]
		switch e {
		case watch.Added:
			out.Created++
		case watch.Deleted:
			out.Deleted++
			delete(known, key)
			return
		case watch.Modified:
			if before != nil {
				out.Updates++
				objects[key] = true
				changes := attribute(obj, changedFields(before.Object, obj.Object))
				id := patternID(changes)
				if patterns[id] == nil {
					patterns[id] = &model.UpdatePattern{Fields: changes}
				}
				patterns[id].Count++
			}
		}
		if before != nil || len(known) < maxKnownObjects {
			known[key] = obj
		}
	})
	if err != nil {
		return fail(err)
	}
	out.Objects = len(objects)
	ids := make([]string, 0, len(patterns))
	for id := range patterns {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if a, b := patterns[ids[i]].Count, patterns[ids[j]].Count; a != b {
			return a > b
		}
		return ids[i] < ids[j]
	})
	for _, id := range ids {
		out.Patterns = append(out.Patterns, *patterns[id])
	}
	return out
}

// inspectResource looks at how a resource differs from what Argo CD applied,
// and then at who changes it.
func (c *collector) inspectResource(ctx context.Context, cl *cluster, t model.ResourceTarget) model.ResourceInspection {
	out := model.ResourceInspection{App: t.App, Server: t.Server, Ref: t.Ref, Reason: cl.reason}
	if out.Reason != "" {
		return out
	}
	fail := func(err error) model.ResourceInspection {
		out.Reason = c.reason("A resource of type "+t.Ref.GroupKind.String(), t.Ref.GroupKind, err)
		return out
	}
	gvr, err := c.resource(cl, t.Ref.GroupKind)
	if err != nil {
		return fail(err)
	}
	client := dynamic.ResourceInterface(cl.client.Resource(gvr))
	if t.Ref.Namespace != "" {
		client = cl.client.Resource(gvr).Namespace(t.Ref.Namespace)
	}
	// The watch starts at the version of a list, which is current. The version of
	// the resource itself is from its last change, and the API server refuses to
	// watch from one that is too old.
	byName := fields.OneTermEqualSelector(metav1.ObjectNameField, t.Ref.Name).String()
	list, err := client.List(ctx, metav1.ListOptions{FieldSelector: byName})
	if err != nil {
		return fail(err)
	}
	var last *unstructured.Unstructured
	for i := range list.Items {
		if list.Items[i].GetName() == t.Ref.Name {
			last = &list.Items[i]
		}
	}
	if last == nil {
		return fail(apierrors.NewNotFound(gvr.GroupResource(), t.Ref.Name))
	}
	drifted, changed := newChangeSet(), newChangeSet()
	drifted.add(drift(last))
	err = c.watch(ctx, client, metav1.ListOptions{
		ResourceVersion: list.GetResourceVersion(),
		FieldSelector:   byName,
	}, func(e watch.EventType, obj *unstructured.Unstructured) {
		if e == watch.Modified {
			changed.add(attribute(obj, changedFields(last.Object, obj.Object)))
			drifted.add(drift(obj))
		}
		last = obj
	})
	if err != nil {
		return fail(err)
	}
	out.Drifted, out.Changes = drifted.list, changed.list
	return out
}

// watch calls use for every event until the inspection time is over.
func (c *collector) watch(ctx context.Context, client dynamic.ResourceInterface, opts metav1.ListOptions, use func(watch.EventType, *unstructured.Unstructured)) error {
	ctx, cancel := context.WithTimeout(ctx, c.opts.Inspect)
	defer cancel()
	timeout := int64(c.opts.Inspect/time.Second) + 10
	opts.TimeoutSeconds = &timeout
	w, err := client.Watch(ctx, opts)
	if err != nil {
		return err
	}
	defer w.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case e, open := <-w.ResultChan():
			if ctx.Err() != nil {
				return nil
			}
			if !open {
				return errors.New("the API server closed the watch early")
			}
			if e.Type == watch.Error {
				return apierrors.FromObject(e.Object)
			}
			if obj, ok := e.Object.(*unstructured.Unstructured); ok {
				use(e.Type, obj)
			}
		}
	}
}

func objectKey(o *unstructured.Unstructured) string { return o.GetNamespace() + "/" + o.GetName() }

func patternID(changes []model.FieldChange) string {
	parts := make([]string, len(changes))
	for i, c := range changes {
		parts[i] = c.Path.String() + "\x00" + c.Writer.String()
	}
	return strings.Join(parts, "\x01")
}

type changeSet struct {
	seen map[string]bool
	list []model.FieldChange
}

func newChangeSet() *changeSet { return &changeSet{seen: map[string]bool{}} }

func (s *changeSet) add(changes []model.FieldChange) {
	for _, c := range changes {
		if id := patternID([]model.FieldChange{c}); !s.seen[id] {
			s.seen[id] = true
			s.list = append(s.list, c)
		}
	}
}
