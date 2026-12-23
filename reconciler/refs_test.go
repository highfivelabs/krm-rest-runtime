// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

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

// A Gadget lives under a Widget: its path takes the Widget's server-made ID.
const widgetsAndGadgets = `
vendor: example
connection: {group: core.example.hfl.dev, version: v1alpha1, kind: Connection}
kinds:
- kind: Widget
  group: things.example.hfl.dev
  version: v1alpha1
  plural: widgets
  shape: crud
  create: {method: POST, path: "/widgets"}
  read: {method: GET, path: "/widgets/{widget_id}"}
  update: {method: PATCH, path: "/widgets/{widget_id}"}
  delete: {method: DELETE, path: "/widgets/{widget_id}"}
  id: {param: widget_id, from: id}
  sample: {name: w1}
- kind: Gadget
  group: things.example.hfl.dev
  version: v1alpha1
  plural: gadgets
  shape: crud
  create: {method: POST, path: "/widgets/{widget_id}/gadgets"}
  read: {method: GET, path: "/widgets/{widget_id}/gadgets/{gadget_id}"}
  update: {method: PATCH, path: "/widgets/{widget_id}/gadgets/{gadget_id}"}
  delete: {method: DELETE, path: "/widgets/{widget_id}/gadgets/{gadget_id}"}
  params: [{name: widget_id, field: widgetID}]
  id: {param: gadget_id, from: id}
  sample: {widgetID: "1", name: g1}
- kind: Cog
  group: things.example.hfl.dev
  version: v1alpha1
  plural: cogs
  shape: crud
  create: {method: POST, path: "/cogs"}
  read: {method: GET, path: "/cogs/{cog_id}"}
  delete: {method: DELETE, path: "/cogs/{cog_id}"}
  id: {param: cog_id, from: id}
  sample: {name: s1, scope: {type: widget, widget_id: "1"}}
`

type refEnv struct {
	t      *testing.T
	c      client.Client
	f      *descriptor.File
	recs   map[string]*reconciler.Reconciler
	mu     sync.Mutex
	calls  []string
	bodies []string
	ctx    context.Context
	vendor *rest.Vendor
}

func newRefEnv(t *testing.T, objs ...client.Object) *refEnv {
	t.Helper()
	f, err := descriptor.Parse([]byte(widgetsAndGadgets))
	if err != nil {
		t.Fatal(err)
	}
	e := &refEnv{t: t, f: f, recs: map[string]*reconciler.Reconciler{}, ctx: context.Background()}
	api := apifake.New(f)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.calls = append(e.calls, r.Method+" "+r.URL.Path)
		body, _ := io.ReadAll(r.Body)
		e.bodies = append(e.bodies, string(body))
		e.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(body))
		api.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(f.ConnectionGVK(), meta.RESTScopeNamespace)
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	for i := range f.Kinds {
		mapper.Add(f.Kinds[i].GVK(), meta.RESTScopeNamespace)
	}
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "creds"}, Data: map[string][]byte{"token": []byte("t")}}
	conn := &unstructured.Unstructured{}
	conn.SetGroupVersionKind(f.ConnectionGVK())
	conn.SetNamespace("team-a")
	conn.SetName("default")
	_ = unstructured.SetNestedField(conn.Object, srv.URL, "spec", "baseURL")
	_ = unstructured.SetNestedField(conn.Object, "creds", "spec", "secretRef", "name")
	b := fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithObjects(append([]client.Object{secret, conn}, objs...)...)
	for _, o := range objs {
		b = b.WithStatusSubresource(o)
	}
	e.c = b.Build()
	e.vendor = &rest.Vendor{Name: "example", CredentialKeys: []string{"token"}}
	for i := range f.Kinds {
		k := &f.Kinds[i]
		e.recs[k.Kind] = &reconciler.Reconciler{Client: e.c, Kind: k, Vendor: e.vendor, Connection: f.ConnectionGVK(), Kinds: reconciler.KindsByName(f)}
	}
	return e
}

func obj(kind, name string, spec map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("things.example.hfl.dev/v1alpha1")
	u.SetKind(kind)
	u.SetNamespace("team-a")
	u.SetName(name)
	u.Object["spec"] = spec
	return u
}

// reconcile runs kind's controller on name once and returns the object,
// its Ready reason, and the API calls made.
func (e *refEnv) reconcile(kind, name string) (*unstructured.Unstructured, string, []string) {
	e.t.Helper()
	e.mu.Lock()
	e.calls = nil
	e.mu.Unlock()
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "team-a", Name: name}}
	// An invalid spec is returned as an error too (retried with backoff);
	// the tests look at the Ready condition.
	_, _ = e.recs[kind].Reconcile(e.ctx, req)
	got := &unstructured.Unstructured{}
	got.SetAPIVersion("things.example.hfl.dev/v1alpha1")
	got.SetKind(kind)
	if err := e.c.Get(e.ctx, req.NamespacedName, got); err != nil {
		e.mu.Lock()
		defer e.mu.Unlock()
		return nil, "", append([]string(nil), e.calls...)
	}
	reason := ""
	conds, _, _ := unstructured.NestedSlice(got.Object, "status", "conditions")
	for _, c := range conds {
		if m := c.(map[string]any); m["type"] == "Ready" {
			reason, _ = m["reason"].(string)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return got, reason, append([]string(nil), e.calls...)
}

func (e *refEnv) delete(kind, name string) {
	e.t.Helper()
	got := &unstructured.Unstructured{}
	got.SetAPIVersion("things.example.hfl.dev/v1alpha1")
	got.SetKind(kind)
	if err := e.c.Get(e.ctx, types.NamespacedName{Namespace: "team-a", Name: name}, got); err != nil {
		e.t.Fatal(err)
	}
	if err := e.c.Delete(e.ctx, got); err != nil {
		e.t.Fatal(err)
	}
}

func TestFieldRefsWaitThenResolve(t *testing.T) {
	gadget := obj("Gadget", "g", map[string]any{"name": "g1",
		"fieldRefs": map[string]any{"widgetID": map[string]any{"kind": "Widget", "name": "w"}}})
	widget := obj("Widget", "w", map[string]any{"name": "w1"})
	e := newRefEnv(t, gadget, widget)

	// The child first: it waits, and sends nothing.
	_, reason, calls := e.reconcile("Gadget", "g")
	if reason != reconciler.WaitingForReference || len(calls) != 0 {
		t.Fatalf("child before parent: reason %q, calls %v; want WaitingForReference and none", reason, calls)
	}

	w, reason, _ := e.reconcile("Widget", "w")
	if reason != "Created" {
		t.Fatalf("parent: reason %q", reason)
	}
	wid, _, _ := unstructured.NestedString(w.Object, "status", "id")

	g, reason, calls := e.reconcile("Gadget", "g")
	if reason != "Created" {
		t.Fatalf("child after parent: reason %q", reason)
	}
	if len(calls) == 0 || calls[0] != "POST /widgets/"+wid+"/gadgets" {
		t.Fatalf("child's calls = %v, want a POST under widget %s", calls, wid)
	}
	if got, _, _ := unstructured.NestedFieldNoCopy(g.Object, "status", "resolvedRefs", "widgetID"); got != wid {
		t.Errorf("status.resolvedRefs.widgetID = %v, want %s", got, wid)
	}
	if spec, _, _ := unstructured.NestedMap(g.Object, "spec"); spec["widgetID"] != nil {
		t.Errorf("the resolved value was written into the spec: %v", spec)
	}

	// The parent deleted first: the child still deletes, with the value it
	// last used.
	e.delete("Widget", "w")
	e.reconcile("Widget", "w")
	e.delete("Gadget", "g")
	got, _, calls := e.reconcile("Gadget", "g")
	if got != nil {
		t.Fatalf("the child was not let go after its parent was deleted: %v", got.Object["status"])
	}
	if !strings.Contains(strings.Join(calls, ","), "DELETE /widgets/"+wid+"/gadgets/") {
		t.Errorf("child delete calls = %v, want a DELETE under widget %s", calls, wid)
	}
}

func TestFieldRefsNeverMadeDeletesAtOnce(t *testing.T) {
	gadget := obj("Gadget", "g", map[string]any{"name": "g1",
		"fieldRefs": map[string]any{"widgetID": map[string]any{"kind": "Widget", "name": "missing"}}})
	e := newRefEnv(t, gadget)
	e.reconcile("Gadget", "g") // waits; adds no finalizer, sends nothing
	e.delete("Gadget", "g")
	got, _, calls := e.reconcile("Gadget", "g")
	if got != nil || len(calls) != 0 {
		t.Fatalf("a child that never resolved: object %v, calls %v; want it gone with no calls", got != nil, calls)
	}
}

func TestFieldRefsRefuseBothAndUnknownKinds(t *testing.T) {
	both := obj("Gadget", "both", map[string]any{"name": "g1", "widgetID": "1",
		"fieldRefs": map[string]any{"widgetID": map[string]any{"kind": "Widget", "name": "w"}}})
	unknown := obj("Gadget", "unknown", map[string]any{"name": "g1",
		"fieldRefs": map[string]any{"widgetID": map[string]any{"kind": "Sprocket", "name": "s"}}})
	e := newRefEnv(t, both, unknown)
	for _, name := range []string{"both", "unknown"} {
		got, reason, calls := e.reconcile("Gadget", name)
		msg, _, _ := unstructured.NestedSlice(got.Object, "status", "conditions")
		if reason != "InvalidSpec" || len(calls) != 0 {
			t.Errorf("%s: reason %q, calls %v, conditions %v; want InvalidSpec and no calls", name, reason, calls, msg)
		}
	}
}

// A reference names one of the vendor's kinds and nothing else: the manager
// may read more than the person who made the object, so an apiVersion naming
// another group (a Secret, another vendor's kind, a look-alike) is refused
// before anything is read. Nothing is sent, and nothing of it reaches status.
func TestFieldRefsRefuseKindsOfOtherGroups(t *testing.T) {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "db"}, Data: map[string][]byte{"password": []byte("hunter2")}}
	refs := map[string]map[string]any{
		"secret":     {"apiVersion": "v1", "kind": "Secret", "name": "db", "fieldPath": "data.password"},
		"other":      {"apiVersion": "things.other.hfl.dev/v1alpha1", "kind": "Widget", "name": "w"},
		"look-alike": {"apiVersion": "things.notexample.hfl.dev/v1alpha1", "kind": "Widget", "name": "w"},
	}
	objs := []client.Object{secret}
	for name, ref := range refs {
		objs = append(objs, obj("Gadget", name, map[string]any{"name": "g1", "fieldRefs": map[string]any{"widgetID": ref}}))
	}
	e := newRefEnv(t, objs...)
	for name := range refs {
		got, reason, calls := e.reconcile("Gadget", name)
		if reason != "InvalidSpec" || len(calls) != 0 {
			t.Errorf("%s: reason %q, calls %v; want InvalidSpec and no calls", name, reason, calls)
		}
		if st, _ := json.Marshal(got.Object["status"]); strings.Contains(string(st), "aHVudGVyMg") {
			t.Errorf("%s: the Secret's value is in status: %s", name, st)
		}
	}
}

// The vendor's own group with its apiVersion still resolves.
func TestFieldRefsTakeAnApiVersionOfTheVendor(t *testing.T) {
	gadget := obj("Gadget", "g", map[string]any{"name": "g1",
		"fieldRefs": map[string]any{"widgetID": map[string]any{"apiVersion": "things.example.hfl.dev/v1alpha1", "kind": "Widget", "name": "w"}}})
	widget := obj("Widget", "w", map[string]any{"name": "w1"})
	e := newRefEnv(t, gadget, widget)
	if _, reason, _ := e.reconcile("Widget", "w"); reason != "Created" {
		t.Fatalf("parent: %q", reason)
	}
	if _, reason, calls := e.reconcile("Gadget", "g"); reason != "Created" || len(calls) == 0 {
		t.Fatalf("child: reason %q, calls %v", reason, calls)
	}
}

// The parent Ready before the child is first reconciled: the reference
// resolves at once, on an object with no status yet.
func TestFieldRefsResolveOnFirstReconcile(t *testing.T) {
	gadget := obj("Gadget", "g", map[string]any{"name": "g1",
		"fieldRefs": map[string]any{"widgetID": map[string]any{"kind": "Widget", "name": "w"}}})
	widget := obj("Widget", "w", map[string]any{"name": "w1"})
	e := newRefEnv(t, gadget, widget)
	if _, reason, _ := e.reconcile("Widget", "w"); reason != "Created" {
		t.Fatalf("parent: %q", reason)
	}
	g, reason, calls := e.reconcile("Gadget", "g")
	if reason != "Created" || len(calls) == 0 {
		t.Fatalf("child: reason %q, calls %v, status %v", reason, calls, g.Object["status"])
	}
	if rr, _, _ := unstructured.NestedMap(g.Object, "status", "resolvedRefs"); rr["widgetID"] == nil {
		t.Errorf("status.resolvedRefs = %v", rr)
	}
}

// A reference never leaves the object's namespace: a Widget of the same
// name in another tenant's namespace is not found, and a namespace in the
// reference is not read. The object waits and sends nothing.
func TestFieldRefsStayInTheNamespace(t *testing.T) {
	gadget := obj("Gadget", "g", map[string]any{"name": "g1",
		"fieldRefs": map[string]any{"widgetID": map[string]any{"kind": "Widget", "name": "w", "namespace": "team-b"}}})
	other := obj("Widget", "w", map[string]any{"name": "w1"})
	other.SetNamespace("team-b")
	_ = unstructured.SetNestedField(other.Object, "w-123", "status", "id")
	_ = unstructured.SetNestedSlice(other.Object, []any{map[string]any{"type": "Ready", "status": "True", "reason": "Created"}}, "status", "conditions")
	e := newRefEnv(t, gadget, other)
	_, reason, calls := e.reconcile("Gadget", "g")
	if reason != reconciler.WaitingForReference || len(calls) != 0 {
		t.Fatalf("reference to another namespace: reason %q, calls %v; want WaitingForReference and none", reason, calls)
	}
}

// A dotted key fills a field inside an object in the spec: the rest of the
// object is kept, the stored spec is not changed, and status.resolvedRefs
// keeps the dotted key.
func TestFieldRefsFillANestedField(t *testing.T) {
	cog := obj("Cog", "s", map[string]any{"name": "s1",
		"scope":     map[string]any{"type": "widget"},
		"fieldRefs": map[string]any{"scope.widget_id": map[string]any{"kind": "Widget", "name": "w"}}})
	widget := obj("Widget", "w", map[string]any{"name": "w1"})
	e := newRefEnv(t, cog, widget)
	if _, reason, calls := e.reconcile("Cog", "s"); reason != reconciler.WaitingForReference || len(calls) != 0 {
		t.Fatalf("before the Widget: reason %q, calls %v; want WaitingForReference and none", reason, calls)
	}
	w, _, _ := e.reconcile("Widget", "w")
	wid, _, _ := unstructured.NestedString(w.Object, "status", "id")
	e.bodies = nil
	s, reason, calls := e.reconcile("Cog", "s")
	if reason != "Created" || len(calls) == 0 || calls[0] != "POST /cogs" {
		t.Fatalf("after the Widget: reason %q, calls %v", reason, calls)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(e.bodies[0]), &sent); err != nil {
		t.Fatal(err)
	}
	if scope, _ := sent["scope"].(map[string]any); scope["type"] != "widget" || scope["widget_id"] != wid {
		t.Errorf("sent scope = %v, want type widget and widget_id %s", sent["scope"], wid)
	}
	if rr, _, _ := unstructured.NestedMap(s.Object, "status", "resolvedRefs"); rr["scope.widget_id"] != wid {
		t.Errorf("status.resolvedRefs = %v, want scope.widget_id %s", rr, wid)
	}
	if scope, _, _ := unstructured.NestedMap(s.Object, "spec", "scope"); len(scope) != 1 {
		t.Errorf("the resolved value was written into the spec: scope %v", scope)
	}
}

// A dotted key makes the objects on its way, and is refused where the
// nested field is set too, where the way runs through a value that is not
// an object, and where it starts at one of the controller's own fields.
func TestFieldRefsNestedRules(t *testing.T) {
	ref := map[string]any{"kind": "Widget", "name": "w"}
	made := obj("Cog", "made", map[string]any{"name": "s1",
		"fieldRefs": map[string]any{"scope.widget_id": ref}})
	both := obj("Cog", "both", map[string]any{"name": "s1", "scope": map[string]any{"widget_id": "1"},
		"fieldRefs": map[string]any{"scope.widget_id": ref}})
	scalar := obj("Cog", "scalar", map[string]any{"name": "s1", "scope": "x",
		"fieldRefs": map[string]any{"scope.widget_id": ref}})
	own := obj("Cog", "own", map[string]any{"name": "s1",
		"fieldRefs": map[string]any{"connectionRef.name": ref}})
	empty := obj("Cog", "empty", map[string]any{"name": "s1",
		"fieldRefs": map[string]any{"scope..widget_id": ref}})
	widget := obj("Widget", "w", map[string]any{"name": "w1"})
	e := newRefEnv(t, made, both, scalar, own, empty, widget)
	w, _, _ := e.reconcile("Widget", "w")
	wid, _, _ := unstructured.NestedString(w.Object, "status", "id")
	e.bodies = nil
	if _, reason, _ := e.reconcile("Cog", "made"); reason != "Created" || !strings.Contains(e.bodies[0], `"widget_id":"`+wid+`"`) {
		t.Errorf("made: reason %q, body %v", reason, e.bodies)
	}
	for _, name := range []string{"both", "scalar", "own", "empty"} {
		_, reason, calls := e.reconcile("Cog", name)
		if reason != "InvalidSpec" || len(calls) != 0 {
			t.Errorf("%s: reason %q, calls %v; want InvalidSpec and no calls", name, reason, calls)
		}
	}
}

// Status an earlier version wrote for a reference that is refused now holds
// the Secret's value: it goes at the next reconcile, wherever it is, and
// stays gone once the reference is removed.
func TestFieldRefsRefusedCleanOldStatus(t *testing.T) {
	const b64 = "aHVudGVyMg=="
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "db"}, Data: map[string][]byte{"password": []byte("hunter2")}}
	widget := obj("Widget", "w", map[string]any{"fieldRefs": map[string]any{
		"name": map[string]any{"apiVersion": "v1", "kind": "Secret", "name": "db", "fieldPath": "data.password"}}})
	e := newRefEnv(t, secret, widget)
	old := func(got *unstructured.Unstructured) {
		got.Object["status"] = map[string]any{"id": "1", "appliedHash": "h",
			"resolvedRefs": map[string]any{"name": b64},
			"atProvider":   map[string]any{"id": "1", "name": b64, "slug": "w-" + b64}}
		if err := e.c.Status().Update(e.ctx, got); err != nil {
			t.Fatal(err)
		}
	}
	got, reason, _ := e.reconcile("Widget", "w")
	old(got)
	check := func(when string) {
		t.Helper()
		if st, _ := json.Marshal(got.Object["status"]); strings.Contains(string(st), "aHVudGVyMg") {
			t.Errorf("%s: the Secret's value is in status: %s", when, st)
		}
	}
	got, reason, calls := e.reconcile("Widget", "w")
	if reason != "InvalidSpec" || len(calls) != 0 {
		t.Fatalf("reason %q, calls %v", reason, calls)
	}
	check("refused")
	if id, _, _ := unstructured.NestedString(got.Object, "status", "id"); id != "1" {
		t.Errorf("status.id %q", id)
	}

	// Removed from the spec before the upgrade: only resolvedRefs says it.
	got.Object["spec"] = map[string]any{"name": "w1"}
	if err := e.c.Update(e.ctx, got); err != nil {
		t.Fatal(err)
	}
	old(got)
	got, _, _ = e.reconcile("Widget", "w")
	if rr, ok, _ := unstructured.NestedMap(got.Object, "status", "resolvedRefs"); ok {
		t.Errorf("resolvedRefs of a reference the spec no longer has: %v", rr)
	}
	check("reference removed")
}

// An object with a refused reference can be deleted: the delete needs the
// ID, not the field the reference filled.
func TestFieldRefsRefusedDoNotHoldADelete(t *testing.T) {
	widget := obj("Widget", "w", map[string]any{"name": "w1"})
	e := newRefEnv(t, widget)
	got, reason, _ := e.reconcile("Widget", "w")
	if reason != "Created" {
		t.Fatalf("reason %q", reason)
	}
	got.Object["spec"] = map[string]any{"fieldRefs": map[string]any{
		"name": map[string]any{"apiVersion": "v1", "kind": "Secret", "name": "db", "fieldPath": "data.password"}}}
	if err := e.c.Update(e.ctx, got); err != nil {
		t.Fatal(err)
	}
	e.delete("Widget", "w")
	got, reason, calls := e.reconcile("Widget", "w")
	if got != nil || len(calls) != 1 || !strings.HasPrefix(calls[0], "DELETE /widgets/") {
		t.Fatalf("still there (%q), calls %v", reason, calls)
	}
}

// One that filled part of the resource's path: the value last used deletes
// it where the status still has it; else the object says what to set.
func TestFieldRefsRefusedInAPathOnDelete(t *testing.T) {
	bad := map[string]any{"widgetID": map[string]any{"apiVersion": "v1", "kind": "Secret", "name": "db", "fieldPath": "data.password"}}
	for _, kept := range []bool{true, false} {
		gadget := obj("Gadget", "g", map[string]any{"name": "g1", "fieldRefs": bad})
		gadget.SetFinalizers([]string{"things.example.hfl.dev/finalizer"})
		e := newRefEnv(t, gadget)
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(gadget.GroupVersionKind())
		if err := e.c.Get(e.ctx, types.NamespacedName{Namespace: "team-a", Name: "g"}, got); err != nil {
			t.Fatal(err)
		}
		got.Object["status"] = map[string]any{"id": "7", "appliedHash": "h", "resolvedRefs": map[string]any{"widgetID": "w-of-old"}}
		if err := e.c.Status().Update(e.ctx, got); err != nil {
			t.Fatal(err)
		}
		if !kept {
			e.reconcile("Gadget", "g") // cleans the status
		}
		e.delete("Gadget", "g")
		got, _, calls := e.reconcile("Gadget", "g")
		if kept {
			if got != nil || len(calls) != 1 || calls[0] != "DELETE /widgets/w-of-old/gadgets/7" {
				t.Errorf("not deleted: %v, calls %v", got, calls)
			}
			continue
		}
		st, _ := json.Marshal(got.Object["status"])
		if len(calls) != 0 || !strings.Contains(string(st), "set the field itself") {
			t.Errorf("calls %v, status %s", calls, st)
		}
	}
}

// A delete that fails is tried again with the same value.
func TestFieldRefsRefusedInAPathOnDeleteRetried(t *testing.T) {
	gadget := obj("Gadget", "g", map[string]any{"name": "g1", "connectionRef": map[string]any{"name": "late"}, "fieldRefs": map[string]any{
		"widgetID": map[string]any{"apiVersion": "v1", "kind": "Secret", "name": "db", "fieldPath": "data.password"}}})
	gadget.SetFinalizers([]string{"things.example.hfl.dev/finalizer"})
	e := newRefEnv(t, gadget)
	got := &unstructured.Unstructured{}
	got.SetGroupVersionKind(gadget.GroupVersionKind())
	if err := e.c.Get(e.ctx, types.NamespacedName{Namespace: "team-a", Name: "g"}, got); err != nil {
		t.Fatal(err)
	}
	got.Object["status"] = map[string]any{"id": "7", "appliedHash": "h", "resolvedRefs": map[string]any{"widgetID": "w-of-old"}}
	if err := e.c.Status().Update(e.ctx, got); err != nil {
		t.Fatal(err)
	}
	e.delete("Gadget", "g")
	if _, reason, _ := e.reconcile("Gadget", "g"); reason != "ConnectionError" {
		t.Fatalf("reason %q", reason)
	}
	conn := &unstructured.Unstructured{}
	conn.SetGroupVersionKind(e.f.ConnectionGVK())
	if err := e.c.Get(e.ctx, types.NamespacedName{Namespace: "team-a", Name: "default"}, conn); err != nil {
		t.Fatal(err)
	}
	late := &unstructured.Unstructured{Object: map[string]any{"spec": conn.Object["spec"]}}
	late.SetGroupVersionKind(e.f.ConnectionGVK())
	late.SetNamespace("team-a")
	late.SetName("late")
	if err := e.c.Create(e.ctx, late); err != nil {
		t.Fatal(err)
	}
	if got, _, calls := e.reconcile("Gadget", "g"); got != nil || len(calls) != 1 || calls[0] != "DELETE /widgets/w-of-old/gadgets/7" {
		t.Errorf("not deleted: %v, calls %v", got, calls)
	}
}

// A reference to another object's field that a Secret fills is refused: the
// status no longer shows it, and waiting for it would never end.
func TestFieldRefsRefuseAnotherObjectsSecretField(t *testing.T) {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "db"}, Data: map[string][]byte{"password": []byte("hunter2")}}
	widget := obj("Widget", "w", map[string]any{"secretRefs": map[string]any{"name": map[string]any{"name": "db", "key": "password"}}})
	cog := obj("Cog", "c", map[string]any{"fieldRefs": map[string]any{
		"name": map[string]any{"kind": "Widget", "name": "w", "fieldPath": "status.atProvider.name"}}})
	e := newRefEnv(t, secret, widget, cog)
	if _, reason, _ := e.reconcile("Widget", "w"); reason != "Created" {
		t.Fatalf("widget: %q", reason)
	}
	got, _, _ := e.reconcile("Cog", "c")
	got.Object["status"] = map[string]any{"id": "7", "resolvedRefs": map[string]any{"name": "hunter2"}, "atProvider": map[string]any{"id": "7", "name": "hunter2"}}
	if err := e.c.Status().Update(e.ctx, got); err != nil {
		t.Fatal(err)
	}
	got, reason, calls := e.reconcile("Cog", "c")
	if reason != "InvalidSpec" || len(calls) != 0 {
		t.Errorf("reason %q, calls %v", reason, calls)
	}
	if st, _ := json.Marshal(got.Object["status"]); strings.Contains(string(st), "hunter2") {
		t.Errorf("the Secret's value is in status: %s", st)
	}
}

// The same where the other object's status leaves the field out because it
// holds the value (a host name made from it): the copy an earlier version
// took goes, and the object can still be deleted.
func TestFieldRefsCopyOfAWithheldFieldIsCleaned(t *testing.T) {
	for _, tc := range []string{"Ready", "not Ready", "after another reference that fails"} {
		t.Run(tc, func(t *testing.T) { testWithheldCopy(t, tc) })
	}
}

func testWithheldCopy(t *testing.T, tc string) {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "db"}, Data: map[string][]byte{"password": []byte("hunter2")}}
	widget := obj("Widget", "w", map[string]any{"secretRefs": map[string]any{"name": map[string]any{"name": "db", "key": "password"}}})
	cog := obj("Cog", "c", map[string]any{"fieldRefs": map[string]any{
		"name": map[string]any{"kind": "Widget", "name": "w", "fieldPath": "status.atProvider.host"}}})
	if tc == "after another reference that fails" {
		_ = unstructured.SetNestedMap(cog.Object, map[string]any{"kind": "Widget", "name": "w", "fieldPath": "status.atProvider.name"}, "spec", "fieldRefs", "alias")
	}
	e := newRefEnv(t, secret, widget, cog)
	if _, reason, _ := e.reconcile("Widget", "w"); reason != "Created" {
		t.Fatalf("widget: %q", reason)
	}
	if tc == "not Ready" {
		got, _, _ := e.reconcile("Widget", "w")
		_ = unstructured.SetNestedSlice(got.Object, []any{map[string]any{"type": "Ready", "status": "False", "reason": "SyncFailed"}}, "status", "conditions")
		if err := e.c.Status().Update(e.ctx, got); err != nil {
			t.Fatal(err)
		}
	}
	got, _, _ := e.reconcile("Cog", "c")
	got.Object["status"] = map[string]any{"id": "7", "resolvedRefs": map[string]any{"name": "hunter2.example.com"}, "atProvider": map[string]any{"id": "7", "name": "hunter2.example.com"}}
	if err := e.c.Status().Update(e.ctx, got); err != nil {
		t.Fatal(err)
	}
	got, reason, calls := e.reconcile("Cog", "c")
	want := "WaitingForReference"
	if tc == "after another reference that fails" {
		want = "InvalidSpec"
	}
	if reason != want || len(calls) != 0 {
		t.Errorf("reason %q, calls %v", reason, calls)
	}
	if st, _ := json.Marshal(got.Object["status"]); strings.Contains(string(st), "hunter2") {
		t.Errorf("the Secret's value is in status: %s", st)
	}
	e.delete("Cog", "c")
	if got, reason, calls := e.reconcile("Cog", "c"); got != nil {
		t.Errorf("not deleted: reason %q, calls %v", reason, calls)
	}
}
