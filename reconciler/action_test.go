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
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
)

// A droplet, as DigitalOcean changes it: no update; a resize is POST
// .../actions {"type": "resize"}, after a power_off made only while the
// droplet is active and before a power_on; each answers an action, read at
// /v2/actions/{id} until completed. A change to a field no action applies
// is drift only re-creating applies, as for any kind with no update.
func TestActions(t *testing.T) {
	await := &descriptor.Await{ID: "action/id", Path: "/v2/actions/{id}", Status: "action/status", Done: []string{"completed"}, Failed: []string{"errored"}}
	k := &descriptor.Kind{
		Kind: "Droplet", Group: "compute.example.hfl.dev", Version: "v1alpha1", Plural: "droplets",
		Shape:    descriptor.CRUD,
		Create:   &descriptor.Op{Method: "POST", Path: "/v2/droplets"},
		Read:     descriptor.Op{Method: "GET", Path: "/v2/droplets/{droplet_id}"},
		Delete:   &descriptor.Op{Method: "DELETE", Path: "/v2/droplets/{droplet_id}"},
		ID:       &descriptor.ID{Param: "droplet_id", From: "id"},
		Envelope: "droplet",
		Actions: []descriptor.Action{{
			Fields: []string{"size"},
			Calls: []descriptor.Op{
				{Method: "POST", Path: "/v2/droplets/{droplet_id}/actions", Body: map[string]any{"type": "power_off"}, When: map[string]string{"status": "active"}, Await: await},
				{Method: "POST", Path: "/v2/droplets/{droplet_id}/actions", Request: map[string]any{"type": "resize", "size": "{size}"}, Await: await},
				{Method: "POST", Path: "/v2/droplets/{droplet_id}/actions", Body: map[string]any{"type": "power_on"}, When: map[string]string{"status": "active"}, Await: await},
			},
		}},
	}
	if err := parseKind(t, k); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var calls []string
	droplet := map[string]any{}
	reads := 0 // reads of the current action
	actionEnd := "completed"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		data, _ := io.ReadAll(req.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		calls = append(calls, strings.TrimSpace(req.Method+" "+req.URL.Path+" "+string(data)))
		switch {
		case req.Method == "POST" && req.URL.Path == "/v2/droplets":
			droplet = body
			droplet["id"] = 7
			droplet["status"] = "active"
		case req.Method == "POST" && strings.HasSuffix(req.URL.Path, "/actions"):
			if body["type"] == "resize" {
				droplet["size"] = body["size"]
			}
			reads = 0
			_ = json.NewEncoder(w).Encode(map[string]any{"action": map[string]any{"id": 99, "status": "in-progress"}})
			return
		case req.URL.Path == "/v2/actions/99":
			reads++
			st := "in-progress"
			if reads > 1 {
				st = actionEnd
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"action": map[string]any{"id": 99, "status": st}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"droplet": droplet})
	}))
	defer srv.Close()
	r, c, req := newTestReconciler(t, k, srv.URL, map[string]any{"name": "web-1", "size": "s-1vcpu-1gb"})
	waited := 0
	r.Wait = func(context.Context, time.Duration) error { waited++; return nil }
	ctx := context.Background()
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	set := func(field string, v any) {
		t.Helper()
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(k.GVK())
		if err := c.Get(ctx, req.NamespacedName, obj); err != nil {
			t.Fatal(err)
		}
		_ = unstructured.SetNestedField(obj.Object, v, "spec", field)
		if err := c.Update(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	writes := func() string {
		var out []string
		for _, cl := range calls {
			if !strings.HasPrefix(cl, "GET") {
				out = append(out, cl)
			}
		}
		return strings.Join(out, "\n")
	}

	// Resize an active droplet: off, resize, on, each awaited.
	set("size", "s-2vcpu-2gb")
	calls = nil
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	want := `POST /v2/droplets/7/actions {"type":"power_off"}
POST /v2/droplets/7/actions {"size":"s-2vcpu-2gb","type":"resize"}
POST /v2/droplets/7/actions {"type":"power_on"}`
	if got := writes(); got != want {
		t.Fatalf("resize:\n%s\nwant\n%s", got, want)
	}
	if waited != 3 {
		t.Fatalf("waited %d times, want once per action (each read in progress once)", waited)
	}
	if droplet["size"] != "s-2vcpu-2gb" {
		t.Fatalf("size %v", droplet["size"])
	}

	// In sync: nothing is sent.
	calls = nil
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if got := writes(); got != "" {
		t.Fatalf("resync wrote: %s", got)
	}

	// A droplet that is off: the resize alone.
	droplet["status"] = "off"
	set("size", "s-4vcpu-8gb")
	calls = nil
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if got := writes(); got != `POST /v2/droplets/7/actions {"size":"s-4vcpu-8gb","type":"resize"}` {
		t.Fatalf("resize while off: %s", got)
	}

	// An action that errors fails the sync, naming the field.
	actionEnd = "errored"
	set("size", "s-8vcpu-16gb")
	if _, err := r.Reconcile(ctx, req); err == nil || !strings.Contains(err.Error(), "spec.size") || !strings.Contains(err.Error(), "errored") {
		t.Fatalf("errored action: %v", err)
	}
	actionEnd = "completed"

	// A field no action applies, on a kind with no update: drift.
	set("size", droplet["size"])
	set("name", "web-2")
	if _, err := r.Reconcile(ctx, req); err == nil || !strings.Contains(err.Error(), "spec.name") {
		t.Fatalf("name change with no update: %v", err)
	}
}

// What a kind's actions may hold.
func TestActionsValidate(t *testing.T) {
	base := func() *descriptor.Kind {
		return &descriptor.Kind{
			Kind: "Droplet", Group: "compute.example.hfl.dev", Version: "v1alpha1", Plural: "droplets",
			Shape:  descriptor.CRUD,
			Create: &descriptor.Op{Method: "POST", Path: "/v2/droplets"},
			Read:   descriptor.Op{Method: "GET", Path: "/v2/droplets/{droplet_id}"},
			Delete: &descriptor.Op{Method: "DELETE", Path: "/v2/droplets/{droplet_id}"},
			ID:     &descriptor.ID{Param: "droplet_id", From: "id"},
		}
	}
	call := descriptor.Op{Method: "POST", Path: "/v2/droplets/{droplet_id}/actions", Request: map[string]any{"type": "resize", "size": "{size}"}}
	for name, tc := range map[string]struct {
		edit func(k *descriptor.Kind)
		want string
	}{
		"no fields": {func(k *descriptor.Kind) { k.Actions = []descriptor.Action{{Calls: []descriptor.Op{call}}} }, "needs fields and calls"},
		"field twice": {func(k *descriptor.Kind) {
			k.Actions = []descriptor.Action{{Fields: []string{"size"}, Calls: []descriptor.Op{call}}, {Fields: []string{"size"}, Calls: []descriptor.Op{call}}}
		}, "in another action"},
		"unknown param": {func(k *descriptor.Kind) {
			c := call
			c.Path = "/v2/x/{nope}/actions"
			k.Actions = []descriptor.Action{{Fields: []string{"size"}, Calls: []descriptor.Op{c}}}
		}, "no param fills {nope}"},
		"bad await": {func(k *descriptor.Kind) {
			c := call
			c.Await = &descriptor.Await{ID: "action/id", Path: "/v2/actions", Status: "action/status", Done: []string{"completed"}}
			k.Actions = []descriptor.Action{{Fields: []string{"size"}, Calls: []descriptor.Op{c}}}
		}, "await needs"},
		"when on delete": {func(k *descriptor.Kind) { k.Delete.When = map[string]string{"status": "off"} }, "when is for an action's call"},
		"await on create": {func(k *descriptor.Kind) {
			k.Create.Await = &descriptor.Await{ID: "a", Path: "/a/{id}", Status: "s", Done: []string{"d"}}
		}, "await is for an action's call"},
	} {
		k := base()
		tc.edit(k)
		if err := parseKind(t, k); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	k := base()
	k.Actions = []descriptor.Action{{Fields: []string{"size"}, Calls: []descriptor.Op{call}}}
	if err := parseKind(t, k); err != nil {
		t.Fatalf("valid: %v", err)
	}
}
