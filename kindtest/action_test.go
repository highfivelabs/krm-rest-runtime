// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package kindtest

import (
	"path/filepath"
	"testing"
)

// Fields changed by calls of their own (Kind.Actions), as DigitalOcean
// changes a droplet: no update, and POST .../actions with a type per
// change, each answering an action that is read until it is completed. A
// resize powers the droplet off first when it is on, and on again after:
// three calls on one path, which the fake tells apart by their type.
// The volume has an update for its description and an action for its size.
func TestEveryKindActions(t *testing.T) {
	EveryKind(t, []byte(actionTypes), stateVendor, nil)
}

// actionTypes: a droplet with no update, resized by three calls on one
// path, and a volume with an update and a resize action.
const actionTypes = `vendor: example
connection: {group: core.example.hfl.dev, version: v1alpha1, kind: Connection}
kinds:
- kind: Droplet
  group: compute.example.hfl.dev
  version: v1alpha1
  plural: droplets
  shape: crud
  create: {method: POST, path: /v2/droplets}
  read: {method: GET, path: "/v2/droplets/{droplet_id}"}
  delete: {method: DELETE, path: "/v2/droplets/{droplet_id}"}
  id: {param: droplet_id, from: id}
  envelope: droplet
  actions:
  - fields: [size]
    calls:
    - method: POST
      path: "/v2/droplets/{droplet_id}/actions"
      body: {type: power_off}
      when: {status: active}
      await: {id: action/id, path: "/v2/actions/{id}", status: action/status, done: [completed], failed: [errored]}
    - method: POST
      path: "/v2/droplets/{droplet_id}/actions"
      request: {type: resize, size: "{size}", disk: "{disk}"}
      await: {id: action/id, path: "/v2/actions/{id}", status: action/status, done: [completed], failed: [errored]}
    - method: POST
      path: "/v2/droplets/{droplet_id}/actions"
      body: {type: power_on}
      when: {status: active}
      await: {id: action/id, path: "/v2/actions/{id}", status: action/status, done: [completed], failed: [errored]}
  serverFields: {status: active}
  sample: {name: web-1, region: nyc3, size: s-1vcpu-1gb, image: ubuntu-24-04-x64}
- kind: Volume
  group: storage.example.hfl.dev
  version: v1alpha1
  plural: volumes
  shape: crud
  create: {method: POST, path: /v2/volumes}
  read: {method: GET, path: "/v2/volumes/{volume_id}"}
  update: {method: PATCH, path: "/v2/volumes/{volume_id}"}
  delete: {method: DELETE, path: "/v2/volumes/{volume_id}"}
  id: {param: volume_id, from: id}
  envelope: volume
  actions:
  - fields: [size_gigabytes]
    calls:
    - method: POST
      path: "/v2/volumes/{volume_id}/actions"
      request: {type: resize, size_gigabytes: "{size_gigabytes}", region: "{current.region}"}
  sample: {name: data-1, region: nyc3, size_gigabytes: 10, description: logs}
`

// A rehearsal of kinds with actions records and replays: its drift step
// changes the field outside the controller through the field's action, as
// a person in the console would, there being no update to send it by.
func TestRehearseActions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cassettes")
	t.Setenv(EnvLiveRecords, filepath.Join(t.TempDir(), "records.json"))
	t.Setenv(EnvLiveCassettes, dir)
	t.Setenv(EnvFakeRecord, "1")
	t.Run("record", func(t *testing.T) {
		Rehearse(t, []byte(actionTypes), stateVendor, nil, []byte("secret: s\nkinds: []\n"))
	})
	if t.Failed() {
		t.FailNow()
	}
	t.Setenv(EnvFakeRecord, "")
	Rehearse(t, []byte(actionTypes), stateVendor, nil, []byte("secret: s\nkinds: []\n"))
}
