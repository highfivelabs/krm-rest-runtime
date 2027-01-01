// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

// watchOnly hides that a fake client's watch cannot stream its first list.
type watchOnly struct{ toolscache.ListerWatcher }

func (watchOnly) IsWatchListSemanticsUnSupported() bool { return true }

// running runs r as a controller, fed by a watch of its kind through the
// events SetupWithManager queues, and counts the writes it makes of objects.
func running(t *testing.T, r *Reconciler, c client.Client) *atomic.Int32 {
	t.Helper()
	wc := c.(client.WithWatch)
	writes := &atomic.Int32{}
	r.Client = interceptor.NewClient(wc, interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
			writes.Add(1)
			return c.Update(ctx, o, opts...)
		},
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, o client.Object, opts ...client.SubResourceUpdateOption) error {
			writes.Add(1)
			return c.SubResource(sub).Update(ctx, o, opts...)
		},
	})
	list := func() *unstructured.UnstructuredList {
		l := &unstructured.UnstructuredList{}
		l.SetGroupVersionKind(r.Kind.GVK().GroupVersion().WithKind(r.Kind.Kind + "List"))
		return l
	}
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(r.Kind.GVK())
	inf := toolscache.NewSharedIndexInformer(watchOnly{&toolscache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, _ metav1.ListOptions) (runtime.Object, error) {
			l := list()
			return l, wc.List(ctx, l)
		},
		WatchFuncWithContext: func(ctx context.Context, _ metav1.ListOptions) (watch.Interface, error) {
			return wc.Watch(ctx, list())
		},
	}}, u, 0, toolscache.Indexers{})
	skip := true
	ctl, err := controller.NewUnmanaged("events-test", controller.Options{Reconciler: r, SkipNameValidation: &skip})
	if err != nil {
		t.Fatal(err)
	}
	if err := ctl.Watch(&source.Informer{Informer: inf, Handler: &handler.EnqueueRequestForObject{}, Predicates: []predicate.Predicate{r.events()}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go inf.Run(ctx.Done())
	go func() { defer close(done); _ = ctl.Start(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return writes
}

// A refused create is not sent again by the controller's own writes of the
// object, nor is the object written on and on while the API's rate limit
// holds it back.
func TestOwnWritesDoNotRequeue(t *testing.T) {
	for name, status := range map[string]int{"refused": http.StatusUnprocessableEntity, "rate limited": http.StatusTooManyRequests} {
		t.Run(name, func(t *testing.T) {
			k := item()
			sent, srv := counting(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(status)
			})
			r, c, _ := newTestReconciler(t, &k, srv.URL, map[string]any{"name": "a"})
			writes := running(t, r, c)
			time.Sleep(time.Second)
			sent.mu.Lock()
			defer sent.mu.Unlock()
			// The finalizer, the note and its removal, and the status.
			if n := writes.Load(); sent.n["POST"] != 1 || n > 4 {
				t.Errorf("%d POSTs, %d writes", sent.n["POST"], n)
			}
		})
	}
}

// What anyone else changes still queues the object, the removal of the note
// of a create by a person included.
func TestEvents(t *testing.T) {
	k := item()
	r := &Reconciler{Kind: &k}
	base := func() *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"name": "a"}}}
		u.SetGroupVersionKind(k.GVK())
		u.SetResourceVersion("1")
		u.SetFinalizers([]string{r.finalizer()})
		u.SetAnnotations(map[string]string{AnnCreating: ""})
		return u
	}
	unknown := func(u *unstructured.Unstructured) {
		u.Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "reason": CreateUnknownReason}}}
	}
	annotate := func(k, v string) func(*unstructured.Unstructured) {
		return func(u *unstructured.Unstructured) {
			a := u.GetAnnotations()
			a[k] = v
			u.SetAnnotations(a)
		}
	}
	noNote := func(u *unstructured.Unstructured) { u.SetAnnotations(nil) }
	for name, c := range map[string]struct {
		before, change func(*unstructured.Unstructured)
		queued         bool
	}{
		"status":            {nil, unknown, false},
		"accepted":          {nil, annotate(AnnAccepted, "true"), false},
		"note removed":      {nil, noNote, false},
		"note, by a person": {unknown, noNote, true},
		"finalizer added":   {func(u *unstructured.Unstructured) { u.SetFinalizers(nil) }, func(u *unstructured.Unstructured) { u.SetFinalizers([]string{r.finalizer()}) }, false},
		"finalizer removed": {nil, func(u *unstructured.Unstructured) { u.SetFinalizers(nil) }, true},
		"spec":              {nil, func(u *unstructured.Unstructured) { u.Object["spec"] = map[string]any{"name": "b"} }, true},
		"adopt-id":          {nil, annotate(AnnAdoptID, "x"), true},
		"labels":            {nil, func(u *unstructured.Unstructured) { u.SetLabels(map[string]string{"a": "b"}) }, true},
		"deletion": {nil, func(u *unstructured.Unstructured) {
			now := metav1.Now()
			u.SetDeletionTimestamp(&now)
		}, true},
		"resync": {nil, nil, true},
	} {
		old := base()
		if c.before != nil {
			c.before(old)
		}
		now := old.DeepCopy()
		if c.change != nil {
			c.change(now)
			now.SetResourceVersion("2")
		}
		if got := r.events().Update(event.UpdateEvent{ObjectOld: old, ObjectNew: now}); got != c.queued {
			t.Errorf("%s: queued %v", name, got)
		}
	}
}

// A create the update finishes is looked at again soon: no event of the
// status write brings the object back.
func TestCreatedIsLookedAtSoon(t *testing.T) {
	k := item()
	_, srv := counting(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"id":"x1","name":"a"}`) })
	r, _, req := newTestReconciler(t, &k, srv.URL, map[string]any{"name": "a"})
	res, err := r.Reconcile(context.Background(), req)
	if err != nil || res.RequeueAfter <= 0 || res.RequeueAfter > RefRetry {
		t.Fatalf("%v %v", res, err)
	}
}
