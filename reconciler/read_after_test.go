// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

func TestReadAfterUpdatePreservesSuccessfulWrite(t *testing.T) {
	k := &descriptor.Kind{
		Read:   descriptor.Op{Method: http.MethodGet, Path: "/items/{id}"},
		Update: &descriptor.Op{Method: http.MethodPost, Path: "/items/{id}/versions", ReadAfter: true},
	}
	for _, test := range []struct {
		name    string
		status  int
		version string
	}{
		{name: "reads the resource", status: http.StatusOK, version: "new"},
		{name: "preserves the applied update if reading fails", status: http.StatusBadRequest, version: "old"},
	} {
		t.Run(test.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("POST /items/item/versions", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"new"}`))
			})
			mux.HandleFunc("GET /items/item", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(`{"id":"item","latest_version_id":"new"}`))
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			api := rest.New(&rest.Vendor{Name: "example"}, server.URL, nil)
			r := &Reconciler{Kind: k}
			current := map[string]any{"id": "item", "latest_version_id": "old"}
			got, action, err := r.put(context.Background(), api, map[string]string{"id": "item"}, nil, "updated", current)
			if err != nil || action != "updated" || got["id"] != "item" || got["latest_version_id"] != test.version {
				t.Fatalf("update = %v, %s, %v; want the item with version %q", got, action, err, test.version)
			}
		})
	}
}
