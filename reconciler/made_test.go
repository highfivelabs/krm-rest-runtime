// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"cmp"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
)

// A delete that sends the spec names what was made, however the ID comes from
// it, and is not sent where that cannot be told.
func TestDeleteNamesWhatWasMade(t *testing.T) {
	type m = map[string]any
	members := m{"members": []any{"{member_id}"}}
	for _, c := range []struct {
		name, from, param, id string
		request               m
		sendBody              bool
		spec                  m
		want                  m
		refused               bool
	}{
		{name: "a template", from: "{member_id}", id: "amy", request: members,
			spec: m{"member_id": "bob"}, want: m{"members": []any{"amy"}}},
		{name: "a template with text around", from: "user-{number}", id: "user-7", request: m{"n": "{number}"},
			spec: m{"number": int64(8)}, want: m{"n": json.Number("7")}},
		{name: "two fields", from: "{team}/{user}", id: "a/amy", request: m{"t": "{team}", "u": "{user}"},
			spec: m{"team": "b", "user": "bob"}, want: m{"t": "a", "u": "amy"}},
		{name: "a field removed", from: "{member_id}", id: "amy", request: members,
			spec: m{}, want: m{"members": []any{"amy"}}},
		{name: "the parameter's name", from: "result/key", param: "user", id: "amy", sendBody: true,
			spec: m{"user": "bob", "role": "r"}, want: m{"user": "amy", "role": "r"}},
		{name: "a nested field", from: "subject/id", id: "amy", sendBody: true,
			spec: m{"subject": m{"id": "bob", "kind": "user"}}, want: m{"subject": m{"id": "amy", "kind": "user"}}},
		{name: "a nested template", from: "{subject.id}", id: "amy", request: m{"u": "{subject.id}"},
			spec: m{"subject": m{"id": "bob"}}, want: m{"u": "amy"}},
		{name: "an ID that splits two ways", from: "{team}/{user}", id: "a/b/amy", request: m{"t": "{team}", "u": "{user}"},
			spec: m{"team": "b", "user": "bob"}, refused: true},
		{name: "a list the ID only counts", from: "f({arguments[].type})", id: "f(int)", sendBody: true,
			spec: m{"arguments": []any{m{"type": "text"}}}, refused: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			k := &descriptor.Kind{Shape: descriptor.CRUD, ID: &descriptor.ID{Param: cmp.Or(c.param, "id"), From: c.from},
				Delete: &descriptor.Op{Method: "POST", Path: "/x", SendBody: c.sendBody}}
			if c.request != nil {
				k.Delete.Request = c.request
			}
			params := map[string]string{k.ID.Param: c.id}
			render := func(b map[string]any) any { return Request(k, k.Delete, deleteFields(k, params, b)) }
			body, ok := asMade(k, params, c.spec, nil, render)
			if c.refused == ok {
				t.Fatalf("named %v, refused wanted: %v", ok, c.refused)
			}
			if got := deleteFields(k, params, body); !c.refused && !reflect.DeepEqual(got, c.want) {
				t.Fatalf("delete sends %#v, want %#v", got, c.want)
			}
		})
	}
}

// Where neither the ID nor the resource says what was made, no delete is sent
// and the object says so; where the resource says it, the delete names it.
func TestDeleteReadsOrRefuses(t *testing.T) {
	for _, c := range []struct {
		name, answer, want string
	}{
		{"the resource says", `{"id":"a/b/amy","team":"a/b","user":"amy"}`, `{"t":"a/b","u":"amy"}`},
		{"nothing says", `{"id":"a/b/amy"}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var mu sync.Mutex
			var sent []string
			created := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/remove":
					body := map[string]any{}
					_ = json.NewDecoder(r.Body).Decode(&body)
					b, _ := json.Marshal(body)
					sent = append(sent, string(b))
				case r.Method == http.MethodPost:
					created = true
					_, _ = w.Write([]byte(c.answer))
				case created:
					_, _ = w.Write([]byte(c.answer))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			k := descriptor.Kind{
				Kind: "Seat", Group: "iam.example.hfl.dev", Version: "v1alpha1", Plural: "seats", Shape: descriptor.CRUD,
				Create: &descriptor.Op{Method: "POST", Path: "/seats"},
				Read:   descriptor.Op{Method: "GET", Path: "/seats/{id}"},
				Delete: &descriptor.Op{Method: "POST", Path: "/remove", Request: map[string]any{"t": "{team}", "u": "{user}"}},
				ID:     &descriptor.ID{Param: "id", From: "{team}/{user}"},
			}
			r, cl, req := newTestReconciler(t, &k, srv.URL, map[string]any{"team": "a/b", "user": "amy"})
			obj := run(t, r, cl, req)
			setSpec(t, cl, obj, "user", "bob")
			if err := cl.Delete(t.Context(), obj); err != nil {
				t.Fatal(err)
			}
			_, err := r.Reconcile(t.Context(), req)
			mu.Lock()
			defer mu.Unlock()
			if c.want != "" {
				if len(sent) != 1 || sent[0] != c.want {
					t.Fatalf("delete sent %v, want %s (%v)", sent, c.want, err)
				}
				return
			}
			live := &unstructured.Unstructured{}
			live.SetGroupVersionKind(obj.GroupVersionKind())
			if gerr := cl.Get(t.Context(), req.NamespacedName, live); gerr != nil {
				t.Fatalf("the object is released: %v", gerr)
			}
			conds, _, _ := unstructured.NestedSlice(live.Object, "status", "conditions")
			if b, _ := json.Marshal(conds); len(sent) != 0 || !strings.Contains(string(b), "no longer says what was made") {
				t.Fatalf("sent %v, conditions %s (%v)", sent, b, err)
			}
		})
	}
}

// A status that lacks what a delete's header is filled from is read again.
func TestDeleteReadsForAPartialStatus(t *testing.T) {
	k := descriptor.Kind{
		Kind: "Rule", Group: "assistant.example.hfl.dev", Version: "v1alpha1", Plural: "rules", Shape: descriptor.CRUD,
		Create: &descriptor.Op{Method: "POST", Path: "/rules"},
		Read:   descriptor.Op{Method: "GET", Path: "/rules/{id}"},
		Delete: &descriptor.Op{Method: "DELETE", Path: "/rules/{id}", Headers: map[string]string{"X-Resource-Scope": "{current.scope}"}},
		ID:     &descriptor.ID{Param: "id", From: "id"},
	}
	rec, srv := record(t, k)
	r, c, req := newTestReconciler(t, &k, srv.URL, map[string]any{"scope": "user", "name": "a"})
	obj := run(t, r, c, req)
	// As an earlier release, or a create that answers only the ID, leaves it.
	id, _, _ := unstructured.NestedString(obj.Object, "status", "id")
	if err := unstructured.SetNestedMap(obj.Object, map[string]any{"id": id}, "status", "atProvider"); err != nil {
		t.Fatal(err)
	}
	if err := c.Status().Update(t.Context(), obj); err != nil {
		t.Fatal(err)
	}
	remove(t, r, c, req)
	if del := rec.last(t, "DELETE"); del.Header.Get("X-Resource-Scope") != "user" {
		t.Fatalf("delete: header %q status %d", del.Header.Get("X-Resource-Scope"), del.Status)
	}
}
