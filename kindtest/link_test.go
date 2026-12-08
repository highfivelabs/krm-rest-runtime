// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package kindtest

import (
	"path/filepath"
	"testing"
)

// Links made and undone by action calls and read back on the parent
// (Kind.Link), as DigitalOcean's: a volume attachment, read as the
// volume's droplet_ids, made by POST .../actions {"type": "attach"} on the
// path a volume's resize action takes too; a reserved IP assignment, read
// as the IP's droplet object; and a project resource, undone by moving it
// to the default project, a path the create's template matches too.
func TestEveryKindLinks(t *testing.T) {
	EveryKind(t, []byte(linkTypes), stateVendor, nil)
}

const linkAwait = `{id: action/id, path: "/v2/actions/{id}", status: action/status, done: [completed], failed: [errored]}`

var linkTypes = `vendor: example
connection: {group: core.example.hfl.dev, version: v1alpha1, kind: Connection}
kinds:
- kind: Volume
  group: storage.example.hfl.dev
  version: v1alpha1
  plural: volumes
  shape: crud
  create: {method: POST, path: /v2/volumes}
  read: {method: GET, path: "/v2/volumes/{volume_id}"}
  delete: {method: DELETE, path: "/v2/volumes/{volume_id}"}
  id: {param: volume_id, from: id}
  envelope: volume
  actions:
  - fields: [size_gigabytes]
    calls:
    - method: POST
      path: "/v2/volumes/{volume_id}/actions"
      request: {type: resize, size_gigabytes: "{size_gigabytes}", region: "{region}"}
      await: ` + linkAwait + `
  sample: {name: data-1, region: nyc3, size_gigabytes: 10}
- kind: VolumeAttachment
  group: storage.example.hfl.dev
  version: v1alpha1
  plural: volumeattachments
  shape: assoc
  params: [{name: volume_id, field: volume_id}]
  create:
    method: POST
    path: "/v2/volumes/{volume_id}/actions"
    request: {type: attach, droplet_id: "{droplet_id}", region: "{region}"}
    await: ` + linkAwait + `
  read: {method: GET, path: "/v2/volumes/{volume_id}"}
  delete:
    method: POST
    path: "/v2/volumes/{volume_id}/actions"
    request: {type: detach, droplet_id: "{droplet_id}", region: "{region}"}
    await: ` + linkAwait + `
  envelope: volume
  link: {at: droplet_ids, field: droplet_id}
  sample: {volume_id: 7724db7c-e098-11e5-b522-000f53304e51, droplet_id: 3164444, region: nyc3}
- kind: ReservedIpAssignment
  group: network.example.hfl.dev
  version: v1alpha1
  plural: reservedipassignments
  shape: assoc
  params: [{name: reserved_ip, field: ip}]
  create:
    method: POST
    path: "/v2/reserved_ips/{reserved_ip}/actions"
    request: {type: assign, droplet_id: "{droplet_id}"}
    await: ` + linkAwait + `
  read: {method: GET, path: "/v2/reserved_ips/{reserved_ip}"}
  delete:
    method: POST
    path: "/v2/reserved_ips/{reserved_ip}/actions"
    request: {type: unassign}
    await: ` + linkAwait + `
  envelope: reserved_ip
  link: {at: droplet, key: id, one: true, field: droplet_id}
  sample: {ip: 45.55.96.47, droplet_id: 3164444}
- kind: ProjectResource
  group: project.example.hfl.dev
  version: v1alpha1
  plural: projectresources
  shape: assoc
  params: [{name: project_id, field: project_id}]
  create:
    method: POST
    path: "/v2/projects/{project_id}/resources"
    request: {resources: ["{urn}"]}
  read: {method: GET, path: "/v2/projects/{project_id}/resources", find: {list: resources}}
  delete:
    method: POST
    path: /v2/projects/default/resources
    request: {resources: ["{urn}"]}
  sample: {project_id: 4e1bfbc3-dc3e-41f2-a18f-1b4d7ba71679, urn: "do:droplet:3164444"}
`

// A rehearsal of link kinds records and replays.
func TestRehearseLinks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cassettes")
	t.Setenv(EnvLiveRecords, filepath.Join(t.TempDir(), "records.json"))
	t.Setenv(EnvLiveCassettes, dir)
	t.Setenv(EnvFakeRecord, "1")
	t.Run("record", func(t *testing.T) {
		Rehearse(t, []byte(linkTypes), stateVendor, nil, []byte("secret: s\nkinds: []\n"))
	})
	if t.Failed() {
		t.FailNow()
	}
	t.Setenv(EnvFakeRecord, "")
	Rehearse(t, []byte(linkTypes), stateVendor, nil, []byte("secret: s\nkinds: []\n"))
}
