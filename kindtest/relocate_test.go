// SPDX-License-Identifier: Apache-2.0

package kindtest

import (
	"net/http"
	"os"
	"testing"

	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// Every kind of the test vendor moves between clusters, and back, without
// a write.
func TestRelocation(t *testing.T) {
	data, err := os.ReadFile("testdata/types.yaml")
	if err != nil {
		t.Fatal(err)
	}
	Relocation(t, data, &rest.Vendor{Name: "example", CredentialKeys: []string{"token"}}, nil, nil)
}

// The same for kinds that mix GraphQL and REST.
func TestRelocationMixed(t *testing.T) {
	Relocation(t, mixedTypes, mixedVendor(), nil, nil)
}

// The same for every SQL mode: an object taken over by adopt-id, settings
// and grants read before they are written.
func TestRelocationSQL(t *testing.T) {
	v := &rest.Vendor{Name: "example", CredentialKeys: []string{"token"},
		Authorize: func(r *http.Request, c map[string]string) { r.Header.Set("Authorization", "Bearer "+c["token"]) }}
	Relocation(t, sqlTypesYAML, v, nil, nil)
}
