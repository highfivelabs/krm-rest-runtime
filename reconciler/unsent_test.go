// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A dial that fails after a POST was sent says nothing of what the POST did.
func TestDialErrorAfterRedirectKeepsTheNote(t *testing.T) {
	k := item()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = srv.Listener.Close()
		w.Header().Set("Connection", "close")
		w.Header().Set("Location", "/items/new")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"name": "a"})
	_, err := r.Reconcile(context.Background(), req)
	if _, ok := objectOf(t, c, &k, req).GetAnnotations()[AnnCreating]; !ok {
		t.Fatalf("the note is gone after %v", err)
	}
}
