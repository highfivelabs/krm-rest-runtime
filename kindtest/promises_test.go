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

// A kind that looks for what it made (id.find) never takes over what is only
// named alike.
func TestPromisesOfAFoundKind(t *testing.T) {
	v := &rest.Vendor{Name: "example", CredentialKeys: []string{"token"},
		Authorize: func(r *http.Request, c map[string]string) { r.Header.Set("Authorization", "Bearer "+c["token"]) }}
	Promises(t, []byte(foundYAML), v, nil)
}

const foundYAML = `vendor: example
connection: {group: core.example.hfl.dev, version: v1alpha1, kind: Connection}
kinds:
- kind: Snapshot
  group: compute.example.hfl.dev
  version: v1alpha1
  plural: snapshots
  shape: crud
  create: {method: POST, path: "/v2/disks/{disk_id}/snapshots"}
  read: {method: GET, path: "/v2/snapshots/{id}"}
  delete: {method: DELETE, path: "/v2/snapshots/{id}"}
  params: [{name: disk_id, field: disk_id}]
  id:
    param: id
    from: id
    find: {method: GET, path: "/v2/disks/{disk_id}/snapshots", find: {list: snapshots}, match: {name: "{name}"}}
  envelope: snapshot
  sample: {disk_id: "1", name: before-upgrade}
`
