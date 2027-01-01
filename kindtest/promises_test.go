// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package kindtest

import (
	"net/http"
	"testing"

	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// The four promises, under seeded faults (promises.go).
func TestPromises(t *testing.T) {
	v := &rest.Vendor{Name: "example", CredentialKeys: []string{"token"},
		Authorize: func(r *http.Request, c map[string]string) { r.Header.Set("Authorization", "Bearer "+c["token"]) }}
	Promises(t, typesYAML, v, nil)
}
