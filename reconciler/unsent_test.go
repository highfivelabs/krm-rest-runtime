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

// A 307 or 308 is not followed with a create: that would send it again.
func TestRedirectedCreateIsNotSentAgain(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		k := item()
		sent, srv := counting(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/items" {
				http.Redirect(w, r, "/items/new", status)
				return
			}
			w.WriteHeader(http.StatusUnprocessableEntity)
		})
		r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"name": "a"})
		for range 3 {
			_, _ = r.Reconcile(context.Background(), req)
		}
		if _, noted := objectOf(t, c, &k, req).GetAnnotations()[AnnCreating]; !noted || sent.n["POST"] != 1 {
			t.Errorf("%d: noted %v, %v", status, noted, sent.n)
		}
	}
}

// Errors the vendor documents as refusals let the create be sent again; the
// same errors of an operation that declares none do not.
func TestDocumentedGraphQLRefusals(t *testing.T) {
	const denied = "you don't have permission to perform this action"
	for name, c := range map[string]struct {
		answer   string
		declared bool
		again    bool
	}{
		"the mutation's own errors":          {`{"data":{"create":{"thing":null,"errors":["Name has already been taken"]}}}`, true, true},
		"the same, undeclared":               {`{"data":{"create":{"thing":null,"errors":["Name has already been taken"]}}}`, false, false},
		"its own errors beside a result":     {`{"data":{"create":{"thing":{"id":"1"},"errors":["boom"]}}}`, true, false},
		"a missing right":                    {`{"data":{"create":null},"errors":[{"message":"` + denied + `"}]}`, true, true},
		"a missing right, undeclared":        {`{"data":{"create":null},"errors":[{"message":"` + denied + `"}]}`, false, false},
		"another error beside null data":     {`{"data":{"create":null},"errors":[{"message":"` + denied + `"},{"message":"timeout"}]}`, true, false},
		"a missing right beside some result": {`{"data":{"create":{"thing":null}},"errors":[{"message":"` + denied + `"}]}`, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			k := item()
			g := &descriptor.GraphQL{Operation: "Create", Query: "mutation Create { create { thing { id } errors } }", Result: "create/thing", Errors: "create/errors"}
			if c.declared {
				g.Refusals = &descriptor.Refusals{Source: "the API's documentation", Messages: []string{denied}}
			}
			k.Create = &descriptor.Op{Method: "POST", Path: "/graphql", GraphQL: g}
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
