// SPDX-License-Identifier: Apache-2.0

package kindtest

// Relocation conformance: every kind's resource can be moved from one
// cluster's object to another's, and back, without being written. The
// steps are those of docs/relocation.md, run against the fake API, with
// two clusters (two Kubernetes clients) and one vendor account.

import (
	"context"
	"fmt"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	apifake "github.com/highfivelabs/krm-rest-runtime/fake"
	"github.com/highfivelabs/krm-rest-runtime/reconciler"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// RelocationGap says why a kind cannot be moved without a write yet; the
// kind's relocation is then skipped with that reason, rather than failed.
// A vendor's test lists its known gaps so the rest stay checked.
type RelocationGap = string

// NotObservable is the reason the observe step is left out for a kind
// whose shape has no single read to compare (Element, Assoc, Set, SQL):
// it is then adopted straight into management, which must still write
// nothing.
const NotObservable = "observe-only is not supported for this shape"

// Relocation runs the relocation steps for every kind in types.yaml:
//
//  1. A: create; Ready.
//  2. A: fence (reconcile-policy: pause): no call of any kind.
//  3. A: release (deletion-policy: abandon) and delete: no call; the
//     object goes.
//  4. B: adopt, observed (adopt-id from A's status.id, adopt-applied-hash
//     from its status.appliedHash): Ready, no drift, nothing written.
//  5. B: manage, reconciled twice (a restart): Ready, nothing written.
//  6. Roll back: B fenced and released, A adopts again the same way.
//  7. A: delete: the resource goes, as for any object.
//
// "Nothing written" is checked twice: no call that could change the API
// (a non-read method, a GraphQL mutation), and every object the fake API
// holds is as it was. gaps names kinds (by Kind) skipped with a reason.
func Relocation(t *testing.T, typesYAML []byte, vendor *rest.Vendor, hooks map[string][]reconciler.Hook, gaps map[string]RelocationGap) {
	t.Helper()
	f, err := descriptor.Parse(typesYAML)
	if err != nil {
		t.Fatal(err)
	}
	for i := range f.Kinds {
		k := &f.Kinds[i]
		t.Run(k.Kind+"."+k.Group, func(t *testing.T) {
			if k.IsDraft() {
				t.Skip(k.DraftReason())
			}
			if why := RelocationSkip(k); why != "" {
				t.Skip(why)
			}
			if why, ok := gaps[k.Kind]; ok {
				t.Skip("known relocation gap: " + why)
			}
			relocate(t, f, k, vendor, hooks[k.Kind])
		})
	}
}

// RelocationSkip is why the fake cannot show a kind's relocation, or ""
// where it can.
func RelocationSkip(k *descriptor.Kind) string {
	switch {
	case k.Rotate != nil:
		return "a rotating token is re-issued on its own schedule, not moved: its rotation state is in status (moved with it in a later step)"
	}
	return ""
}

// cluster is one Kubernetes API (a fake client) with its own reconciler
// for the kind, reaching the shared fake vendor API.
type cluster struct {
	name string
	c    client.Client
	r    *reconciler.Reconciler
}

func newCluster(t *testing.T, name string, f *descriptor.File, k *descriptor.Kind, vendor *rest.Vendor, hooks []reconciler.Hook, baseURL string) *cluster {
	t.Helper()
	gvk := k.GVK()
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(gvk, meta.RESTScopeNamespace)
	mapper.Add(f.ConnectionGVK(), meta.RESTScopeNamespace)
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	creds := map[string][]byte{}
	for _, key := range vendor.CredentialKeys {
		creds[key] = []byte("test-" + key)
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "creds"}, Data: creds}
	conn := &unstructured.Unstructured{}
	conn.SetGroupVersionKind(f.ConnectionGVK())
	conn.SetNamespace(ns)
	conn.SetName("default")
	_ = unstructured.SetNestedField(conn.Object, baseURL, "spec", "baseURL")
	_ = unstructured.SetNestedField(conn.Object, "creds", "spec", "secretRef", "name")
	proto := &unstructured.Unstructured{}
	proto.SetGroupVersionKind(gvk)
	c := fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).
		WithObjects(secret, conn).WithStatusSubresource(proto).Build()
	r := &reconciler.Reconciler{Client: c, Kind: k, Vendor: vendor, Connection: f.ConnectionGVK(), Hooks: hooks, Kinds: reconciler.KindsByName(f)}
	r.Wait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() } // the fake answers at once
	return &cluster{name: name, c: c, r: r}
}

func (cl *cluster) req(name string) ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: name}}
}

func (cl *cluster) get(t *testing.T, name string) *unstructured.Unstructured {
	t.Helper()
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(cl.r.Kind.GVK())
	if err := cl.c.Get(context.Background(), cl.req(name).NamespacedName, obj); err != nil {
		t.Fatalf("%s: get %s: %v", cl.name, name, err)
	}
	return obj
}

func (cl *cluster) create(t *testing.T, name string, spec map[string]any, ann map[string]string) {
	t.Helper()
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(cl.r.Kind.GVK())
	obj.SetNamespace(ns)
	obj.SetName(name)
	obj.SetAnnotations(ann)
	obj.Object["spec"] = runtime.DeepCopyJSONValue(spec)
	if err := cl.c.Create(context.Background(), obj); err != nil {
		t.Fatalf("%s: create %s: %v", cl.name, name, err)
	}
}

func (cl *cluster) annotate(t *testing.T, name string, set map[string]string, remove ...string) {
	t.Helper()
	obj := cl.get(t, name)
	a := obj.GetAnnotations()
	if a == nil {
		a = map[string]string{}
	}
	for k, v := range set {
		a[k] = v
	}
	for _, k := range remove {
		delete(a, k)
	}
	obj.SetAnnotations(a)
	if err := cl.c.Update(context.Background(), obj); err != nil {
		t.Fatalf("%s: annotate %s: %v", cl.name, name, err)
	}
}

// reconcile reconciles the object once and returns it; ready, it must be
// Ready.
func (cl *cluster) reconcile(t *testing.T, step, name string, ready bool) *unstructured.Unstructured {
	t.Helper()
	if _, err := cl.r.Reconcile(context.Background(), cl.req(name)); err != nil {
		t.Fatalf("%s: reconcile: %v", step, err)
	}
	obj := cl.get(t, name)
	if ready {
		if s, why, msg := readyCondition(obj); s != "True" {
			t.Fatalf("%s: not Ready: %s: %s", step, why, msg)
		}
	}
	return obj
}

// settle reconciles the object until it is Ready, as a requeue would: an
// object that waits for the API to finish (a SQL kind's settle) takes
// more than one.
func (cl *cluster) settle(t *testing.T, step, name string) *unstructured.Unstructured {
	t.Helper()
	var obj *unstructured.Unstructured
	for range 10 {
		obj = cl.reconcile(t, step, name, false)
		if s, _, _ := readyCondition(obj); s == "True" {
			return obj
		}
	}
	_, why, msg := readyCondition(obj)
	t.Fatalf("%s: not Ready after 10 reconciles: %s: %s", step, why, msg)
	return nil
}

func readyCondition(obj *unstructured.Unstructured) (status, reason, message string) {
	conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conds {
		if m, _ := c.(map[string]any); m != nil && m["type"] == "Ready" {
			s, _ := m["status"].(string)
			r, _ := m["reason"].(string)
			msg, _ := m["message"].(string)
			return s, r, msg
		}
	}
	return "", "", ""
}

// writer tells the calls the fake answered that could change something.
type writer struct {
	api       *apifake.Server
	readVerbs map[string]bool // methods the kind reads with besides GET
	mutations map[string]bool // its GraphQL mutations, by operation name
	sqlReads  map[string]bool // its SQL statements that change nothing, by verb
}

func newWriter(api *apifake.Server, k *descriptor.Kind) *writer {
	w := &writer{api: api, readVerbs: map[string]bool{"GET": true, "HEAD": true}, mutations: map[string]bool{}}
	for _, op := range []*descriptor.Op{&k.Read} {
		if op.GraphQL == nil {
			w.readVerbs[op.Method] = true
		}
	}
	if k.Adopt != nil {
		w.readVerbs[k.Adopt.Method] = true
	}
	if k.SQL != nil {
		// Every statement is a POST: what it does is counted by its verb,
		// a read being one of the kind's own read statements' or a SHOW,
		// DESCRIBE or SELECT.
		w.readVerbs["POST"] = true
		w.sqlReads = map[string]bool{"SHOW": true, "DESCRIBE": true, "DESC": true, "SELECT": true}
		for _, rd := range k.SQL.Read {
			w.sqlReads[apifake.StatementVerb(rd.Statement)] = true
		}
	}
	ops := []*descriptor.Op{k.Create, k.Update, k.Delete}
	for i := range k.BeforeDelete {
		ops = append(ops, &k.BeforeDelete[i])
	}
	for _, op := range ops {
		if op != nil && op.GraphQL != nil {
			w.mutations[op.GraphQL.Operation] = true
		}
	}
	return w
}

// mark is where the writes are counted from.
type mark struct {
	calls map[string]int
	store map[string]any
}

func (w *writer) mark() mark {
	calls := map[string]int{}
	for k, v := range w.api.Calls {
		calls[k] = v
	}
	return mark{calls: calls, store: w.api.Snapshot()}
}

// since lists the calls since m that could change something, and says
// whether what the fake holds changed.
func (w *writer) since(m mark) (writes []string, changed bool) {
	for key, n := range w.api.Calls {
		if n == m.calls[key] {
			continue
		}
		verb, rest, _ := strings.Cut(key, " ")
		switch {
		case verb == "GRAPHQL" && !w.mutations[rest]:
		case verb == "SQL" && w.sqlReads[rest]:
		case verb != "GRAPHQL" && w.readVerbs[verb]:
		default:
			writes = append(writes, fmt.Sprintf("%s (%d)", key, n-m.calls[key]))
		}
	}
	sort.Strings(writes)
	return writes, !reflect.DeepEqual(m.store, w.api.Snapshot())
}

// calls is how many calls of any kind were made since m.
func (w *writer) calls(m mark) int {
	n := 0
	for key, c := range w.api.Calls {
		n += c - m.calls[key]
	}
	return n
}

func (w *writer) none(t *testing.T, step string, m mark) {
	t.Helper()
	writes, changed := w.since(m)
	if len(writes) > 0 || changed {
		t.Fatalf("%s: wrote to the API: calls %v, objects changed: %v", step, writes, changed)
	}
}

func relocate(t *testing.T, f *descriptor.File, k *descriptor.Kind, vendor *rest.Vendor, hooks []reconciler.Hook) {
	api := apifake.New(f)
	srv := httptest.NewServer(api)
	defer srv.Close()
	w := newWriter(api, k)
	observable := k.Element == nil && k.Shape != descriptor.Assoc && k.Shape != descriptor.SetShape && k.SQL == nil
	spec := runtime.DeepCopyJSONValue(map[string]any(k.Sample)).(map[string]any)
	if spec == nil {
		spec = map[string]any{}
	}

	a := newCluster(t, "A", f, k, vendor, hooks, srv.URL)
	b := newCluster(t, "B", f, k, vendor, hooks, srv.URL)

	// 1. Made on A.
	a.create(t, "sample", spec, nil)
	src := a.settle(t, "A: create", "sample")

	move := func(from, to *cluster, src *unstructured.Unstructured, leg string) *unstructured.Unstructured {
		t.Helper()
		// 2. Fenced: nothing at all is sent.
		m := w.mark()
		from.annotate(t, "sample", map[string]string{reconciler.AnnReconcilePolicy: reconciler.PolicyPause})
		from.reconcile(t, leg+": fence", "sample", false)
		if n := w.calls(m); n != 0 {
			t.Fatalf("%s: fence: %d calls, want none", leg, n)
		}
		// 3. Released: deleted without a call.
		from.annotate(t, "sample", map[string]string{reconciler.AnnDeletionPolicy: "abandon"})
		if err := from.c.Delete(context.Background(), from.get(t, "sample")); err != nil {
			t.Fatal(err)
		}
		if _, err := from.r.Reconcile(context.Background(), from.req("sample")); err != nil {
			t.Fatalf("%s: release: %v", leg, err)
		}
		if n := w.calls(m); n != 0 {
			t.Fatalf("%s: release: %d calls, want none", leg, n)
		}
		gone := &unstructured.Unstructured{}
		gone.SetGroupVersionKind(k.GVK())
		if err := from.c.Get(context.Background(), from.req("sample").NamespacedName, gone); err == nil {
			t.Fatalf("%s: release: the object is still there", leg)
		}
		w.none(t, leg+": release", m)

		// 4. Adopted, observed first.
		ann := map[string]string{}
		if id, _, _ := unstructured.NestedString(src.Object, "status", "id"); id != "" {
			ann[reconciler.AnnAdoptID] = id
		}
		if h, _, _ := unstructured.NestedString(src.Object, "status", "appliedHash"); h != "" {
			ann[reconciler.AnnAdoptAppliedHash] = h
		}
		if observable {
			ann[reconciler.AnnReconcilePolicy] = reconciler.PolicyObserve
		}
		to.create(t, "sample", spec, ann)
		if observable {
			got := to.reconcile(t, leg+": observe", "sample", false)
			if s, why, msg := readyCondition(got); s != "True" {
				drift, _, _ := unstructured.NestedStringSlice(got.Object, "status", reconciler.DriftStatus)
				t.Fatalf("%s: observe: not Ready (%s: %s); drift %v", leg, why, msg, drift)
			}
			w.none(t, leg+": observe", m)
			to.annotate(t, "sample", nil, reconciler.AnnReconcilePolicy)
		}
		// 5. Managed, and reconciled again as after a restart.
		to.reconcile(t, leg+": manage", "sample", true)
		dst := to.reconcile(t, leg+": restart", "sample", true)
		w.none(t, leg+": adopt", m)
		if id, _, _ := unstructured.NestedString(src.Object, "status", "id"); id != "" {
			if got, _, _ := unstructured.NestedString(dst.Object, "status", "id"); got != id {
				t.Fatalf("%s: status.id = %q, want %q (the same resource)", leg, got, id)
			}
		}
		return dst
	}

	dst := move(a, b, src, "A to B")
	// 6. Rolled back.
	a = newCluster(t, "A again", f, k, vendor, hooks, srv.URL)
	move(b, a, dst, "B to A")

	// 7. Deleted for good: as any object's delete.
	before := api.Len()
	if err := a.c.Delete(context.Background(), a.get(t, "sample")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.r.Reconcile(context.Background(), a.req("sample")); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if k.Shape != descriptor.Settings && k.Forget == "" && k.Stays == "" && !k.StateDeletes() && k.Shape == descriptor.CRUD && api.Len() >= before && before > 0 {
		t.Fatalf("delete: the resource is still in the API (%d objects, were %d)", api.Len(), before)
	}
}
