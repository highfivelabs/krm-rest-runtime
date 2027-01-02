// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"pgregory.net/rapid"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
)

// wireAPI keeps what it is sent under the ID its reader says the request has,
// answers a create with nothing, and notes every ID it is asked about.
type wireAPI struct {
	mu                   sync.Mutex
	read                 func(body map[string]any) string
	envelope             string
	answers              bool // a create answers the ID
	store                map[string]map[string]any
	looked, made, remove []string
}

func (a *wireAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var body map[string]any
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	id := strings.TrimPrefix(r.URL.Path, "/items/")
	switch {
	case r.URL.Path == "/items" && r.Method != http.MethodGet:
		sent := a.read(body)
		a.made = append(a.made, sent)
		stored := body
		if a.envelope != "" {
			stored, _ = body[a.envelope].(map[string]any)
		}
		a.store[sent] = stored
		if !a.answers {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": sent})
	case r.URL.Path == "/remove":
		// The ID whole, or the parts the API reads it from.
		got := a.read(body)
		if len(a.made) > 0 && carries(body, a.made[0]) {
			got = a.made[0]
		}
		a.remove = append(a.remove, got)
		delete(a.store, got)
	case r.Method == http.MethodDelete:
		a.remove = append(a.remove, id)
		delete(a.store, id)
	default:
		a.looked = append(a.looked, id)
		got, ok := a.store[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var out any = got
		if a.envelope != "" {
			out = map[string]any{a.envelope: got}
		}
		_ = json.NewEncoder(w).Encode(out)
	}
}

// lifecycle makes the object, changes a spec field where asked, and deletes
// it. It returns the recorded ID and whether the object is still there.
func lifecycle(t *testing.T, k *descriptor.Kind, url string, spec map[string]any, edit func(spec map[string]any)) (string, bool) {
	r, c, req := newTestReconciler(t, k, url, spec)
	// Errors are the object's to report: what was sent is what is judged.
	reconcile := func() {
		for range 3 {
			_, _ = r.Reconcile(t.Context(), req)
		}
	}
	reconcile()
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(k.GVK())
	if err := c.Get(t.Context(), req.NamespacedName, obj); err != nil {
		t.Fatal(err)
	}
	recorded, _, _ := unstructured.NestedString(obj.Object, "status", "id")
	if edit != nil {
		live, _, _ := unstructured.NestedMap(obj.Object, "spec")
		edit(live)
		_ = unstructured.SetNestedMap(obj.Object, live, "spec")
		if err := c.Update(t.Context(), obj); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Delete(t.Context(), obj); err != nil {
		t.Fatal(err)
	}
	reconcile()
	left := &unstructured.Unstructured{}
	left.SetGroupVersionKind(obj.GroupVersionKind())
	return recorded, c.Get(t.Context(), req.NamespacedName, left) == nil
}

func sentKind(create, remove descriptor.Op, from string) *descriptor.Kind {
	return &descriptor.Kind{
		Kind: "Item", Group: "ids.example.hfl.dev", Version: "v1alpha1", Plural: "items", Shape: descriptor.CRUD,
		Create: &create, Read: descriptor.Op{Method: "GET", Path: "/items/{id}"}, Delete: &remove,
		ID: &descriptor.ID{Param: "id", From: from},
	}
}

func serveWire(t *testing.T, read func(map[string]any) string) (*wireAPI, string) {
	a := &wireAPI{read: read, store: map[string]map[string]any{}}
	srv := httptest.NewServer(a)
	t.Cleanup(srv.Close)
	return a, srv.URL
}

func idOf(body map[string]any) string { s, _ := body["id"].(string); return s }

// A create that answers no ID records the one its request wrote, not the
// spec's.
func TestRecordedIDIsTheSentOne(t *testing.T) {
	a, url := serveWire(t, idOf)
	k := sentKind(descriptor.Op{Method: "PUT", Path: "/items", Body: map[string]any{"id": "{region}"}},
		descriptor.Op{Method: "DELETE", Path: "/items/{id}"}, "id")
	k.Params = []descriptor.Param{{Name: "region", Field: "region", InBody: true}}
	recorded, _ := lifecycle(t, k, url, map[string]any{"id": "unused", "region": "north"}, nil)
	if recorded != "north" || !slices.Equal(a.remove, []string{"north"}) {
		t.Fatalf("recorded %q, deleted %v, want north", recorded, a.remove)
	}
}

// A delete built from a template that mixes text and a field is not sent
// naming what the field says by then.
func TestDeleteOfAMixedTemplateNamesTheRecordedID(t *testing.T) {
	a, url := serveWire(t, idOf)
	body := map[string]any{"id": "user-{name}"}
	k := sentKind(descriptor.Op{Method: "POST", Path: "/items", Request: body},
		descriptor.Op{Method: "POST", Path: "/remove", Request: body}, "id")
	a.answers = true
	recorded, left := lifecycle(t, k, url, map[string]any{"name": "amy"}, func(s map[string]any) { s["name"] = "bob" })
	if recorded != "user-amy" || !slices.Equal(a.remove, []string{"user-amy"}) || left {
		t.Fatalf("recorded %q, deleted %v, left %v, want user-amy", recorded, a.remove, left)
	}
}

// The ID looked for before a replacing create is the one written beside the
// body (Op.Outer), which overrides the spec's.
func TestCheckedIDIsTheOneBesideTheBody(t *testing.T) {
	a, url := serveWire(t, idOf)
	a.store["bob"] = map[string]any{"id": "bob"}
	k := sentKind(descriptor.Op{Method: "PUT", Path: "/items", Outer: map[string]any{"id": "bob"}},
		descriptor.Op{Method: "DELETE", Path: "/items/{id}"}, "id")
	lifecycle(t, k, url, map[string]any{"id": "amy"}, nil)
	if len(a.made) != 0 || !slices.Contains(a.looked, "bob") {
		t.Fatalf("wrote %v, looked at %v: bob is another's", a.made, a.looked)
	}
}

// Whatever the descriptor overrides, wraps or mixes, the ID checked before a
// create, the one recorded and the one deleted are the one that was sent.
func TestTheIDIsTheSentOne(outer *testing.T) {
	rapid.Check(outer, func(t *rapid.T) {
		word := rapid.StringMatching(`[a-z]{1,4}`)
		template := rapid.Bool().Draw(t, "template ID")
		path := "id"
		if !template && rapid.Bool().Draw(t, "nested") {
			path = "ref/id"
		}
		parts := strings.Split(path, "/")
		envelope := rapid.SampledFrom([]string{"", "data"}).Draw(t, "envelope")
		override := rapid.SampledFrom([]string{"", "{alt}", "pre-{alt}", "fixed"}).Draw(t, "body override")
		beside := ""
		if path == "id" && rapid.Bool().Draw(t, "outer") {
			beside = "o" + word.Draw(t, "outer value")
		}
		removal := rapid.SampledFrom([]string{"path", "body", "request"}).Draw(t, "delete")
		edit := rapid.Bool().Draw(t, "edit before delete")

		wrap := func(v any) map[string]any {
			for i := len(parts) - 1; i >= 0; i-- {
				v = map[string]any{parts[i]: v}
			}
			return v.(map[string]any)
		}
		spec := mergeMaps(wrap("s"+word.Draw(t, "spec ID")), map[string]any{"alt": "a" + word.Draw(t, "alt")})
		create := descriptor.Op{Method: "PUT", Path: "/items"}
		if override != "" {
			create.Body = wrap(override)
		}
		if beside != "" {
			create.Outer = map[string]any{"id": beside}
		}
		from, prefix := path, ""
		if template {
			prefix = rapid.SampledFrom([]string{"", "x-"}).Draw(t, "ID prefix")
			from = prefix + "{id}"
		}
		// What the request carries, read as the API would: the test's own
		// reading, from where it put it.
		read := func(body map[string]any) string {
			at := body
			if envelope != "" {
				at, _ = body[envelope].(map[string]any)
			}
			v, _ := descriptor.Dig(at, path).(string)
			if top, ok := body["id"].(string); ok && path == "id" && envelope != "" {
				v = top
			}
			if v == "" {
				return ""
			}
			return prefix + v
		}
		remove := descriptor.Op{Method: "DELETE", Path: "/items/{id}"}
		switch removal {
		case "body":
			remove = descriptor.Op{Method: "POST", Path: "/remove", SendBody: true, Body: create.Body, Outer: create.Outer}
		case "request":
			var tmpl any = wrap("{" + strings.Join(parts, ".") + "}")
			if override != "" {
				tmpl = wrap(override)
			}
			if beside != "" {
				tmpl = map[string]any{"id": beside}
			}
			if envelope != "" {
				tmpl = map[string]any{envelope: tmpl}
			}
			remove = descriptor.Op{Method: "POST", Path: "/remove", Request: tmpl.(map[string]any)}
		}
		k := sentKind(create, remove, from)
		// A body override is filled from path parameters (Op.Body).
		k.Params = []descriptor.Param{{Name: "alt", Field: "alt", InBody: true}}
		// The ID's parameter may or may not share a spec field's name.
		param := rapid.SampledFrom([]string{"id", "key"}).Draw(t, "ID parameter")
		if param != "id" {
			k.ID.Param = param
			k.Read.Path = "/items/{key}"
			if removal == "path" {
				k.Delete.Path = "/items/{key}"
			}
		}
		k.Envelope, k.BodyEnvelope = envelope, envelope

		a := &wireAPI{read: read, envelope: envelope, store: map[string]map[string]any{}}
		srv := httptest.NewServer(a)
		defer srv.Close()
		var change func(map[string]any)
		if edit {
			change = func(s map[string]any) {
				s["alt"] = "z" + s["alt"].(string)
				for k, v := range wrap("z") {
					s[k] = v
				}
			}
		}
		recorded, left := lifecycle(outer, k, srv.URL, spec, change)

		if len(a.made) == 0 {
			t.Fatalf("nothing was made")
		}
		sent := a.made[0]
		if len(a.looked) == 0 || a.looked[0] != sent {
			t.Fatalf("checked %v, sent %q", a.looked, sent)
		}
		if recorded != sent {
			t.Fatalf("recorded %q, sent %q", recorded, sent)
		}
		for _, got := range a.remove {
			if got != sent {
				t.Fatalf("deleted %q, sent %q", got, sent)
			}
		}
		if !left && len(a.remove) == 0 {
			t.Fatalf("released, and nothing deleted %q", sent)
		}
		if !edit && left {
			t.Fatalf("unchanged, and not deleted: %v", a.remove)
		}
	})
}

// A delete whose request carries no ID is sent only where the identifiers in
// it are the ones the resource has.
func TestDeleteByOtherIdentifiers(t *testing.T) {
	type m = map[string]any
	k := &descriptor.Kind{Shape: descriptor.CRUD, ID: &descriptor.ID{Param: "id", From: "id"},
		Delete: &descriptor.Op{Method: "POST", Path: "/unlink", SendBody: true}}
	params := map[string]string{"id": "r1"}
	render := func(b map[string]any) any { return Request(k, k.Delete, deleteFields(k, params, b)) }
	spec := m{"target": m{"id": "edited"}}
	if got, ok := asMade(k, params, spec, m{"target": m{"id": "made"}}, render); !ok || dotted(got, "target.id") != "made" {
		t.Fatalf("with the resource seen: %v %v, want target.id made", got, ok)
	}
	if _, ok := asMade(k, params, spec, nil, render); ok {
		t.Fatal("with nothing seen, it is sent")
	}
}
