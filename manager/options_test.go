// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// The manager never caches Secrets: each is read by name, from the API
// server, so nothing lists or watches them.
func TestSecretsAreNotCached(t *testing.T) {
	o := managerOptions(Options{Vendor: &rest.Vendor{Name: "v"}}, runtime.NewScheme(), "0", "0", nil, false)
	if o.Client.Cache == nil {
		t.Fatal("no client cache options")
	}
	for _, obj := range o.Client.Cache.DisableFor {
		if _, ok := obj.(*corev1.Secret); ok {
			return
		}
	}
	t.Errorf("Secrets are cached: DisableFor %v", o.Client.Cache.DisableFor)
}

// With no --namespaces the manager watches every namespace; with some, only
// those, under a leader election of its own.
func TestNamespaces(t *testing.T) {
	v := Options{Vendor: &rest.Vendor{Name: "v"}}
	all := managerOptions(v, runtime.NewScheme(), "0", "0", nil, true)
	if all.Cache.DefaultNamespaces != nil {
		t.Errorf("no --namespaces: DefaultNamespaces = %v, want every namespace", all.Cache.DefaultNamespaces)
	}
	if all.LeaderElectionID != "v-krm-extensions.hfl.dev" {
		t.Errorf("no --namespaces: LeaderElectionID = %q", all.LeaderElectionID)
	}

	ns := Namespaces(" team-b,team-a,,team-b ")
	if want := []string{"team-a", "team-b"}; !reflect.DeepEqual(ns, want) {
		t.Fatalf("Namespaces = %v, want %v", ns, want)
	}
	some := managerOptions(v, runtime.NewScheme(), "0", "0", ns, true)
	if len(some.Cache.DefaultNamespaces) != 2 {
		t.Errorf("DefaultNamespaces = %v, want team-a and team-b", some.Cache.DefaultNamespaces)
	}
	for _, n := range ns {
		if _, ok := some.Cache.DefaultNamespaces[n]; !ok {
			t.Errorf("%s is not watched", n)
		}
	}
	other := managerOptions(v, runtime.NewScheme(), "0", "0", []string{"team-c"}, true)
	if some.LeaderElectionID == all.LeaderElectionID || some.LeaderElectionID == other.LeaderElectionID {
		t.Errorf("leader election IDs %q, %q, %q: a namespaced manager must not share one", all.LeaderElectionID, some.LeaderElectionID, other.LeaderElectionID)
	}
	if len(some.LeaderElectionID) > 63 {
		t.Errorf("LeaderElectionID %q is longer than a Lease name may be", some.LeaderElectionID)
	}
	if Namespaces("") != nil {
		t.Error(`Namespaces("") is not nil (every namespace)`)
	}
}
