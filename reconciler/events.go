// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"maps"
	"reflect"
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

// events is which changes of an object queue it. The controller writes the
// object itself (its status, its finalizer, the note of a create), and a
// write of its own that queued it again would send a refused create at once,
// for ever, whatever backoff the reconcile asked for. So an update that
// changed nothing else queues nothing. Everything the controller waits for it
// asks for itself, with RequeueAfter or an error.
func (r *Reconciler) events() predicate.Predicate {
	return predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		old, ok := e.ObjectOld.(*unstructured.Unstructured)
		now, ok2 := e.ObjectNew.(*unstructured.Unstructured)
		if !ok || !ok2 {
			return true
		}
		if old.GetResourceVersion() == now.GetResourceVersion() {
			return true // a periodic resync of the cache
		}
		if removedByAPerson(old, now) {
			return true
		}
		return !reflect.DeepEqual(r.others(old, now), r.others(now, now))
	}}
}

// removedByAPerson: the note of a create is gone from an object that said its
// outcome was unknown, which is what a person is told to do. The controller
// takes a note off an object in that state only once the create is recorded.
func removedByAPerson(old, now client.Object) bool {
	_, had := old.GetAnnotations()[AnnCreating]
	_, has := now.GetAnnotations()[AnnCreating]
	u, ok := old.(*unstructured.Unstructured)
	if !had || has || !ok {
		return false
	}
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	return slices.ContainsFunc(conds, func(c any) bool {
		m, _ := c.(map[string]any)
		return m != nil && m["type"] == "Ready" && m["reason"] == CreateUnknownReason
	})
}

// others is obj less what the controller writes: status, resourceVersion,
// managedFields, its own annotations, and its finalizer where now has it (its
// removal still shows, as adding it does not).
func (r *Reconciler) others(obj, now *unstructured.Unstructured) map[string]any {
	o := runtime.DeepCopyJSON(obj.Object)
	delete(o, "status")
	u := &unstructured.Unstructured{Object: o}
	u.SetResourceVersion("")
	u.SetManagedFields(nil)
	ann := maps.Clone(u.GetAnnotations())
	delete(ann, AnnCreating)
	delete(ann, AnnAccepted)
	if len(ann) == 0 {
		ann = nil
	}
	u.SetAnnotations(ann)
	if slices.Contains(now.GetFinalizers(), r.finalizer()) {
		f := slices.DeleteFunc(slices.Clone(u.GetFinalizers()), func(s string) bool { return s == r.finalizer() })
		if len(f) == 0 {
			f = nil
		}
		u.SetFinalizers(f)
	}
	return u.Object
}
