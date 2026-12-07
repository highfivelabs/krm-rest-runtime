// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	apifake "github.com/highfivelabs/krm-rest-runtime/fake"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// An observed set kind reads, and reports the call managing it would make
// as drift; with the spec the API holds, it is Ready. Nothing is written
// either way.
func TestObserveSetReportsDriftWithoutWriting(t *testing.T) {
	k := &descriptor.Kind{
		Kind: "LinkValue", Group: "link.example.hfl.dev", Version: "v1alpha1", Plural: "linkvalues",
		Shape:  descriptor.SetShape,
		Set:    &descriptor.Set{Field: "associatedUserIds", Key: "userId", Param: "userId", KeyURL: "_links/self/href"},
		Read:   descriptor.Op{Method: "GET", Path: "/api/v1/users/{primaryUserId}/linkedObjects/{associatedName}"},
		Create: &descriptor.Op{Method: "PUT", Path: "/api/v1/users/{userId}/linkedObjects/{primaryName}/{primaryUserId}"},
		Delete: &descriptor.Op{Method: "DELETE", Path: "/api/v1/users/{userId}/linkedObjects/{primaryName}"},
		Params: []descriptor.Param{{Name: "primaryName", Field: "primaryName"}, {Name: "associatedName", Field: "associatedName"}, {Name: "primaryUserId", Field: "primaryUserId"}},
	}
	if err := parseKind(t, k); err != nil {
		t.Fatal(err)
	}
	api := apifake.New(&descriptor.File{Kinds: []descriptor.Kind{*k}})
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls = append(calls, req.Method+" "+req.URL.Path)
		api.ServeHTTP(w, req)
	}))
	defer srv.Close()
	spec := func(ids ...any) map[string]any {
		return map[string]any{"primaryName": "manager", "associatedName": "subordinate", "primaryUserId": "p1", "associatedUserIds": ids}
	}
	r, c, req := newTestReconciler(t, k, srv.URL, spec("u1", "u2"))
	ctx := context.Background()
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	obj := getObj(t, c, r, req)
	obj.SetAnnotations(map[string]string{AnnReconcilePolicy: PolicyObserve})
	obj.Object["spec"] = spec("u1", "u2", "u3")
	if err := c.Update(ctx, obj); err != nil {
		t.Fatal(err)
	}

	calls = nil
	before := api.Snapshot()
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	obj = getObj(t, c, r, req)
	if s, why := readyOf(obj); s != "False" || why != "Drifted" {
		t.Fatalf("Ready = %s %s, want False Drifted", s, why)
	}
	drift, _, _ := unstructured.NestedStringSlice(obj.Object, "status", DriftStatus)
	if len(drift) != 1 || drift[0] != "PUT /api/v1/users/u3/linkedObjects/manager/p1" {
		t.Errorf("status.drift = %v, want the PUT that would add u3", drift)
	}
	for _, call := range calls {
		if !strings.HasPrefix(call, "GET ") {
			t.Errorf("observed: sent %s", call)
		}
	}
	if !reflect.DeepEqual(before, api.Snapshot()) {
		t.Error("observed: the API's objects changed")
	}

	obj.Object["spec"] = spec("u1", "u2")
	if err := c.Update(ctx, obj); err != nil {
		t.Fatal(err)
	}
	calls = nil
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	obj = getObj(t, c, r, req)
	if s, why := readyOf(obj); s != "True" || why != "Observed" {
		t.Fatalf("Ready = %s %s, want True Observed", s, why)
	}
	for _, call := range calls {
		if !strings.HasPrefix(call, "GET ") {
			t.Errorf("observed: sent %s", call)
		}
	}
}

// The guard sends the kind's reads and refuses every other call before it
// leaves; a call it cannot tell is refused.
func TestReadGuard(t *testing.T) {
	restKind := &descriptor.Kind{
		Kind: "Member", Group: "g.example.hfl.dev", Version: "v1alpha1", Plural: "members",
		Shape:  descriptor.Assoc,
		Read:   descriptor.Op{Method: "POST", Path: "/teams/{team}/members:search"},
		Create: &descriptor.Op{Method: "POST", Path: "/teams/{team}/members"},
		Delete: &descriptor.Op{Method: "DELETE", Path: "/teams/{team}/members/{id}"},
	}
	gql := &descriptor.Kind{
		Kind: "Label", Group: "g.example.hfl.dev", Version: "v1alpha1", Plural: "labels",
		Shape:  descriptor.SetShape,
		Read:   descriptor.Op{Path: "/graphql", GraphQL: &descriptor.GraphQL{Operation: "Labels", Query: "query Labels { x }"}},
		Create: &descriptor.Op{Path: "/graphql", GraphQL: &descriptor.GraphQL{Operation: "AddLabel", Query: "mutation AddLabel { x }"}},
	}
	sql := &descriptor.Kind{
		Kind: "Grant", Group: "g.example.hfl.dev", Version: "v1alpha1", Plural: "grants",
		Shape: descriptor.Assoc,
		SQL:   &descriptor.SQL{Read: []descriptor.SQLRead{{Statement: "CALL SYSTEM$GET_TAG('t')"}}},
	}
	for _, tc := range []struct {
		name         string
		kind         *descriptor.Kind
		method, path string
		body         string
		sent         bool
	}{
		{"GET", restKind, "GET", "/teams/t1/members/9", "", true},
		{"the kind's POST read", restKind, "POST", "/teams/t1/members:search", `{}`, true},
		{"a create", restKind, "POST", "/teams/t1/members", `{"id":"9"}`, false},
		{"a delete", restKind, "DELETE", "/teams/t1/members/9", "", false},
		{"a REST body with a query field", restKind, "POST", "/teams/t1/members", `{"query":"avg(x)"}`, false},
		{"an unknown method", restKind, "LIST", "/teams/t1/members", "", false},
		{"a GraphQL query", gql, "POST", "/graphql", `{"query":"query Labels { x }","operationName":"Labels"}`, true},
		{"a GraphQL mutation", gql, "POST", "/graphql", `{"query":"mutation AddLabel { x }","operationName":"AddLabel"}`, false},
		{"a SQL SHOW", sql, "POST", "/api/v2/statements", `{"statement":"SHOW GRANTS TO ROLE r"}`, true},
		{"a SQL read of the kind's own", sql, "POST", "/api/v2/statements", `{"statement":"CALL SYSTEM$GET_TAG('t')"}`, true},
		{"a SQL GRANT", sql, "POST", "/api/v2/statements", `{"statement":"GRANT USAGE ON DATABASE d TO ROLE r"}`, false},
		{"a SQL procedure that is not a read", sql, "POST", "/api/v2/statements", `{"statement":"CALL SYSTEM$SET_TAG('t')"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits++
				_, _ = w.Write([]byte(`{}`))
			}))
			defer srv.Close()
			api := &rest.Client{HTTP: &http.Client{}}
			g := guardReads(api, tc.kind)
			req, _ := http.NewRequest(tc.method, srv.URL+tc.path, strings.NewReader(tc.body))
			_, err := api.HTTP.Do(req)
			var ww *WouldWrite
			if tc.sent {
				if err != nil || hits != 1 {
					t.Fatalf("err %v, %d sent; want it sent", err, hits)
				}
				return
			}
			if !errors.As(err, &ww) || hits != 0 {
				t.Fatalf("err %v, %d sent; want *WouldWrite and nothing sent", err, hits)
			}
			if len(g.refusedCalls()) != 1 {
				t.Errorf("refused %v, want the one call", g.refusedCalls())
			}
			if strings.Contains(ww.Call, "GRANT USAGE ON DATABASE d") {
				t.Errorf("the refusal names values: %q", ww.Call)
			}
		})
	}
}

// A rotating token's expiry moves with it: AdoptAnnotations carries it,
// and the adopted object's rotation reads it until its own status has one.
func TestAdoptStateCarriesRotation(t *testing.T) {
	src := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{
		"id": "t1", "appliedHash": "h1",
		RotationStatus: map[string]any{"expiresAt": "2030-01-02T03:04:05Z", "rotateAt": "2030-01-01T03:04:05Z", "retired": []any{"t0"}},
	}}}
	ann := AdoptAnnotations(src)
	if want := `{"appliedHash":"h1","rotation":{"expiresAt":"2030-01-02T03:04:05Z"}}`; ann[AnnAdoptState] != want {
		t.Fatalf("adopt-state = %s, want %s", ann[AnnAdoptState], want)
	}
	dst := &unstructured.Unstructured{Object: map[string]any{}}
	dst.SetAnnotations(ann)
	exp, retired := rotationState(dst)
	if exp.Format("2006-01-02T15:04:05Z07:00") != "2030-01-02T03:04:05Z" {
		t.Errorf("expiresAt = %v, want the source's", exp)
	}
	if len(retired) != 0 {
		t.Errorf("retired = %v: the source's leftovers are not the destination's to delete", retired)
	}
}
