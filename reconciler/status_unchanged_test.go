// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"io"
	"net/http"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A sync that changes nothing writes no status, and the condition's
// transition time moves only with its status.
func TestUnchangedStatusIsNotWritten(t *testing.T) {
	k := item()
	_, srv := counting(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"id":"x1","name":"a"}`) })
	r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"name": "a"})
	ctx := context.Background()
	for range 2 {
		if _, err := r.Reconcile(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	before := objectOf(t, c, &k, req)
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if after := objectOf(t, c, &k, req); after.GetResourceVersion() != before.GetResourceVersion() {
		t.Errorf("written: %s, then %s", before.GetResourceVersion(), after.GetResourceVersion())
	}
	// Another reason, the same status: the transition time stays.
	old := "2020-01-01T00:00:00Z"
	conds, _, _ := unstructured.NestedSlice(before.Object, "status", "conditions")
	conds[0].(map[string]any)["lastTransitionTime"] = old
	_ = unstructured.SetNestedSlice(before.Object, conds, "status", "conditions")
	if err := c.Status().Update(ctx, before); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	conds, _, _ = unstructured.NestedSlice(objectOf(t, c, &k, req).Object, "status", "conditions")
	if got := conds[0].(map[string]any)["lastTransitionTime"]; got != old {
		t.Errorf("lastTransitionTime moved to %v", got)
	}
}
