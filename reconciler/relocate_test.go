// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// writes is how many calls a fake answered that could change something.
func writes(n calls) int { return n["POST"] + n["PUT"] + n["PATCH"] + n["DELETE"] }

func getObj(t *testing.T, c client.Client, r *Reconciler, req ctrl.Request) *unstructured.Unstructured {
	t.Helper()
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(r.Kind.GVK())
	if err := c.Get(context.Background(), req.NamespacedName, obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

func readyOf(obj *unstructured.Unstructured) (status, reason string) {
	conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conds {
		if m, _ := c.(map[string]any); m != nil && m["type"] == "Ready" {
			s, _ := m["status"].(string)
			r, _ := m["reason"].(string)
			return s, r
		}
	}
	return "", ""
}

func noWait(r *Reconciler) {
	r.Wait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
}

// A paused object sends nothing at all, not even a read, and keeps the
// status its last reconcile wrote, with a Paused condition beside it.
func TestPauseSendsNothing(t *testing.T) {
	srv, n := existingVariable(t, "x")
	r, c, req := newTestReconciler(t, variableKind(), srv.URL, map[string]any{"repo": "r1", "value": "y"})
	ctx := context.Background()
	annotate(t, ctx, r, req, getObj(t, c, r, req), map[string]string{AnnAdoptID: "v9"})
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	before := n["GET"] + writes(n)
	annotate(t, ctx, r, req, getObj(t, c, r, req), map[string]string{AnnReconcilePolicy: PolicyPause})
	for range 2 {
		if res, err := r.Reconcile(ctx, req); err != nil || res.RequeueAfter != 0 {
			t.Fatalf("paused reconcile = %v, %v; want no error and no requeue", res, err)
		}
	}
	if got := n["GET"] + writes(n); got != before {
		t.Errorf("calls while paused = %d, want 0", got-before)
	}
	obj := getObj(t, c, r, req)
	if s, _ := readyOf(obj); s != "True" {
		t.Errorf("Ready = %q, want the last reconcile's True kept", s)
	}
	if id, _, _ := unstructured.NestedString(obj.Object, "status", "id"); id != "v9" {
		t.Errorf("status.id = %q, want v9 kept", id)
	}
	conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	paused := 0
	for _, c := range conds {
		if c.(map[string]any)["type"] == "Paused" {
			paused++
		}
	}
	if paused != 1 {
		t.Errorf("Paused conditions = %d, want 1: %v", paused, conds)
	}
}

// Deleting an object that is abandoned, paused or observed sends nothing,
// and needs neither its Connection nor its Secret: on a source that is
// being taken apart they may already be gone.
func TestReleaseNeedsNoConnection(t *testing.T) {
	for _, ann := range []map[string]string{
		{AnnDeletionPolicy: "abandon"},
		{AnnReconcilePolicy: PolicyPause},
		{AnnReconcilePolicy: PolicyObserve},
	} {
		srv, n := existingVariable(t, "x")
		r, c, req := newTestReconciler(t, variableKind(), srv.URL, map[string]any{"repo": "r1", "value": "x"})
		ctx := context.Background()
		annotate(t, ctx, r, req, getObj(t, c, r, req), map[string]string{AnnAdoptID: "v9"})
		if _, err := r.Reconcile(ctx, req); err != nil {
			t.Fatal(err)
		}
		all := map[string]string{AnnAdoptID: "v9"}
		for k, v := range ann {
			all[k] = v
		}
		annotate(t, ctx, r, req, getObj(t, c, r, req), all)
		r.Connection.Kind = "Gone" // no Connection can be read now
		if err := c.Delete(ctx, getObj(t, c, r, req)); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Reconcile(ctx, req); err != nil {
			t.Fatalf("%v: delete: %v", ann, err)
		}
		if n["DELETE"] != 0 {
			t.Errorf("%v: DELETE calls = %d, want 0", ann, n["DELETE"])
		}
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(r.Kind.GVK())
		if err := c.Get(ctx, req.NamespacedName, obj); err == nil {
			t.Errorf("%v: the object is still there", ann)
		}
	}
}

// An observed object reads the resource and says how the spec differs,
// writing nothing; with no difference it is Ready.
func TestObserve(t *testing.T) {
	for _, tc := range []struct {
		name, value, ready, reason string
		drift                      []any
	}{
		{"same", "x", "True", "Observed", []any{}},
		{"differs", "y", "False", "Drifted", []any{"value"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, n := existingVariable(t, "x")
			r, c, req := newTestReconciler(t, variableKind(), srv.URL, map[string]any{"repo": "r1", "value": tc.value})
			ctx := context.Background()
			annotate(t, ctx, r, req, getObj(t, c, r, req), map[string]string{AnnAdoptID: "v9", AnnReconcilePolicy: PolicyObserve})
			if _, err := r.Reconcile(ctx, req); err != nil {
				t.Fatal(err)
			}
			if writes(n) != 0 {
				t.Errorf("writes = %v, want none", n)
			}
			obj := getObj(t, c, r, req)
			if s, why := readyOf(obj); s != tc.ready || why != tc.reason {
				t.Errorf("Ready = %s/%s, want %s/%s", s, why, tc.ready, tc.reason)
			}
			drift, _, _ := unstructured.NestedSlice(obj.Object, "status", DriftStatus)
			if len(drift) != len(tc.drift) || (len(drift) > 0 && drift[0] != tc.drift[0]) {
				t.Errorf("status.drift = %v, want %v", drift, tc.drift)
			}
			if id, _, _ := unstructured.NestedString(obj.Object, "status", "id"); id != "v9" {
				t.Errorf("status.id = %q, want v9", id)
			}
			if len(obj.GetFinalizers()) != 0 {
				t.Errorf("finalizers = %v: an observed object is never deleted in the API, so it holds none", obj.GetFinalizers())
			}
		})
	}
}

// An observed object with no ID to read by cannot know its resource: it
// says so and makes nothing.
func TestObserveNeedsAnID(t *testing.T) {
	srv, n := existingVariable(t, "x")
	r, c, req := newTestReconciler(t, variableKind(), srv.URL, map[string]any{"repo": "r1", "value": "x"})
	ctx := context.Background()
	annotate(t, ctx, r, req, getObj(t, c, r, req), map[string]string{AnnReconcilePolicy: PolicyObserve})
	_, _ = r.Reconcile(ctx, req)
	if writes(n) != 0 {
		t.Errorf("writes = %v, want none", n)
	}
	if s, why := readyOf(getObj(t, c, r, req)); s != "False" || why != "NotFound" {
		t.Errorf("Ready = %s/%s, want False/NotFound", s, why)
	}
}

// An adopt-id that names nothing is an error, never a create: a second
// resource beside the one meant would be the worst outcome of a move.
func TestAdoptIDNotFoundCreatesNothing(t *testing.T) {
	for _, policy := range []string{"", PolicyObserve} {
		srv, n := existingVariable(t, "x")
		r, c, req := newTestReconciler(t, variableKind(), srv.URL, map[string]any{"repo": "r1", "value": "x"})
		noWait(r)
		ctx := context.Background()
		ann := map[string]string{AnnAdoptID: "missing"}
		if policy != "" {
			ann[AnnReconcilePolicy] = policy
		}
		annotate(t, ctx, r, req, getObj(t, c, r, req), ann)
		_, _ = r.Reconcile(ctx, req)
		if writes(n) != 0 {
			t.Errorf("policy %q: writes = %v, want none", policy, n)
		}
		if s, _ := readyOf(getObj(t, c, r, req)); s != "False" {
			t.Errorf("policy %q: Ready = %q, want False", policy, s)
		}
	}
}

// A write-only field cannot be read back, so adopting a kind that has one
// would write it again: unless the object's adopt-state carries the applied
// hash of the one it took over from, which vouches that the spec is what
// was written.
func TestAdoptStateVouchesForWriteOnly(t *testing.T) {
	k := variableKind()
	k.WriteOnly = []string{"secret"}
	spec := map[string]any{"repo": "r1", "value": "x", "secret": "s"}
	hashOf := func(r *Reconciler, c client.Client, req ctrl.Request) string {
		obj := getObj(t, c, r, req)
		body, err := r.body(context.Background(), obj, spec)
		if err != nil {
			t.Fatal(err)
		}
		return bodyHash(body)
	}
	for _, tc := range []struct {
		name       string
		vouch      bool
		wantWrites int
		ready      string
		reason     string
	}{
		{"without the hash", false, 1, "False", "Unverifiable"},
		{"with the hash", true, 0, "True", "Observed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, n := existingVariable(t, "x")
			r, c, req := newTestReconciler(t, k, srv.URL, spec)
			ctx := context.Background()
			ann := map[string]string{AnnAdoptID: "v9", AnnReconcilePolicy: PolicyObserve}
			if tc.vouch {
				ann[AnnAdoptState] = `{"appliedHash":"` + hashOf(r, c, req) + `"}`
			}
			annotate(t, ctx, r, req, getObj(t, c, r, req), ann)
			if _, err := r.Reconcile(ctx, req); err != nil {
				t.Fatal(err)
			}
			if s, why := readyOf(getObj(t, c, r, req)); s != tc.ready || why != tc.reason {
				t.Errorf("observed: Ready = %s/%s, want %s/%s", s, why, tc.ready, tc.reason)
			}
			if writes(n) != 0 {
				t.Fatalf("observed: writes = %v, want none", n)
			}
			// Managed from now on.
			obj := getObj(t, c, r, req)
			a := obj.GetAnnotations()
			delete(a, AnnReconcilePolicy)
			annotate(t, ctx, r, req, obj, a)
			if _, err := r.Reconcile(ctx, req); err != nil {
				t.Fatal(err)
			}
			if writes(n) != tc.wantWrites {
				t.Errorf("managed: writes = %v, want %d", n, tc.wantWrites)
			}
			if s, _ := readyOf(getObj(t, c, r, req)); s != "True" {
				t.Errorf("managed: Ready = %q, want True", s)
			}
		})
	}
}

// An unknown reconcile policy pauses: a mistake must not write.
func TestReconcilePolicyOf(t *testing.T) {
	for in, want := range map[string]string{"": PolicyManage, "manage": PolicyManage, "observe": PolicyObserve, "pause": PolicyPause, "Pause": PolicyPause, "skip": PolicyPause} {
		obj := &unstructured.Unstructured{}
		if in != "" {
			obj.SetAnnotations(map[string]string{AnnReconcilePolicy: in})
		}
		if got := ReconcilePolicyOf(obj); got != want {
			t.Errorf("ReconcilePolicyOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// A policy value the controller does not know is never acted on: the
// object sends nothing, its deletion waits with its finalizer, and its
// status names the value. Fixed, it carries on as the value says.
func TestUnknownPolicyHolds(t *testing.T) {
	for _, tc := range []struct {
		ann         map[string]string
		fixed       map[string]string
		wantDeletes int
	}{
		{map[string]string{AnnDeletionPolicy: "abandn"}, map[string]string{AnnDeletionPolicy: DeletionPolicyAbandon}, 0},
		{map[string]string{AnnDeletionPolicy: "Delete"}, map[string]string{AnnDeletionPolicy: DeletionPolicyDelete}, 1},
		{map[string]string{AnnReconcilePolicy: "skip"}, map[string]string{AnnReconcilePolicy: PolicyManage}, 1},
		{map[string]string{AnnAdoptState: "abc"}, map[string]string{AnnAdoptState: `{"appliedHash":"x"}`}, 1},
	} {
		srv, n := existingVariable(t, "x")
		r, c, req := newTestReconciler(t, variableKind(), srv.URL, map[string]any{"repo": "r1", "value": "x"})
		ctx := context.Background()
		annotate(t, ctx, r, req, getObj(t, c, r, req), map[string]string{AnnAdoptID: "v9"})
		if _, err := r.Reconcile(ctx, req); err != nil {
			t.Fatal(err)
		}
		before := n["GET"] + writes(n)
		with := func(m map[string]string) map[string]string {
			all := map[string]string{AnnAdoptID: "v9"}
			for k, v := range m {
				all[k] = v
			}
			return all
		}
		annotate(t, ctx, r, req, getObj(t, c, r, req), with(tc.ann))
		if err := c.Delete(ctx, getObj(t, c, r, req)); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := r.Reconcile(ctx, req); err != nil {
				t.Fatalf("%v: %v", tc.ann, err)
			}
		}
		if got := n["GET"] + writes(n); got != before {
			t.Errorf("%v: calls = %d, want none", tc.ann, got-before)
		}
		obj := getObj(t, c, r, req) // still there: its deletion waits
		conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
		held := false
		for _, c := range conds {
			if m := c.(map[string]any); m["type"] == "Paused" && m["reason"] == "InvalidAnnotation" {
				held = true
			}
		}
		if !held {
			t.Errorf("%v: no Paused/InvalidAnnotation condition: %v", tc.ann, conds)
		}
		annotate(t, ctx, r, req, obj, with(tc.fixed))
		if _, err := r.Reconcile(ctx, req); err != nil {
			t.Fatalf("%v fixed: %v", tc.fixed, err)
		}
		if n["DELETE"] != tc.wantDeletes {
			t.Errorf("%v fixed: DELETE calls = %d, want %d", tc.fixed, n["DELETE"], tc.wantDeletes)
		}
		gone := &unstructured.Unstructured{}
		gone.SetGroupVersionKind(r.Kind.GVK())
		if err := c.Get(ctx, req.NamespacedName, gone); err == nil {
			t.Errorf("%v fixed: the object is still there", tc.fixed)
		}
	}
}

// AdoptAnnotations carries the ID and the applied hash, and adopt-state
// reads back what it wrote.
func TestAdoptAnnotations(t *testing.T) {
	src := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"id": "v9", "appliedHash": "h1"}}}
	ann := AdoptAnnotations(src)
	if ann[AnnAdoptID] != "v9" {
		t.Errorf("adopt-id = %q, want v9", ann[AnnAdoptID])
	}
	dst := &unstructured.Unstructured{Object: map[string]any{}}
	dst.SetAnnotations(ann)
	if h := lastApplied(dst); h != "h1" {
		t.Errorf("lastApplied = %q, want h1", h)
	}
	if got := AdoptAnnotations(&unstructured.Unstructured{Object: map[string]any{}}); len(got) != 0 {
		t.Errorf("nothing to carry: %v, want none", got)
	}
}
