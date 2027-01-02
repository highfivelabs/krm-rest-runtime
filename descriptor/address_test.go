// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package descriptor

import (
	"slices"
	"testing"
)

// A body field is part of the address only when something finds the object
// by it. gen/address_test.py holds the same cases.
func TestAddressFieldsOfBodyFields(t *testing.T) {
	base := func() Kind {
		return Kind{
			Shape:  Upsert,
			Read:   Op{Method: "GET", Path: "/zones/{zone}/hosts/{host}"},
			Update: &Op{Method: "PUT", Path: "/zones/{zone}/hosts"},
			Delete: &Op{Method: "PUT", Path: "/zones/{zone}/hosts", Body: map[string]any{"host": "{host}", "cert": "{cert}", "enabled": nil}},
			Params: []Param{{Name: "zone", Field: "zone"}, {Name: "host", Field: "host", InBody: true}, {Name: "cert", Field: "cert", InBody: true}},
		}
	}
	for _, c := range []struct {
		name string
		edit func(*Kind)
		cert bool
	}{
		{"only written", func(*Kind) {}, false},
		{"only in the create's body", func(k *Kind) { k.Delete.Body = nil; k.Create = &Op{Body: map[string]any{"c": "{cert}"}} }, false},
		{"the read's path", func(k *Kind) { k.Read.Path += "/certs/{cert}" }, true},
		{"the delete's path", func(k *Kind) { k.Delete.Path += "/{cert}" }, true},
		{"a query", func(k *Kind) { k.Read.Query = map[string]string{"c": "{cert}"} }, true},
		{"the read's body", func(k *Kind) { k.Read.Body = map[string]any{"ids": []any{"{cert}"}} }, true},
		{"the update names it in its own body", func(k *Kind) { k.Update.Body = map[string]any{"id": "{cert}"} }, true},
		{"the key the read matches", func(k *Kind) { k.Read.Find = &Find{Field: "cert", Param: "cert"} }, true},
		{"the key the lookup matches", func(k *Kind) {
			k.ID = &ID{Param: "id", Find: &Adopt{Match: map[string]string{"certificate": "{cert}"}}}
		}, true},
		{"a delete of a kind with no update", func(k *Kind) { k.Update = nil }, true},
		{"a delete of a kind with no update that sends the spec", func(k *Kind) { k.Update, k.Delete.Body, k.Delete.SendBody = nil, nil, true }, true},
		{"one that carries the field", func(k *Kind) { k.Update, k.Delete.Body, k.Delete.Carry = nil, nil, []string{"cert"} }, true},
		{"only a sample and a Terraform name", func(k *Kind) {
			k.Sample, k.Terraform = map[string]any{"rule": "use {cert}"}, []string{"{cert}"}
		}, false},
		{"an association", func(k *Kind) { k.Shape = Assoc }, true},
	} {
		k := base()
		c.edit(&k)
		want := []string{"host", "zone"}
		if c.cert {
			want = []string{"cert", "host", "zone"}
		}
		if got := k.AddressFields(); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", c.name, got, want)
		}
	}
}
