// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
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

// Only an answer that shows a GraphQL mutation never ran lets it be sent
// again.
func TestGraphQLCreateIsSentAgainOnlyWhenNotRun(t *testing.T) {
	for name, c := range map[string]struct {
		answer string
		again  bool
	}{
		"an execution error, data null":   {answer: `{"data":null,"errors":[{"message":"boom"}]}`},
		"an execution error, null result": {answer: `{"data":{"create":null},"errors":[{"message":"boom"}]}`},
		"not found":                       {answer: `{"data":{"create":null},"errors":[{"type":"NOT_FOUND","message":"no"}]}`},
		"the mutation's own errors":       {answer: `{"data":{"create":{"thing":null,"errors":["boom"]}}}`},
		"refused before it ran":           {answer: `{"errors":[{"message":"Field 'x' doesn't exist"}]}`, again: true},
	} {
		t.Run(name, func(t *testing.T) {
			k := item()
			k.Create = &descriptor.Op{Method: "POST", Path: "/graphql", GraphQL: &descriptor.GraphQL{
				Operation: "Create", Query: "mutation Create { create { thing { id } errors } }", Result: "create/thing", Errors: "create/errors"}}
			sent, srv := counting(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, c.answer) })
			r, _, req := newTestReconciler(t, &k, srv.URL, map[string]any{"name": "a"})
			for range 3 {
				_, _ = r.Reconcile(context.Background(), req)
			}
			if n := sent.n["POST"]; (n > 1) != c.again {
				t.Fatalf("%d creates", n)
			}
		})
	}
}
