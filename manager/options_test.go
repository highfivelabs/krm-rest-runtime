// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// The manager never caches Secrets: each is read by name, from the API
// server, so nothing lists or watches them.
func TestSecretsAreNotCached(t *testing.T) {
	o := managerOptions(Options{Vendor: &rest.Vendor{Name: "v"}}, runtime.NewScheme(), "0", "0", false)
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
