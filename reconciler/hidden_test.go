// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package reconciler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/reconciler"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// What a value from a Secret must never do: show in the object's status, in
// the error a reconcile returns (controller-runtime logs it) or in a log
// line. The value has characters each encoding writes differently.
const hiddenValue = `hunter2 "q"/&'x`

const hiddenKinds = `
vendor: example
connection: {group: core.example.hfl.dev, version: v1alpha1, kind: Connection}
kinds:
- kind: Login
  group: things.example.hfl.dev
  version: v1alpha1
  plural: logins
  shape: crud
  create: {method: POST, path: "/logins"}
  read: {method: GET, path: "/logins/{login_id}"}
  update: {method: PATCH, path: "/logins/{login_id}", readAfter: true}
  delete: {method: DELETE, path: "/logins/{login_id}"}
  id: {param: login_id, from: id}
  sample: {name: l1}
- kind: Named
  group: things.example.hfl.dev
  version: v1alpha1
  plural: nameds
  shape: crud
  create: {method: POST, path: "/nameds"}
  read: {method: GET, path: "/nameds/{named_name}"}
  delete: {method: DELETE, path: "/nameds/{named_name}"}
  id: {param: named_name, from: name}
  sample: {name: n1}
- kind: Member
  group: things.example.hfl.dev
  version: v1alpha1
  plural: members
  shape: assoc
  create: {method: POST, path: "/teams/{team}/members"}
  read: {method: GET, path: "/teams/{team}/members"}
  delete: {method: DELETE, path: "/teams/{team}/members", sendBody: true}
  params: [{name: team, field: team}]
  sample: {team: t1, user: u1}
`

// hiddenEnv runs one kind against an API the test writes, and keeps what is
// logged.
type hiddenEnv struct {
	t    *testing.T
	c    client.Client
	f    *descriptor.File
	rec  *reconciler.Reconciler
	kind *descriptor.Kind
	srv  *httptest.Server

	mu    sync.Mutex
	calls []string
	logs  bytes.Buffer
}

func newHiddenEnv(t *testing.T, kind string, api http.HandlerFunc, objs ...client.Object) *hiddenEnv {
	t.Helper()
	recheck := reconciler.NotFoundRecheck
	reconciler.NotFoundRecheck = 0
	t.Cleanup(func() { reconciler.NotFoundRecheck = recheck })
	f, err := descriptor.Parse([]byte(hiddenKinds))
	if err != nil {
		t.Fatal(err)
	}
	e := &hiddenEnv{t: t, f: f}
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		e.mu.Lock()
		e.calls = append(e.calls, r.Method+" "+r.URL.Path+" "+string(body))
		e.mu.Unlock()
		api(w, r)
	}))
	t.Cleanup(e.srv.Close)
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(f.ConnectionGVK(), meta.RESTScopeNamespace)
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	for i := range f.Kinds {
		mapper.Add(f.Kinds[i].GVK(), meta.RESTScopeNamespace)
		if f.Kinds[i].Kind == kind {
			e.kind = &f.Kinds[i]
		}
	}
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	creds := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "creds"}, Data: map[string][]byte{"token": []byte("t")}}
	db := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "db"}, Data: map[string][]byte{"password": []byte(hiddenValue)}}
	conn := &unstructured.Unstructured{}
	conn.SetGroupVersionKind(f.ConnectionGVK())
	conn.SetNamespace("team-a")
	conn.SetName("default")
	_ = unstructured.SetNestedField(conn.Object, e.srv.URL, "spec", "baseURL")
	_ = unstructured.SetNestedField(conn.Object, "creds", "spec", "secretRef", "name")
	e.c = fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).
		WithObjects(append([]client.Object{creds, db, conn}, objs...)...).WithStatusSubresource(objs...).Build()
	e.rec = &reconciler.Reconciler{Client: e.c, Kind: e.kind, Vendor: &rest.Vendor{Name: "example", CredentialKeys: []string{"token"}},
		Connection: f.ConnectionGVK(), Kinds: reconciler.KindsByName(f)}
	return e
}

// reconcile runs the controller once: the object after it (nil if gone),
// its Ready reason, and the error returned.
func (e *hiddenEnv) reconcile(name string) (*unstructured.Unstructured, string, error) {
	e.t.Helper()
	logger := funcr.New(func(prefix, args string) {
		e.mu.Lock()
		defer e.mu.Unlock()
		fmt.Fprintln(&e.logs, prefix, args)
	}, funcr.Options{Verbosity: 9})
	key := types.NamespacedName{Namespace: "team-a", Name: name}
	_, rerr := e.rec.Reconcile(log.IntoContext(context.Background(), logger), ctrl.Request{NamespacedName: key})
	got := &unstructured.Unstructured{}
	got.SetGroupVersionKind(e.kind.GVK())
	if err := e.c.Get(context.Background(), key, got); err != nil {
		return nil, "", rerr
	}
	reason := ""
	conds, _, _ := unstructured.NestedSlice(got.Object, "status", "conditions")
	for _, c := range conds {
		if m := c.(map[string]any); m["type"] == "Ready" {
			reason, _ = m["reason"].(string)
		}
	}
	return got, reason, rerr
}

// clean fails the test where the value, or its distinctive start, is in the
// status, the returned error or the log, in any form.
func (e *hiddenEnv) clean(what string, got *unstructured.Unstructured, rerr error) {
	e.t.Helper()
	places := map[string]string{"log": e.logs.String()}
	if got != nil {
		st, _ := json.Marshal(got.Object["status"])
		places["status"] = string(st)
	}
	if rerr != nil {
		places["returned error"] = rerr.Error()
	}
	for place, text := range places {
		if strings.Contains(text, "hunter2") || strings.Contains(text, "aHVudGVyMi") {
			e.t.Errorf("%s: the Secret's value is in the %s: %s", what, place, text)
		}
	}
}

func fromSecret(field string) map[string]any {
	return map[string]any{field: map[string]any{"name": "db", "key": "password"}}
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// A field filled from a Secret is sent, and what the API answers of it
// (the field itself, or a copy anywhere else, in a list or as a key) stays
// out of the status. The rest of the answer stays.
func TestSecretRefsNotInAtProvider(t *testing.T) {
	login := obj("Login", "l", map[string]any{"title": "ops", "settings": map[string]any{"region": "eu"},
		"secretRefs": map[string]any{"name": fromSecret("name")["name"], "settings.password": fromSecret("x")["x"]}})
	e := newHiddenEnv(t, "Login", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, 200, map[string]any{
			"id": "1", "name": hiddenValue, "title": "ops",
			"settings": map[string]any{"password": hiddenValue, "region": "eu"},
			"display":  "login " + hiddenValue, "url": "https://example.com/l?n=" + url.QueryEscape(hiddenValue),
			"history": []any{map[string]any{"was": hiddenValue, "at": "monday"}, hiddenValue, "kept"},
			"labels":  map[string]any{hiddenValue: "x", "team": "a"},
		})
	}, login)
	for _, pass := range []string{"create", "resync"} {
		got, reason, err := e.reconcile("l")
		if reason != "Created" && reason != "Unchanged" {
			t.Fatalf("%s: reason %q, error %v", pass, reason, err)
		}
		e.clean(pass, got, err)
		at, _, _ := unstructured.NestedMap(got.Object, "status", "atProvider")
		b, _ := json.Marshal(at)
		want := `{"history":[{"at":"monday"},"kept"],"id":"1","labels":{"team":"a"},"settings":{"region":"eu"},"title":"ops"}`
		if string(b) != want {
			t.Errorf("%s: atProvider\n got %s\nwant %s", pass, b, want)
		}
	}
	if !strings.Contains(strings.Join(e.calls, "\n"), "hunter2") {
		t.Fatalf("the value was not sent: %v", e.calls)
	}
}

// An observed object reports the same way.
func TestSecretRefsNotInStatusWhenObserved(t *testing.T) {
	login := obj("Login", "l", map[string]any{"title": "ops", "secretRefs": fromSecret("name")})
	login.SetAnnotations(map[string]string{reconciler.AnnReconcilePolicy: reconciler.PolicyObserve, reconciler.AnnAdoptID: "1"})
	e := newHiddenEnv(t, "Login", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, 200, map[string]any{"id": "1", "name": hiddenValue, "title": "ops", "slug": hiddenValue})
	}, login)
	got, reason, err := e.reconcile("l")
	if reason != "Observed" {
		t.Fatalf("reason %q, error %v", reason, err)
	}
	e.clean("observed", got, err)
}

// An API that repeats the value in its error: the condition, the error
// returned (which the controller logs) and the log do not, in any encoding,
// nor where the message is cut to its longest length inside the value.
func TestSecretRefsNotInErrors(t *testing.T) {
	js, _ := json.Marshal(hiddenValue)
	for name, body := range map[string]string{
		"plain":       "name " + hiddenValue + " is taken",
		"json":        `{"error":` + string(js) + `}`,
		"json twice":  `{"error":"name \"hunter2 \\\"q\\\"/&'x\" is taken"}`,
		"query":       "GET /l?name=" + url.QueryEscape(hiddenValue),
		"path":        "GET /l/" + url.PathEscape(hiddenValue),
		"base64":      "auth aHVudGVyMiAicSIvJid4 refused",
		"cut in half": strings.Repeat("x", 490) + hiddenValue, // an APIError shows 500 bytes
	} {
		t.Run(name, func(t *testing.T) {
			login := obj("Login", "l", map[string]any{"secretRefs": fromSecret("name")})
			status := 422
			e := newHiddenEnv(t, "Login", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			}, login)
			got, reason, err := e.reconcile("l")
			if reason != "SyncFailed" {
				t.Fatalf("reason %q", reason)
			}
			e.clean("422", got, err)
			status = 500 // returned, and so logged by the controller
			got, _, err = e.reconcile("l")
			if err == nil {
				t.Fatal("a 500 returned no error")
			}
			e.clean("500", got, err)
		})
	}
}

// A read that fails after a successful update is logged, not returned.
func TestSecretRefsNotInLog(t *testing.T) {
	login := obj("Login", "l", map[string]any{"title": "new", "secretRefs": fromSecret("name")})
	updated := false
	e := newHiddenEnv(t, "Login", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "PATCH":
			updated = true
			answer(w, 200, map[string]any{})
		case updated:
			answer(w, 500, map[string]any{"error": "reading " + hiddenValue})
		default:
			answer(w, 200, map[string]any{"id": "1", "name": hiddenValue, "title": "old"})
		}
	}, login)
	_ = unstructured.SetNestedField(login.Object, "1", "status", "id")
	if err := e.c.Status().Update(context.Background(), withVersion(e, login)); err != nil {
		t.Fatal(err)
	}
	got, reason, err := e.reconcile("l")
	if reason != "Updated" {
		t.Fatalf("reason %q, error %v", reason, err)
	}
	if !strings.Contains(e.logs.String(), "after a successful update") {
		t.Fatalf("nothing logged: %s", e.logs.String())
	}
	e.clean("read after update", got, err)
}

func withVersion(e *hiddenEnv, o *unstructured.Unstructured) *unstructured.Unstructured {
	e.t.Helper()
	cur := &unstructured.Unstructured{}
	cur.SetGroupVersionKind(o.GroupVersionKind())
	if err := e.c.Get(context.Background(), client.ObjectKeyFromObject(o), cur); err != nil {
		e.t.Fatal(err)
	}
	cur.Object["status"] = o.Object["status"]
	return cur
}

// The status an earlier version wrote holds the value: the next reconcile
// takes it out, also where that reconcile cannot sync, or sends nothing.
func TestSecretRefsCleanedFromAnOldStatus(t *testing.T) {
	old := func() map[string]any {
		return map[string]any{"id": "1", "appliedHash": "h",
			"atProvider": map[string]any{"id": "1", "name": hiddenValue, "slug": "l-" + hiddenValue},
			"conditions": []any{map[string]any{"type": "Ready", "status": "False", "reason": "SyncFailed", "message": "name " + hiddenValue, "lastTransitionTime": "2026-01-01T00:00:00Z"}}}
	}
	for name, change := range map[string]func(o *unstructured.Unstructured){
		"no Connection": func(o *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(o.Object, "missing", "spec", "connectionRef", "name")
		},
		"paused": func(o *unstructured.Unstructured) {
			o.SetAnnotations(map[string]string{reconciler.AnnReconcilePolicy: reconciler.PolicyPause})
		},
		"waiting for a reference": func(o *unstructured.Unstructured) {
			_ = unstructured.SetNestedMap(o.Object, map[string]any{"title": map[string]any{"kind": "Named", "name": "none"}}, "spec", "fieldRefs")
		},
	} {
		t.Run(name, func(t *testing.T) {
			login := obj("Login", "l", map[string]any{"secretRefs": fromSecret("name")})
			change(login)
			e := newHiddenEnv(t, "Login", func(w http.ResponseWriter, _ *http.Request) { answer(w, 500, nil) }, login)
			login.Object["status"] = old()
			if err := e.c.Status().Update(context.Background(), withVersion(e, login)); err != nil {
				t.Fatal(err)
			}
			got, _, err := e.reconcile("l")
			e.clean(name, got, err)
			if id, _, _ := unstructured.NestedString(got.Object, "status", "id"); id != "1" {
				t.Errorf("status.id %q", id)
			}
		})
	}
}

// Paused by an earlier version: its Paused condition is there already, and
// the value still goes.
func TestSecretRefsCleanedWherePausedAlready(t *testing.T) {
	login := obj("Login", "l", map[string]any{"secretRefs": fromSecret("name")})
	login.SetAnnotations(map[string]string{reconciler.AnnReconcilePolicy: reconciler.PolicyPause})
	e := newHiddenEnv(t, "Login", func(w http.ResponseWriter, _ *http.Request) { answer(w, 500, nil) }, login)
	got, _, _ := e.reconcile("l")
	_ = unstructured.SetNestedMap(got.Object, map[string]any{"name": hiddenValue}, "status", "atProvider")
	if err := e.c.Status().Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	got, _, err := e.reconcile("l")
	e.clean("paused", got, err)
	before := got.GetResourceVersion()
	if got, _, _ = e.reconcile("l"); got.GetResourceVersion() != before {
		t.Error("a paused object with nothing to hide is written again")
	}
}

// What the status must hold cannot come from a Secret: the field the
// resource is named by, and a link's fields, which its undo sends. Nothing
// is sent.
func TestSecretRefsRefusedWhereStatusNeedsTheValue(t *testing.T) {
	for kind, spec := range map[string]map[string]any{
		"Named":  {"secretRefs": fromSecret("name")},
		"Member": {"team": "t1", "secretRefs": fromSecret("user")},
	} {
		t.Run(kind, func(t *testing.T) {
			e := newHiddenEnv(t, kind, func(w http.ResponseWriter, _ *http.Request) {
				answer(w, 200, map[string]any{"name": hiddenValue})
			}, obj(kind, "o", spec))
			got, reason, err := e.reconcile("o")
			if reason != "InvalidSpec" || len(e.calls) != 0 {
				t.Errorf("reason %q, calls %v; want InvalidSpec and none", reason, e.calls)
			}
			e.clean(kind, got, err)
		})
	}
}

// A link an earlier version made with a field from a Secret: its status goes
// on naming it, as the undo needs it. Deleting the object undoes it, also
// once the Secret holds something else, and so does naming another in the
// spec.
func TestSecretRefsLinkFromBeforeIsUndone(t *testing.T) {
	for _, change := range []string{"deleted", "Secret changed, then deleted", "another in the spec"} {
		t.Run(change, func(t *testing.T) {
			ctx := context.Background()
			member := obj("Member", "m", map[string]any{"team": "t1", "secretRefs": fromSecret("user")})
			member.SetFinalizers([]string{"things.example.hfl.dev/finalizer"})
			e := newHiddenEnv(t, "Member", func(w http.ResponseWriter, _ *http.Request) { answer(w, 200, []any{}) }, member)
			member.Object["status"] = map[string]any{"appliedHash": "h", "atProvider": map[string]any{"user": hiddenValue}}
			if err := e.c.Status().Update(ctx, withVersion(e, member)); err != nil {
				t.Fatal(err)
			}
			got, reason, _ := e.reconcile("m")
			if reason != "InvalidSpec" || len(e.calls) != 0 {
				t.Fatalf("reason %q, calls %v", reason, e.calls)
			}
			if change == "Secret changed, then deleted" {
				sec := &corev1.Secret{}
				if err := e.c.Get(ctx, types.NamespacedName{Namespace: "team-a", Name: "db"}, sec); err != nil {
					t.Fatal(err)
				}
				sec.Data["password"] = []byte("another-user")
				if err := e.c.Update(ctx, sec); err != nil {
					t.Fatal(err)
				}
			}
			if change == "another in the spec" {
				got.Object["spec"] = map[string]any{"team": "t1", "user": "u2"}
				if err := e.c.Update(ctx, got); err != nil {
					t.Fatal(err)
				}
				got, reason, err := e.reconcile("m")
				if reason != "Updated" {
					t.Fatalf("reason %q, %v", reason, err)
				}
				e.clean(change, got, err)
			} else {
				if err := e.c.Delete(ctx, got); err != nil {
					t.Fatal(err)
				}
				if got, _, err := e.reconcile("m"); got != nil || err != nil {
					t.Fatalf("not deleted: %v, %v", got, err)
				}
			}
			undone := false
			for _, c := range e.calls {
				undone = undone || strings.HasPrefix(c, "DELETE /teams/t1/members") && strings.Contains(c, "hunter2")
			}
			if !undone {
				t.Errorf("the link was not undone: %q", e.calls)
			}
		})
	}
}

// The API still holds the value after the spec stops naming the Secret. The
// field stays hidden until the spec sets it and that is applied.
func TestSecretRefsHiddenAfterTheyAreRemoved(t *testing.T) {
	ctx := context.Background()
	login := obj("Login", "l", map[string]any{"title": "ops", "secretRefs": fromSecret("name")})
	held := map[string]any{"id": "1"}
	refuse := false
	e := newHiddenEnv(t, "Login", func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		if refuse && r.Method == "PATCH" {
			answer(w, 422, map[string]any{"error": "no"})
			return
		}
		for f, v := range m {
			held[f] = v
		}
		held["slug"] = fmt.Sprintf("ops-%v", held["name"]) // a copy, in another field
		answer(w, 200, held)
	}, login)
	got, _, _ := e.reconcile("l")
	step := func(what string, spec map[string]any) *unstructured.Unstructured {
		t.Helper()
		got.Object["spec"] = spec
		if err := e.c.Update(ctx, got); err != nil {
			t.Fatal(err)
		}
		var err error
		for range 2 {
			got, _, err = e.reconcile("l")
			e.clean(what, got, err)
		}
		return got
	}
	step("removed", map[string]any{"title": "ops"})
	refuse = true
	step("set, and refused by the API", map[string]any{"title": "ops", "name": "plain"})
	refuse = false
	got = step("set", map[string]any{"title": "ops", "name": "plain"})
	at, _, _ := unstructured.NestedMap(got.Object, "status", "atProvider")
	if _, left, _ := unstructured.NestedSlice(got.Object, "status", reconciler.HiddenFields); at["name"] != "plain" || left {
		t.Errorf("status %v", got.Object["status"])
	}
}

// The same where the API answers the value as a number.
func TestSecretRefsNumberHiddenAfterTheyAreRemoved(t *testing.T) {
	ctx := context.Background()
	login := obj("Login", "l", map[string]any{"title": "ops", "secretRefs": fromSecret("name")})
	e := newHiddenEnv(t, "Login", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, 200, map[string]any{"id": "1", "title": "ops", "name": 73919824, "slug": "ops-73919824"})
	}, login)
	sec := &corev1.Secret{}
	if err := e.c.Get(ctx, types.NamespacedName{Namespace: "team-a", Name: "db"}, sec); err != nil {
		t.Fatal(err)
	}
	sec.Data["password"] = []byte("73919824")
	if err := e.c.Update(ctx, sec); err != nil {
		t.Fatal(err)
	}
	got, _, _ := e.reconcile("l")
	got.Object["spec"] = map[string]any{"title": "ops"}
	if err := e.c.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	got, reason, _ := e.reconcile("l")
	if st, _ := json.Marshal(got.Object["status"]); reason == "" || strings.Contains(string(st), "73919824") {
		t.Errorf("reason %q, status %s", reason, st)
	}
}

// Ready is no proof that the API holds what the spec says now: a read that
// fails after the update leaves the answer from before it, and a paused
// object keeps the condition it had. The old value stays hidden in both.
func TestSecretRefsHiddenUntilReadBack(t *testing.T) {
	ctx := context.Background()
	login := obj("Login", "l", map[string]any{"title": "ops", "secretRefs": fromSecret("name")})
	held := map[string]any{"id": "1"}
	failRead, patched := true, false
	e := newHiddenEnv(t, "Login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && patched && failRead {
			answer(w, 500, nil)
			return
		}
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		for f, v := range m {
			held[f] = v
		}
		patched = patched || r.Method == "PATCH"
		answer(w, 200, held)
	}, login)
	got, _, _ := e.reconcile("l")
	set := func(policy, name string) {
		t.Helper()
		got.SetAnnotations(map[string]string{reconciler.AnnReconcilePolicy: policy})
		got.Object["spec"] = map[string]any{"title": "ops", "name": name}
		if err := e.c.Update(ctx, got); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	for _, policy := range []string{reconciler.PolicyPause, reconciler.PolicyObserve} {
		set(policy, "plain")
		got, _, err = e.reconcile("l")
		e.clean(policy, got, err)
	}
	set(reconciler.PolicyManage, "plain")
	got, reason, err := e.reconcile("l")
	if reason != "Updated" {
		t.Fatalf("reason %q, %v", reason, err)
	}
	e.clean("the read after the update failed", got, err)
	failRead = false
	got, _, _ = e.reconcile("l")
	if at, _, _ := unstructured.NestedMap(got.Object, "status", "atProvider"); at["name"] != "plain" {
		t.Errorf("read back: atProvider %v", at)
	}
}

// A Secret that cannot be read just now may leave a copy of its value in an
// old status, so the reconcile is tried again.
func TestSecretRefsCleaningIsRetried(t *testing.T) {
	login := obj("Login", "l", map[string]any{"secretRefs": fromSecret("name")})
	login.SetAnnotations(map[string]string{reconciler.AnnReconcilePolicy: reconciler.PolicyPause})
	e := newHiddenEnv(t, "Login", func(w http.ResponseWriter, _ *http.Request) { answer(w, 500, nil) }, login)
	login.Object["status"] = map[string]any{"atProvider": map[string]any{"slug": hiddenValue}}
	if err := e.c.Status().Update(context.Background(), withVersion(e, login)); err != nil {
		t.Fatal(err)
	}
	fail := true
	e.rec.Client = interceptor.NewClient(e.c.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, o client.Object, opts ...client.GetOption) error {
			if _, ok := o.(*corev1.Secret); ok && fail {
				return errors.New("the API server is busy")
			}
			return c.Get(ctx, key, o, opts...)
		}})
	for range 2 {
		if _, _, err := e.reconcile("l"); err == nil {
			t.Fatal("no error, so no retry")
		}
	}
	fail = false
	got, _, err := e.reconcile("l")
	if err != nil {
		t.Fatal(err)
	}
	e.clean("once it can be read", got, err)
}

// A short value, or a word, is not looked for where it would take out what
// has nothing to do with it; the field it fills is hidden all the same, and
// so is nothing the spec itself says.
func TestSecretRefsKeepsWhatTheSpecSays(t *testing.T) {
	login := obj("Login", "l", map[string]any{"title": hiddenValue, "secretRefs": map[string]any{"pin": map[string]any{"name": "creds", "key": "token"}, "name": fromSecret("x")["x"]}})
	e := newHiddenEnv(t, "Login", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, 200, map[string]any{"id": "1", "name": hiddenValue, "title": hiddenValue, "pin": "t", "state": "t"})
	}, login)
	got, reason, _ := e.reconcile("l")
	at, _, _ := unstructured.NestedMap(got.Object, "status", "atProvider")
	if _, pin := at["pin"]; reason != "Created" || pin || at["title"] != hiddenValue || at["state"] != "t" || at["name"] != nil {
		t.Errorf("reason %q, atProvider %v", reason, at)
	}
}

// Whoever may create a Connection decides where a Secret of the namespace
// is sent: baseURL names the host, secretRef any Secret with the vendor's
// credential keys. This is how a Connection works, and the README says so;
// the test holds the statement to what the code does.
func TestConnectionSendsItsSecretToBaseURL(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		answer(w, 200, map[string]any{"id": "1"})
	}))
	defer srv.Close()
	login := obj("Login", "l", map[string]any{"title": "x", "connectionRef": map[string]any{"name": "mine"}})
	e := newHiddenEnv(t, "Login", func(w http.ResponseWriter, _ *http.Request) { answer(w, 200, map[string]any{"id": "1"}) }, login)
	e.rec.Vendor = &rest.Vendor{Name: "example", CredentialKeys: []string{"token"},
		Authorize: func(r *http.Request, creds map[string]string) {
			r.Header.Set("Authorization", "Bearer "+creds["token"])
		}}
	// A Secret made for something else that has the key: every service
	// account token Secret has a token.
	other := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "sa-token"}, Type: corev1.SecretTypeServiceAccountToken,
		Data: map[string][]byte{"token": []byte("not-for-the-vendor"), "ca.crt": []byte("c")}}
	conn := &unstructured.Unstructured{}
	conn.SetGroupVersionKind(e.f.ConnectionGVK())
	conn.SetNamespace("team-a")
	conn.SetName("mine")
	_ = unstructured.SetNestedField(conn.Object, srv.URL, "spec", "baseURL")
	_ = unstructured.SetNestedField(conn.Object, "sa-token", "spec", "secretRef", "name")
	for _, o := range []client.Object{other, conn} {
		if err := e.c.Create(context.Background(), o); err != nil {
			t.Fatal(err)
		}
	}
	if _, reason, err := e.reconcile("l"); reason != "Created" {
		t.Fatalf("reason %q, error %v", reason, err)
	}
	if got != "Bearer not-for-the-vendor" {
		t.Errorf("the host baseURL names got %q", got)
	}
	// The deployer's bound on it: --allowed-hosts.
	hosts := rest.DefaultPolicy.AllowedHosts
	defer func() { rest.DefaultPolicy.AllowedHosts = hosts }()
	rest.DefaultPolicy.AllowedHosts = []string{"api.example.com"}
	got = ""
	if _, reason, _ := e.reconcile("l"); reason != "SyncFailed" || got != "" {
		t.Errorf("with --allowed-hosts: reason %q, the host got %q", reason, got)
	}
}
