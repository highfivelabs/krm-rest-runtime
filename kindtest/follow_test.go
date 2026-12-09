// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package kindtest

import "testing"

// Calls a single write cannot make:
//   - a create that is an action, waited for, its object found by name (a
//     DigitalOcean droplet snapshot);
//   - a link read back on its parent, named by a path param sent in the body;
//   - a link whose writes send what the parent's read answers ({current.*});
//   - an update followed by a call that makes the new version the default
//     (Op.Then);
//   - an object adopted by the ID its parent's read names, and forgotten;
//   - settings beside the base URL's version (/../v2/), written as slugs and
//     read as objects;
//   - two settings kinds with objects of their own on one resource, one of
//     whose writes replaces the whole object (Op.Merge).
func TestEveryKindFollowing(t *testing.T) {
	EveryKind(t, []byte(followTypes), stateVendor, nil)
}

const followTypes = `vendor: example
connection: {group: core.example.hfl.dev, version: v1alpha1, kind: Connection}
kinds:
- kind: Snapshot
  group: compute.example.hfl.dev
  version: v1alpha1
  plural: snapshots
  shape: crud
  create:
    method: POST
    path: /v2/droplets/{droplet_id}/actions
    request: {type: snapshot, name: "{name}"}
    await: {id: action/id, path: "/v2/actions/{id}", status: action/status, done: [completed], failed: [errored]}
  read: {method: GET, path: "/v2/snapshots/{id}"}
  delete: {method: DELETE, path: "/v2/snapshots/{id}"}
  params: [{name: droplet_id, field: droplet_id}]
  id:
    param: id
    from: id
    find: {method: GET, path: "/v2/droplets/{droplet_id}/snapshots", find: {list: snapshots}, match: {name: "{name}"}}
  envelope: snapshot
  sample: {droplet_id: "1", name: before-upgrade}
- kind: Attachment
  group: ai.example.hfl.dev
  version: v1alpha1
  plural: attachments
  shape: assoc
  create: {method: POST, path: "/v2/agents/{agent_uuid}/knowledge_bases/{knowledge_base_uuid}"}
  read: {method: GET, path: "/v2/agents/{agent_uuid}"}
  delete: {method: DELETE, path: "/v2/agents/{agent_uuid}/knowledge_bases/{knowledge_base_uuid}"}
  link: {at: knowledge_bases, field: knowledge_base_uuid, key: uuid}
  params:
  - {name: agent_uuid, field: agent_uuid}
  - {name: knowledge_base_uuid, field: knowledge_base_uuid, inBody: true}
  envelope: agent
  sample: {agent_uuid: a-1, knowledge_base_uuid: kb-1}
- kind: PolicyAssignment
  group: policy.example.hfl.dev
  version: v1alpha1
  plural: policyassignments
  shape: assoc
  create:
    method: PUT
    path: /assignments/{hash}
    request: {assigned: true, policy_id: "{policy_id}", expected: {policy_ids: "{current.policy_ids}"}}
  read: {method: GET, path: "/assignments/{hash}"}
  delete:
    method: PUT
    path: /assignments/{hash}
    request: {assigned: false, policy_id: "{policy_id}", expected: {policy_ids: "{current.policy_ids}"}}
  link: {at: policy_ids, field: policy_id}
  params: [{name: hash, field: hash}]
  envelope: data
  sample: {hash: h-1, policy_id: p-1}
- kind: Prompt
  group: ai.example.hfl.dev
  version: v1alpha1
  plural: prompts
  shape: crud
  create: {method: POST, path: /prompts}
  read: {method: GET, path: "/prompts/{promptId}"}
  update:
    method: PUT
    path: /prompts/{promptId}
    then:
      method: PUT
      path: /prompts/{promptId}/makeDefault
      lookup: {method: GET, path: "/prompts/{promptId}/versions", match: {id: "{answer.version_id}"}}
      request: {version: "{found.version}"}
      numbers: [version]
  delete: {method: DELETE, path: "/prompts/{promptId}"}
  id: {param: promptId, from: id}
  serverFields: {version_id: v-2}
  sample: {name: greeting, template: hello}
- kind: DefaultGuardrail
  group: workspace.example.hfl.dev
  version: v1alpha1
  plural: defaultguardrails
  shape: crud
  read: {method: GET, path: "/guardrails/{id}"}
  update: {method: PATCH, path: "/guardrails/{id}"}
  params: [{name: workspace_id, field: workspace_id}]
  id: {param: id, from: id}
  adopt: {method: GET, path: "/workspaces/{workspace_id}", match: {}, find: {list: data}, id: default_guardrail_id}
  envelope: data
  forget: it is there when the workspace is
  sample: {workspace_id: w-1, name: default}
- kind: OrganisationDefaults
  group: organisation.example.hfl.dev
  version: v1alpha1
  plural: organisationdefaults
  shape: settings
  read: {method: GET, path: /../v2/admin/organisation/defaults}
  update: {method: PUT, path: /../v2/admin/organisation/defaults}
  compare: {"input_guardrails[]": slugObject}
  sample: {input_guardrails: [pg-input]}
- kind: WorkspaceDefaults
  group: workspace.example.hfl.dev
  version: v1alpha1
  plural: workspacedefaults
  shape: settings
  read: {method: GET, path: "/admin/workspaces/{workspaceId}"}
  update: {method: PUT, path: "/admin/workspaces/{workspaceId}"}
  params: [{name: workspaceId, field: workspaceID}]
  envelope: defaults
  bodyEnvelope: defaults
  sample: {workspaceID: ws-1, is_default: 1}
- kind: SecuritySettings
  group: workspace.example.hfl.dev
  version: v1alpha1
  plural: securitysettings
  shape: settings
  read: {method: GET, path: "/admin/workspaces/{workspaceId}"}
  update: {method: PUT, path: "/admin/workspaces/{workspaceId}", merge: true}
  params: [{name: workspaceId, field: workspaceID}]
  envelope: security_settings
  bodyEnvelope: security_settings
  sample: {workspaceID: ws-1, membersViewLogs: true}
`
