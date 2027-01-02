// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package crdcheck

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"testing"

	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
)

// The address rules gen/krmgen.py writes, run as the API server runs them on
// an update: testdata/address_crd.json is its output (gen/address_test.py).
func TestAddressRules(t *testing.T) {
	data, err := os.ReadFile("testdata/address_crd.json")
	if err != nil {
		t.Fatal(err)
	}
	crd := &apiextensionsv1.CustomResourceDefinition{}
	if err := json.Unmarshal(data, crd); err != nil {
		t.Fatal(err)
	}
	internal := &apiextensions.JSONSchemaProps{}
	if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(Schema(crd, "v1alpha1"), internal, nil); err != nil {
		t.Fatal(err)
	}
	s, err := schema.NewStructural(internal)
	if err != nil {
		t.Fatal(err)
	}
	validator := cel.NewValidator(s, true, celconfig.PerCallLimit)
	type m = map[string]any
	all := m{"project": "p1", "num": int64(7), "cf-region": "eu", "attributes": m{"qualifiedName": "q"}, "name": "n"}
	addr := m{"project": "p1", "num": "7", "cf-region": "eu", "attributes.qualifiedName": "q"}
	with := func(k string, v any) m {
		out := maps.Clone(all)
		if v == nil {
			delete(out, k)
		} else {
			out[k] = v
		}
		return out
	}
	byReference := with("project", nil)
	byReference["fieldRefs"] = m{"project": m{"kind": "Project", "name": "p"}}
	for name, c := range map[string]struct {
		was, address, next m
		ok                 bool
	}{
		"no address yet":              {all, nil, with("project", "p2"), true},
		"another field":               {all, addr, with("name", "m"), true},
		"changed":                     {all, addr, with("project", "p2"), false},
		"an integer changed":          {all, addr, with("num", int64(8)), false},
		"a dashed name changed":       {all, addr, with("cf-region", "us"), false},
		"a nested field changed":      {all, addr, with("attributes", m{"qualifiedName": "z"}), false},
		"its parent removed":          {all, addr, with("attributes", nil), false},
		"removed":                     {all, addr, with("project", nil), false},
		"back to the recorded":        {with("project", "p2"), addr, all, true},
		"an integer back":             {with("num", int64(8)), addr, all, true},
		"differs already, other edit": {with("project", "p2"), addr, with("project", "p2"), true},
		"to a reference":              {all, addr, byReference, true},
		"from a reference":            {byReference, addr, all, true},
		"from a reference elsewhere":  {byReference, addr, with("project", "p2"), false},
		"made without, set later":     {with("project", nil), m{"project": ""}, all, false},
		"not recorded, set later":     {with("project", nil), m{"num": "7"}, all, true},
	} {
		old := m{"spec": c.was}
		if c.address != nil {
			old["status"] = m{"address": c.address}
		}
		next := m{"spec": c.next, "status": old["status"]}
		errs, _ := validator.Validate(context.Background(), nil, s, next, old, celconfig.RuntimeCELCostBudget)
		if (len(errs) == 0) != c.ok {
			t.Errorf("%s: allowed %v, want %v: %v", name, len(errs) == 0, c.ok, errs)
		}
	}
}
