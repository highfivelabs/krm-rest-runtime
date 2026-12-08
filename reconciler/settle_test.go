// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
)

// A droplet's create answers status new; it is Ready only once a read
// says active, and is read again meanwhile with nothing sent. errored
// fails the sync.
func TestSettle(t *testing.T) {
	k := &descriptor.Kind{
		Kind: "Droplet", Group: "compute.example.hfl.dev", Version: "v1alpha1", Plural: "droplets",
		Shape:    descriptor.CRUD,
		Create:   &descriptor.Op{Method: "POST", Path: "/v2/droplets"},
		Read:     descriptor.Op{Method: "GET", Path: "/v2/droplets/{droplet_id}"},
		Delete:   &descriptor.Op{Method: "DELETE", Path: "/v2/droplets/{droplet_id}"},
		ID:       &descriptor.ID{Param: "droplet_id", From: "id"},
		Envelope: "droplet",
		Settle:   &descriptor.Settle{Field: "status", Ready: []string{"active"}, Failed: []string{"errored"}},
	}
	if err := parseKind(t, k); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var writes []string
	droplet := map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		data, _ := io.ReadAll(req.Body)
		if req.Method != "GET" {
			writes = append(writes, req.Method+" "+req.URL.Path)
		}
		if req.Method == "POST" {
			_ = json.Unmarshal(data, &droplet)
			droplet["id"] = 7
			droplet["status"] = "new"
			w.WriteHeader(http.StatusAccepted)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"droplet": droplet})
	}))
	defer srv.Close()
	r, c, req := newTestReconciler(t, k, srv.URL, map[string]any{"name": "web-1"})
	ctx := context.Background()
	cond := func() (string, string) {
		t.Helper()
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(k.GVK())
		if err := c.Get(ctx, req.NamespacedName, obj); err != nil {
			t.Fatal(err)
		}
		conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
		m := conds[0].(map[string]any)
		return m["status"].(string), m["reason"].(string)
	}

	res, err := r.Reconcile(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if st, reason := cond(); st != "False" || reason != SettlingReason || res.RequeueAfter != SettleRetry {
		t.Fatalf("after create: %s %s, requeue %v", st, reason, res.RequeueAfter)
	}
	// Still new: read again, nothing sent.
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if len(writes) != 1 {
		t.Fatalf("writes %v, want the create alone", writes)
	}
	droplet["status"] = "active"
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if st, _ := cond(); st != "True" {
		t.Fatalf("active: Ready %s", st)
	}
	droplet["status"] = "errored"
	if _, err := r.Reconcile(ctx, req); err == nil || !strings.Contains(err.Error(), "status is errored") {
		t.Fatalf("errored: %v", err)
	}
}

func TestSettleValidate(t *testing.T) {
	for name, tc := range map[string]struct {
		s    *descriptor.Settle
		want string
	}{
		"no ready":    {&descriptor.Settle{Field: "status"}, "settle needs field and ready"},
		"bad timeout": {&descriptor.Settle{Field: "status", Ready: []string{"active"}, Timeout: "soon"}, "not a positive Go duration"},
	} {
		k := &descriptor.Kind{
			Kind: "Droplet", Group: "compute.example.hfl.dev", Version: "v1alpha1", Plural: "droplets", Shape: descriptor.CRUD,
			Create: &descriptor.Op{Method: "POST", Path: "/v2/droplets"}, Read: descriptor.Op{Method: "GET", Path: "/v2/droplets/{droplet_id}"},
			Delete: &descriptor.Op{Method: "DELETE", Path: "/v2/droplets/{droplet_id}"}, ID: &descriptor.ID{Param: "droplet_id", From: "id"},
			Settle: tc.s,
		}
		if err := parseKind(t, k); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}
