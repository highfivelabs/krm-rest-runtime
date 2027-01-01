// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// methodCounts is a fake API that counts the requests of each method.
type methodCounts struct {
	mu sync.Mutex
	n  map[string]int
}

func counting(t *testing.T, h func(w http.ResponseWriter, r *http.Request)) (*methodCounts, *httptest.Server) {
	c := &methodCounts{n: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.n[r.Method]++
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return c, srv
}

func item() descriptor.Kind {
	return descriptor.Kind{
		Kind: "Item", Group: "compute.example.hfl.dev", Version: "v1alpha1", Plural: "items", Shape: descriptor.CRUD,
		Create: &descriptor.Op{Method: "POST", Path: "/items"},
		Read:   descriptor.Op{Method: "GET", Path: "/items/{id}"},
		Delete: &descriptor.Op{Method: "DELETE", Path: "/items/{id}"},
		ID:     &descriptor.ID{Param: "id", From: "id"},
	}
}

// A token whose Secret cannot be written is revoked, not left live while the
// next sync makes another.
func TestUnwritableTokenIsRevoked(t *testing.T) {
	k := rotatingToken()
	live := 0
	sent, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "POST":
			live++
			_, _ = io.WriteString(w, `{"id":"t1","token":"glc_x"}`)
		case "DELETE":
			live--
		case "GET":
			_, _ = io.WriteString(w, `{"id":"t1"}`)
		}
	})
	r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"region": "us", "name_prefix": "ci", "expire_after": "24h",
		"early_rotation_window": "1h", "writeSecretRef": map[string]any{"name": "taken"}})
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "taken"}}); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		_, _ = r.Reconcile(ctx, req)
		if live != 0 {
			t.Fatalf("%d tokens are live and in no Secret", live)
		}
	}
	if sent.n["POST"] == 0 {
		t.Fatal("no token was made, so nothing was tested")
	}
}

// An adopt-id naming nothing creates nothing, at the first sync or a later one.
func TestAbsentAdoptIDNeverCreates(t *testing.T) {
	k := item()
	made, srv := counting(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
	r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"name": "a"})
	ctx := context.Background()
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(k.GVK())
	if err := c.Get(ctx, req.NamespacedName, obj); err != nil {
		t.Fatal(err)
	}
	obj.SetAnnotations(map[string]string{AnnAdoptID: "nothing"})
	if err := c.Update(ctx, obj); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		_, _ = r.Reconcile(ctx, req)
	}
	if n := made.n["POST"]; n != 0 {
		t.Fatalf("%d creates", n)
	}
}

// A create whose answer does not say it did nothing is sent once.
func TestUnclearCreateIsSentOnce(t *testing.T) {
	for name, answer := range map[string]func(http.ResponseWriter, *http.Request){
		"503 with Retry-After": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
		},
		"a redirect to what is not there": func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" {
				http.Redirect(w, r, "/items/new", http.StatusSeeOther)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		},
	} {
		t.Run(name, func(t *testing.T) {
			k := item()
			made, srv := counting(t, answer)
			r, _, req := newTestReconciler(t, &k, srv.URL, map[string]any{"name": "a"})
			for range 3 {
				_, _ = r.Reconcile(context.Background(), req)
			}
			if n := made.n["POST"]; n != 1 {
				t.Fatalf("%d creates", n)
			}
		})
	}
}

// A list longer than is followed does not say that what was not found is gone.
func TestTruncatedListIsNotGone(t *testing.T) {
	_, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", `<http://`+r.Host+`/teams?page=next>; rel="next"`)
		_, _ = io.WriteString(w, `[]`)
	})
	k := &descriptor.Kind{Kind: "Team", Read: descriptor.Op{Method: "GET", Path: "/teams", Find: &descriptor.Find{Field: "slug"}}}
	_, err := FindPaged(context.Background(), &rest.Client{HTTP: srv.Client(), BaseURL: srv.URL,
		Vendor: &rest.Vendor{Name: "example", Authorize: func(*http.Request, map[string]string) {}}}, k, "/teams", "z")
	if err == nil || errors.Is(err, rest.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

// adopt-id set after a create of unknown outcome answers it; one already
// there when the create was sent does not.
func TestCreatePendingWithAdoptID(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{}}
	obj.SetAnnotations(map[string]string{AnnAdoptID: "old"})
	ann := obj.GetAnnotations()
	ann[AnnCreating] = noteOf(obj)
	obj.SetAnnotations(ann)
	if !createPending(obj) {
		t.Error("a create sent beside an adopt-id is not held")
	}
	ann[AnnAdoptID] = "what-it-made"
	obj.SetAnnotations(ann)
	if createPending(obj) {
		t.Error("a new adopt-id does not answer the create")
	}
}

// A deletion with a create outstanding looks for what the spec sets, not for
// any element that sets nothing, and deletes neither.
func TestDeletionDoesNotTakeAnUnnamedElement(t *testing.T) {
	k := item()
	k.ID.Find = &descriptor.Adopt{Method: "GET", Path: "/items", Find: &descriptor.Find{List: "items"}, Match: map[string]string{"name": "{name}"}}
	var deleted []string
	_, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			deleted = append(deleted, r.URL.Path)
			return
		}
		_, _ = io.WriteString(w, `{"items":[{"id":"theirs"},{"id":"ours","name":"a"}]}`)
	})
	r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"name": "a"})
	ctx := context.Background()
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(k.GVK())
	if err := c.Get(ctx, req.NamespacedName, obj); err != nil {
		t.Fatal(err)
	}
	obj.SetAnnotations(map[string]string{AnnCreating: ""})
	obj.SetFinalizers([]string{r.finalizer()})
	if err := c.Update(ctx, obj); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, obj); err != nil {
		t.Fatal(err)
	}
	_, err := r.Reconcile(ctx, req)
	if err == nil || !strings.Contains(err.Error(), "ours") || strings.Contains(err.Error(), "theirs") || len(deleted) != 0 {
		t.Fatalf("deleted %v: %v", deleted, err)
	}
}
