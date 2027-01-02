// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
)

func parented() descriptor.Kind {
	return descriptor.Kind{
		Kind: "Item", Group: "compute.example.hfl.dev", Version: "v1alpha1", Plural: "items", Shape: descriptor.CRUD,
		Params: []descriptor.Param{{Name: "project", Field: "project"}},
		Create: &descriptor.Op{Method: "POST", Path: "/projects/{project}/items"},
		Read:   descriptor.Op{Method: "GET", Path: "/projects/{project}/items/{id}", Query: map[string]string{"zone": "{zone}"}},
		Update: &descriptor.Op{Method: "PATCH", Path: "/projects/{project}/items/{id}"},
		Delete: &descriptor.Op{Method: "DELETE", Path: "/projects/{project}/items/{id}", Query: map[string]string{"zone": "{zone}"}},
		ID:     &descriptor.ID{Param: "id", From: "id"},
	}
}

// addressed is a created Item and every request sent since, as "METHOD URI".
func addressed(t *testing.T, spec map[string]any) (*Reconciler, client.Client, ctrl.Request, *[]string) {
	t.Helper()
	return addressedAs(t, parented(), spec)
}

func addressedAs(t *testing.T, k descriptor.Kind, spec map[string]any) (*Reconciler, client.Client, ctrl.Request, *[]string) {
	t.Helper()
	var sent []string
	_, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = append(sent, r.Method+" "+r.URL.RequestURI()+" "+string(b))
		switch r.Method {
		case "POST":
			_, _ = io.WriteString(w, `{"id":"i1","name":"one"}`)
		case "GET", "PATCH":
			_, _ = io.WriteString(w, `{"id":"i1","name":"one","zone":"z1"}`)
		}
	})
	r, c, req := newTestReconciler(t, &k, srv.URL, spec)
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	sent = nil
	return r, c, req, &sent
}

func edit(t *testing.T, c client.Client, k descriptor.Kind, req ctrl.Request, value string, field ...string) {
	t.Helper()
	obj := objectOf(t, c, &k, req)
	if err := unstructured.SetNestedField(obj.Object, value, append([]string{"spec"}, field...)...); err != nil {
		t.Fatal(err)
	}
	if err := c.Update(context.Background(), obj); err != nil {
		t.Fatal(err)
	}
}

func ready(obj *unstructured.Unstructured) (status, reason, message string) {
	conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if len(conds) == 0 {
		return "", "", ""
	}
	m := conds[0].(map[string]any)
	status, _ = m["status"].(string)
	reason, _ = m["reason"].(string)
	message, _ = m["message"].(string)
	return
}

func askedFor(sent []string, method, uri string) bool {
	return slices.ContainsFunc(sent, func(s string) bool { return strings.HasPrefix(s, method+" "+uri+" ") })
}

func TestAddressFields(t *testing.T) {
	k := parented()
	if got := k.AddressFields(); !slices.Equal(got, []string{"project", "zone"}) {
		t.Fatalf("AddressFields: %v", got)
	}
	k.Delete.Query["message"] = "{message}" // says how to delete, not which
	if got := k.AddressFields(); !slices.Equal(got, []string{"project", "zone"}) {
		t.Fatalf("AddressFields with a delete's own template: %v", got)
	}
	k.Params[0].Movable = true
	if got := k.AddressFields(); !slices.Equal(got, []string{"zone"}) {
		t.Fatalf("AddressFields of a movable parent: %v", got)
	}
}

// An update after the address is edited goes where the resource is.
func TestAnEditedAddressUpdatesTheRecordedResource(t *testing.T) {
	r, c, req, sent := addressed(t, map[string]any{"project": "p1", "zone": "z1", "name": "one"})
	k, ctx := parented(), context.Background()
	if got, _, _ := unstructured.NestedStringMap(objectOf(t, c, &k, req).Object, "status", "address"); got["project"] != "p1" || got["zone"] != "z1" {
		t.Fatalf("status.address %v", got)
	}
	edit(t, c, k, req, "p2", "project")
	edit(t, c, k, req, "z2", "zone")
	edit(t, c, k, req, "two", "name")
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if !askedFor(*sent, "PATCH", "/projects/p1/items/i1") || strings.Contains(strings.Join(*sent, "\n"), "p2") || strings.Contains(strings.Join(*sent, "\n"), "z2") {
		t.Fatalf("sent %v", *sent)
	}
	status, reason, message := ready(objectOf(t, c, &k, req))
	for _, want := range []string{`spec.project is now "p2"`, `set spec.project back to "p1"`, `set spec.zone back to "z1"`} {
		if status != "False" || reason != AddressChangedReason || !strings.Contains(message, want) {
			t.Fatalf("Ready %s %s %q, want %q", status, reason, message, want)
		}
	}
	edit(t, c, k, req, "p1", "project")
	edit(t, c, k, req, "z1", "zone")
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if status, reason, message := ready(objectOf(t, c, &k, req)); status != "True" {
		t.Fatalf("set back: Ready %s %s %q", status, reason, message)
	}
}

// A delete after the address is edited deletes the resource that was made,
// also for an object from before status.address once it has been read.
func TestAnEditedAddressDeletesTheRecordedResource(t *testing.T) {
	for _, old := range []bool{false, true} {
		r, c, req, sent := addressed(t, map[string]any{"project": "p1", "zone": "z1", "name": "one"})
		k, ctx := parented(), context.Background()
		if old {
			obj := objectOf(t, c, &k, req)
			unstructured.RemoveNestedField(obj.Object, "status", "address")
			if err := c.Status().Update(ctx, obj); err != nil {
				t.Fatal(err)
			}
			if _, err := r.Reconcile(ctx, req); err != nil {
				t.Fatal(err)
			}
		}
		edit(t, c, k, req, "p2", "project")
		if err := c.Delete(ctx, objectOf(t, c, &k, req)); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Reconcile(ctx, req); err != nil {
			t.Fatal(err)
		}
		if !askedFor(*sent, "DELETE", "/projects/p1/items/i1?zone=z1") || strings.Contains(strings.Join(*sent, "\n"), "p2") {
			t.Fatalf("old %v: sent %v", old, *sent)
		}
	}
}

// A create with no answer locks the address; one the API refused does not.
func TestWhenTheAddressLocks(t *testing.T) {
	for _, c2 := range []struct {
		name   string
		status int
		want   string
	}{{"refused", http.StatusBadRequest, ""}, {"unanswered", http.StatusInternalServerError, "p1"}} {
		t.Run(c2.name, func(t *testing.T) {
			k, ctx := parented(), context.Background()
			_, srv := counting(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(c2.status) })
			r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"project": "p1", "zone": "z1"})
			_, _ = r.Reconcile(ctx, req)
			got, _, _ := unstructured.NestedString(objectOf(t, c, &k, req).Object, "status", "address", "project")
			if got != c2.want {
				t.Fatalf("status.address.project %q, want %q", got, c2.want)
			}
		})
	}
}

// A field the resource was made without is not sent once it is set.
func TestAnAddressFieldFirstSetLater(t *testing.T) {
	k, ctx := parented(), context.Background()
	k.Read.Query, k.Delete.Query = map[string]string{"in": "{zone|project}"}, nil
	r, c, req, sent := addressedAs(t, k, map[string]any{"project": "p1"})
	edit(t, c, k, req, "z2", "zone")
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(*sent, "\n"), "z2") {
		t.Fatalf("sent %v", *sent)
	}
	if _, reason, message := ready(objectOf(t, c, &k, req)); reason != AddressChangedReason || !strings.Contains(message, "remove spec.zone") {
		t.Fatalf("Ready %s %q", reason, message)
	}
}

type failsUpdate struct {
	client.Client
	fail *bool
}

func (f failsUpdate) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	if *f.fail {
		return errors.New("conflict")
	}
	return f.Client.Update(ctx, obj, opts...)
}

// An address recorded for a create that was never sent does not hold the
// spec: the correction is what is created.
func TestAnUnsentCreateLeavesNoAddress(t *testing.T) {
	var sent []string
	_, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Method+" "+r.URL.RequestURI()+" ")
		_, _ = io.WriteString(w, `{"id":"i1","name":"one"}`)
	})
	k, ctx := parented(), context.Background()
	r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"project": "wrong", "zone": "z1", "name": "one"})
	if _, err := r.Reconcile(ctx, req); err != nil { // the finalizer and the create, or only the former
		t.Fatal(err)
	}
	obj := objectOf(t, c, &k, req)
	unstructured.RemoveNestedField(obj.Object, "status")
	if err := unstructured.SetNestedMap(obj.Object, map[string]any{"project": "wrong", "zone": "z1"}, "status", AddressStatus); err != nil {
		t.Fatal(err)
	}
	if err := c.Status().Update(ctx, obj); err != nil {
		t.Fatal(err)
	}
	sent = nil
	edit(t, c, k, req, "right", "project")
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if !askedFor(sent, "POST", "/projects/right/items") || strings.Contains(strings.Join(sent, "\n"), "wrong") {
		t.Fatalf("sent %v", sent)
	}
}

// An object from before status.address is locked by the read, although the
// update after it fails.
func TestAReadLocksWhenTheUpdateFails(t *testing.T) {
	var sent []string
	_, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Method+" "+r.URL.RequestURI()+" ")
		if r.Method == "PATCH" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"id":"i1","name":"one"}`)
	})
	k, ctx := parented(), context.Background()
	r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"project": "p1", "zone": "z1", "name": "one"})
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	obj := objectOf(t, c, &k, req)
	unstructured.RemoveNestedField(obj.Object, "status", AddressStatus)
	if err := c.Status().Update(ctx, obj); err != nil {
		t.Fatal(err)
	}
	edit(t, c, k, req, "two", "name")
	_, _ = r.Reconcile(ctx, req)
	if got, _, _ := unstructured.NestedStringMap(objectOf(t, c, &k, req).Object, "status", AddressStatus); got["project"] != "p1" {
		t.Fatalf("status.address %v after %v", got, sent)
	}
}

// Naming a reference that may not be followed, and then another parent, does
// not get past the lock.
func TestARefusedReferenceKeepsTheLock(t *testing.T) {
	r, c, req, sent := addressed(t, map[string]any{"project": "p1", "zone": "z1", "name": "one"})
	k, ctx := parented(), context.Background()
	obj := objectOf(t, c, &k, req)
	unstructured.RemoveNestedField(obj.Object, "spec", "project")
	ref := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "name": "x"}
	if err := unstructured.SetNestedMap(obj.Object, ref, "spec", FieldRefs, "project"); err != nil {
		t.Fatal(err)
	}
	if err := c.Update(ctx, obj); err != nil {
		t.Fatal(err)
	}
	_, _ = r.Reconcile(ctx, req)
	obj = objectOf(t, c, &k, req)
	if got, _, _ := unstructured.NestedStringMap(obj.Object, "status", AddressStatus); got["project"] != "p1" {
		t.Fatalf("status.address %v", got)
	}
	unstructured.RemoveNestedField(obj.Object, "spec", FieldRefs)
	if err := unstructured.SetNestedField(obj.Object, "p2", "spec", "project"); err != nil {
		t.Fatal(err)
	}
	if err := c.Update(ctx, obj); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(*sent, "\n"), "p2") {
		t.Fatalf("sent %v", *sent)
	}
}

// A create whose answer was lost keeps the address it was sent to, also
// while it is being answered with adopt-id.
func TestAnAnsweredCreateKeepsItsAddress(t *testing.T) {
	for _, c2 := range []struct {
		name             string
		there, deleteNow bool
	}{{"found", true, false}, {"not found", false, false}, {"deleted", true, true}} {
		t.Run(c2.name, func(t *testing.T) {
			var sent []string
			_, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
				sent = append(sent, r.Method+" "+r.URL.RequestURI()+" ")
				switch {
				case r.Method == "POST":
					w.WriteHeader(http.StatusInternalServerError)
				case r.Method == "GET" && !c2.there:
					w.WriteHeader(http.StatusNotFound)
				default:
					_, _ = io.WriteString(w, `{"id":"i1","name":"one"}`)
				}
			})
			k, ctx := parented(), context.Background()
			r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"project": "p1", "zone": "z1", "name": "one"})
			_, _ = r.Reconcile(ctx, req)
			sent = nil
			obj := objectOf(t, c, &k, req)
			if err := unstructured.SetNestedField(obj.Object, "p2", "spec", "project"); err != nil {
				t.Fatal(err)
			}
			obj.SetAnnotations(map[string]string{AnnCreating: obj.GetAnnotations()[AnnCreating], AnnAdoptID: "i1"})
			if err := c.Update(ctx, obj); err != nil {
				t.Fatal(err)
			}
			if c2.deleteNow {
				if err := c.Delete(ctx, objectOf(t, c, &k, req)); err != nil {
					t.Fatal(err)
				}
			}
			_, _ = r.Reconcile(ctx, req)
			if all := strings.Join(sent, "\n"); strings.Contains(all, "p2") || !strings.Contains(all, "/projects/p1/items/i1") {
				t.Fatalf("sent %v", sent)
			}
			if c2.deleteNow {
				return
			}
			got, _, _ := unstructured.NestedString(objectOf(t, c, &k, req).Object, "status", AddressStatus, "project")
			if got != "p1" {
				t.Fatalf("status.address.project %q after %v", got, sent)
			}
		})
	}
}
