// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package fake

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
)

// Two link kinds read on one parent answer together, and a call that undoes
// by a literal null is not taken for the call that makes the link.
func TestLinkKindsOnOneParent(t *testing.T) {
	f, err := descriptor.Parse([]byte(`vendor: example
connection: {group: core.example.hfl.dev, version: v1alpha1, kind: Connection}
kinds:
- kind: Route
  group: n.example.hfl.dev
  version: v1alpha1
  plural: routes
  shape: assoc
  link: {at: routes, key: destination, field: destination}
  create: {method: POST, path: "/networks/{id}/add_route", request: {destination: "{destination}"}}
  read: {method: GET, path: "/networks/{id}"}
  delete: {method: POST, path: "/networks/{id}/delete_route", request: {destination: "{destination}"}}
  params: [{name: id, field: id}]
  sample: {id: n1, destination: 10.0.0.0/24}
- kind: Rdns
  group: n.example.hfl.dev
  version: v1alpha1
  plural: rdns
  shape: assoc
  link: {at: dns_ptr, key: ip, field: ip}
  create: {method: POST, path: "/networks/{id}/change_dns_ptr", request: {ip: "{ip}", dns_ptr: "{dns_ptr}"}}
  read: {method: GET, path: "/networks/{id}"}
  delete: {method: POST, path: "/networks/{id}/change_dns_ptr", request: {ip: "{ip}", dns_ptr: null}}
  params: [{name: id, field: id}]
  sample: {id: n1, ip: 203.0.113.10, dns_ptr: a.example.com}
`))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(f))
	defer srv.Close()
	post := func(path, body string) {
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s %s: %s", path, body, resp.Status)
		}
	}
	read := func() string {
		resp, err := http.Get(srv.URL + "/networks/n1")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		b, _ := json.Marshal(out)
		return string(b)
	}
	post("/networks/n1/change_dns_ptr", `{"ip":"203.0.113.10","dns_ptr":"a.example.com"}`)
	// Routes come first and have none: the read still answers the other kind's.
	if got, want := read(), `{"dns_ptr":[{"ip":"203.0.113.10"}]}`; got != want {
		t.Fatalf("read %s, want %s", got, want)
	}
	post("/networks/n1/add_route", `{"destination":"10.0.0.0/24"}`)
	if got, want := read(), `{"dns_ptr":[{"ip":"203.0.113.10"}],"routes":[{"destination":"10.0.0.0/24"}]}`; got != want {
		t.Fatalf("read %s, want %s", got, want)
	}
	post("/networks/n1/change_dns_ptr", `{"ip":"203.0.113.10","dns_ptr":null}`)
	if got, want := read(), `{"routes":[{"destination":"10.0.0.0/24"}]}`; got != want {
		t.Fatalf("after the reset: read %s, want %s", got, want)
	}
}

func TestLiteralsMatchListsAndNull(t *testing.T) {
	tmpl := map[string]any{"apply_to": []any{map[string]any{"type": "server", "server": map[string]any{"id": "{server}"}}}}
	for body, want := range map[string]bool{
		`{"apply_to":[{"type":"server","server":{"id":42}}]}`:          true,
		`{"apply_to":[{"type":"label_selector","label_selector":{}}]}`: false,
		`{"apply_to":[]}`: false,
	} {
		var sent any
		if err := json.Unmarshal([]byte(body), &sent); err != nil {
			t.Fatal(err)
		}
		if got := literalsMatch(tmpl, sent); got != want {
			t.Errorf("literalsMatch(%s) = %v, want %v", body, got, want)
		}
	}
	reset := map[string]any{"dns_ptr": nil}
	if !literalsMatch(reset, map[string]any{"dns_ptr": nil}) || literalsMatch(reset, map[string]any{"dns_ptr": "a"}) || literalsMatch(reset, map[string]any{}) {
		t.Error("a literal null matches only a null that is sent")
	}
}
