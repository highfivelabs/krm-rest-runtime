// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// A lookup by what the spec sets takes one match, on whatever page, and
// none when there are two.
func TestFoundIsTheOnlyMatch(t *testing.T) {
	f, err := descriptor.Parse([]byte(`vendor: example
connection: {group: core.example.hfl.dev, version: v1alpha1, kind: Connection}
kinds:
- kind: Snapshot
  group: compute.example.hfl.dev
  version: v1alpha1
  plural: snapshots
  shape: crud
  create: {method: POST, path: /snapshots}
  read: {method: GET, path: "/snapshots/{id}"}
  delete: {method: DELETE, path: "/snapshots/{id}"}
  id:
    param: id
    from: id
    find: {method: GET, path: /snapshots, find: {list: snapshots}, match: {name: "{name}"}}
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ list, want, err string }{
		{list: `[]`},
		{list: `[{"id":"1","name":"a"},{"id":"2","name":"b"}]`, want: "1"},
		{list: `[{"id":"1","name":"a"},{"id":"3","name":"a"}]`, err: "2 at /snapshots match"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"snapshots":`+c.list+`}`)
		}))
		r := &Reconciler{Kind: &f.Kinds[0]}
		got, err := r.found(context.Background(), &rest.Client{HTTP: srv.Client(), BaseURL: srv.URL, Vendor: &rest.Vendor{Name: "example", Authorize: func(*http.Request, map[string]string) {}}},
			map[string]string{}, map[string]any{"name": "a"})
		srv.Close()
		if got != c.want || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: got %q, %v", c.list, got, err)
		}
	}
}
