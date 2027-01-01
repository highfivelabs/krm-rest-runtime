// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
)

func foundItem() descriptor.Kind {
	k := item()
	k.ID.Find = &descriptor.Adopt{Method: "GET", Path: "/items", Find: &descriptor.Find{List: "items"}, Match: map[string]string{"name": "{name}"}}
	return k
}

func objectOf(t *testing.T, c client.Client, k *descriptor.Kind, req ctrl.Request) *unstructured.Unstructured {
	t.Helper()
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(k.GVK())
	if err := c.Get(context.Background(), req.NamespacedName, obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

func reannotate(t *testing.T, c client.Client, k *descriptor.Kind, req ctrl.Request, name, value string) {
	t.Helper()
	obj := objectOf(t, c, k, req)
	ann := obj.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[name] = value
	obj.SetAnnotations(ann)
	if err := c.Update(context.Background(), obj); err != nil {
		t.Fatal(err)
	}
}

func condOf(obj *unstructured.Unstructured) (status, reason, message string) {
	conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if len(conds) == 0 {
		return "", "", ""
	}
	m, _ := conds[0].(map[string]any)
	status, _ = m["status"].(string)
	reason, _ = m["reason"].(string)
	message, _ = m["message"].(string)
	return status, reason, message
}

// After a create of unknown outcome, a resource holding what the spec sets
// is not taken: it may be another's. The object names it, and neither its
// sync nor its deletion touches it.
func TestMatchAfterUncertainCreateIsNotTaken(t *testing.T) {
	k := foundItem()
	there := false
	sent, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST":
			there = true // made by another meanwhile
			w.WriteHeader(http.StatusInternalServerError)
		case r.URL.Path == "/items" && there:
			_, _ = io.WriteString(w, `{"items":[{"id":"x1","name":"a"}]}`)
		case r.URL.Path == "/items":
			_, _ = io.WriteString(w, `{"items":[]}`)
		default:
			_, _ = io.WriteString(w, `{"id":"x1","name":"a"}`)
		}
	})
	r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"name": "a"})
	ctx := context.Background()
	for range 3 {
		_, _ = r.Reconcile(ctx, req)
	}
	obj := objectOf(t, c, &k, req)
	id, _, _ := unstructured.NestedString(obj.Object, "status", "id")
	status, reason, msg := condOf(obj)
	if id != "" || status != "False" || reason != CreateUnknownReason || !strings.Contains(msg, AnnAdoptID+`: "x1"`) {
		t.Fatalf("id %q, Ready=%s %s: %s", id, status, reason, msg)
	}
	if err := c.Delete(ctx, obj); err != nil {
		t.Fatal(err)
	}
	_, _ = r.Reconcile(ctx, req)
	obj = objectOf(t, c, &k, req)
	if _, _, msg := condOf(obj); !strings.Contains(msg, "x1") {
		t.Fatalf("the deletion does not name it: %s", msg)
	}
	if sent.n["DELETE"] != 0 || sent.n["POST"] != 1 {
		t.Fatalf("%v", sent.n)
	}
	// A person says it is the object's.
	reannotate(t, c, &k, req, AnnAdoptID, "x1")
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if sent.n["DELETE"] != 1 {
		t.Fatalf("%v", sent.n)
	}
}

// A create that was accepted and answered no ID is looked for again at once,
// for as long as a read that finds nothing is.
func TestAcceptedCreateIsLookedForAgain(t *testing.T) {
	k := foundItem()
	k.ID.Find.Unique = "the API's documentation"
	made, lists := false, 0
	sent, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST":
			made = true
			_, _ = io.WriteString(w, `{}`)
		case r.URL.Path == "/items":
			if made {
				lists++
			}
			if lists < 3 {
				_, _ = io.WriteString(w, `{"items":[]}`)
				return
			}
			_, _ = io.WriteString(w, `{"items":[{"id":"x1","name":"a"}]}`)
		default:
			_, _ = io.WriteString(w, `{"id":"x1","name":"a"}`)
		}
	})
	r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"name": "a"})
	r.Wait = func(context.Context, time.Duration) error { return nil }
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if status, reason, msg := condOf(objectOf(t, c, &k, req)); status != "True" || sent.n["POST"] != 1 {
		t.Fatalf("Ready=%s %s: %s, %v", status, reason, msg, sent.n)
	}
}

// The message of an unresolved create does not say it was sent, and says when
// the note may be removed.
func TestUnknownCreateMessage(t *testing.T) {
	for _, want := range []string{"may have been sent", "can no longer finish", AnnAdoptID, AnnCreating} {
		if !strings.Contains(errCreateUnknown.Error(), want) {
			t.Errorf("%q lacks %q", errCreateUnknown, want)
		}
	}
}

// An accepted create with no ID takes the one match only where the vendor
// holds no two alike; else the match may be another's.
func TestAcceptedCreateTakesOnlyAUniqueMatch(t *testing.T) {
	for _, unique := range []string{"", "the API's documentation"} {
		k := foundItem()
		k.ID.Find.Unique = unique
		made, listed := false, false
		sent, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == "POST":
				made = true
				_, _ = io.WriteString(w, `{}`)
			case r.URL.Path == "/items" && made && listed:
				_, _ = io.WriteString(w, `{"items":[{"id":"x1","name":"a"}]}`)
			case r.URL.Path == "/items":
				_, _ = io.WriteString(w, `{"items":[]}`)
			default:
				_, _ = io.WriteString(w, `{"id":"x1","name":"a"}`)
			}
		})
		r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"name": "a"})
		r.Wait = func(context.Context, time.Duration) error { return nil }
		ctx := context.Background()
		_, _ = r.Reconcile(ctx, req) // accepted, and not listed in time
		listed = true
		_, _ = r.Reconcile(ctx, req)
		obj := objectOf(t, c, &k, req)
		id, _, _ := unstructured.NestedString(obj.Object, "status", "id")
		status, reason, msg := condOf(obj)
		if unique == "" && (id != "" || reason != CreateUnknownReason || !strings.Contains(msg, AnnAdoptID+`: "x1"`)) ||
			unique != "" && (id != "x1" || status != "True" || len(obj.GetAnnotations()) != 0) || sent.n["POST"] != 1 {
			t.Errorf("unique %q: id %q, Ready=%s %s: %s, %v %v", unique, id, status, reason, msg, obj.GetAnnotations(), sent.n)
		}
	}
}

// A unique match of an accepted create is recorded before it is deleted.
func TestDeletionRecordsTheUniqueMatchFirst(t *testing.T) {
	k := foundItem()
	k.ID.Find.Unique = "the API's documentation"
	var c client.Client
	var req ctrl.Request
	recorded, listed := "", false
	sent, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST":
			_, _ = io.WriteString(w, `{}`)
		case r.Method == "DELETE":
			recorded, _, _ = unstructured.NestedString(objectOf(t, c, &k, req).Object, "status", "id")
		case listed:
			_, _ = io.WriteString(w, `{"items":[{"id":"x1","name":"a"}]}`)
		default:
			_, _ = io.WriteString(w, `{"items":[]}`)
		}
	})
	var r *Reconciler
	r, c, req = newTestReconciler(t, &k, srv.URL, map[string]any{"name": "a"})
	r.Wait = func(context.Context, time.Duration) error { return nil }
	ctx := context.Background()
	_, _ = r.Reconcile(ctx, req)
	listed = true
	if err := c.Delete(ctx, objectOf(t, c, &k, req)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if sent.n["DELETE"] != 1 || recorded != "x1" {
		t.Fatalf("%v, recorded %q", sent.n, recorded)
	}
}
