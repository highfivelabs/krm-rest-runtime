// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package kindtest

import (
	"net/http"
	"os"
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

func promised(t *testing.T, seeds, kinds string) {
	t.Helper()
	if os.Getenv("PROMISE_SEEDS") == "" {
		t.Setenv("PROMISE_SEEDS", seeds)
	}
	v := &rest.Vendor{Name: "example", CredentialKeys: []string{"token"},
		Authorize: func(r *http.Request, c map[string]string) { r.Header.Set("Authorization", "Bearer "+c["token"]) }}
	Promises(t, []byte("vendor: example\nconnection: {group: core.example.hfl.dev, version: v1alpha1, kind: Connection}\nkinds:\n"+kinds), v, nil)
}

// A delete that names what it removes by a field of the spec removes what was
// made, whatever the field says by then.
func TestPromisesOfADeleteThatNamesAField(t *testing.T) {
	promised(t, "60", `
- kind: Grant
  group: iam.example.hfl.dev
  version: v1alpha1
  plural: grants
  shape: crud
  create: {method: POST, path: "/v2/roles/{role_id}/grants", request: {members: ["{member_id}"]}}
  read: {method: GET, path: "/v2/roles/{role_id}/grants", find: {list: data, field: member_id, param: id}}
  delete: {method: POST, path: "/v2/roles/{role_id}/grants/remove", request: {members: ["{member_id}"]}}
  params: [{name: role_id, field: role_id}]
  id: {param: id, from: member_id}
  sample: {role_id: "1", member_id: amy}
`)
}

// A create that replaces what is at its ID (a PUT, or the update's own
// request) is not sent over what the object did not make.
func TestPromisesOfACreateThatReplaces(t *testing.T) {
	promised(t, "60", `
- kind: Entry
  group: catalog.example.hfl.dev
  version: v1alpha1
  plural: entries
  shape: crud
  create: {method: PUT, path: /v2/entries}
  read: {method: GET, path: "/v2/entries/{id}"}
  update: {method: PUT, path: "/v2/entries/{id}"}
  delete: {method: DELETE, path: "/v2/entries/{id}"}
  id: {param: id, from: name}
  sample: {name: payments, owner: amy}
- kind: Component
  group: catalog.example.hfl.dev
  version: v1alpha1
  plural: components
  shape: crud
  create: {method: POST, path: /v2/components}
  read: {method: GET, path: "/v2/components/{id}"}
  update: {method: POST, path: /v2/components}
  delete: {method: DELETE, path: "/v2/components/{id}"}
  id: {param: id, from: "component-{number}"}
  sample: {number: 7, owner: amy}
- kind: Config
  group: catalog.example.hfl.dev
  version: v1alpha1
  plural: configs
  shape: crud
  create: {method: PUT, path: /v2/configs, body: {id: "{provider}"}}
  read: {method: GET, path: "/v2/configs/{id}"}
  update: {method: PUT, path: /v2/configs, body: {id: "{provider}"}}
  delete: {method: DELETE, path: "/v2/configs/{id}"}
  params: [{name: provider, field: provider}]
  id: {param: id, from: id}
  sample: {provider: north, owner: amy}
- kind: Setting
  group: catalog.example.hfl.dev
  version: v1alpha1
  plural: settings
  shape: crud
  create: {method: PUT, path: /v2/settings, body: {id: "{provider}"}}
  read: {method: GET, path: "/v2/settings/{id}"}
  update: {method: PUT, path: /v2/settings, body: {id: "{provider}"}}
  delete: {method: DELETE, path: "/v2/settings/{id}"}
  params: [{name: provider, field: provider}]
  id: {param: id, from: id}
  sample: {id: unused, provider: north, owner: amy}
`)
}

// A delete whose header is of the resource as the API has it reads it first,
// where nothing of it is recorded yet (one taken over and deleted at once).
func TestPromisesOfADeleteByTheCurrentResource(t *testing.T) {
	promised(t, "200", `
- kind: Rule
  group: assist.example.hfl.dev
  version: v1alpha1
  plural: rules
  shape: crud
  create: {method: POST, path: /v2/rules}
  read: {method: GET, path: "/v2/rules/{id}"}
  delete: {method: DELETE, path: "/v2/rules/{id}", headers: {X-Resource-Scope: "{current.scope}"}}
  id: {param: id, from: id}
  sample: {name: nightly, scope: user}
`)
}

// A member of a list of IDs can be taken over by adopt-id: the ID is all the
// API says of it.
func TestPromisesOfAListedID(t *testing.T) {
	promised(t, "200", `
- kind: Membership
  group: identity.example.hfl.dev
  version: v1alpha1
  plural: memberships
  shape: crud
  create: {method: POST, path: "/v2/groups/{groupId}/membership"}
  read: {method: GET, path: "/v2/groups/{groupId}/membership", find: {list: memberIds, param: memberId}}
  delete: {method: DELETE, path: "/v2/groups/{groupId}/membership/{memberId}"}
  params: [{name: groupId, field: groupid}]
  id: {param: memberId, from: id}
  compareReturnedOnly: true
  sample: {groupid: g1, memberId: amy}
`)
}

// The test's own reading: a resource named by a number and path fields is the
// object's identity too, and a read sent by POST writes nothing.
func TestPromisesHarness(t *testing.T) {
	promised(t, "60", `
- kind: Share
  group: project.example.hfl.dev
  version: v1alpha1
  plural: shares
  shape: crud
  create: {method: POST, path: "/v2/projects/{projectId}/share"}
  read: {method: GET, path: "/v2/projects/{projectId}", find: {list: shared, field: team, param: team}}
  delete: {method: DELETE, path: "/v2/projects/{projectId}/share/{team}"}
  params: [{name: projectId, field: projectid}]
  id: {param: team, from: "{team}"}
  sample: {projectid: p1, team: 7}
- kind: Role
  group: incident.example.hfl.dev
  version: v1alpha1
  plural: roles
  shape: crud
  create: {method: POST, path: /v2/RolesService.CreateRole}
  read: {method: POST, path: /v2/RolesService.GetRole, body: {roleID: "{id}"}}
  delete: {method: POST, path: /v2/RolesService.DeleteRole, body: {roleID: "{id}"}}
  id: {param: id, from: roleID}
  sample: {name: commander}
`)
}
