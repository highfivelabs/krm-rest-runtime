// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package kindtest

import "testing"

// A kind that settles on a status (Kind.Settle): the fake answers the
// first ready one, whatever its server fields' sample says (a database
// cluster's creating), so a rehearsal is Ready at once.
func TestEveryKindSettle(t *testing.T) {
	EveryKind(t, []byte(`vendor: example
connection: {group: core.example.hfl.dev, version: v1alpha1, kind: Connection}
kinds:
- kind: DatabaseCluster
  group: database.example.hfl.dev
  version: v1alpha1
  plural: databaseclusters
  shape: crud
  create: {method: POST, path: /v2/databases}
  read: {method: GET, path: "/v2/databases/{uuid}"}
  update: {method: PUT, path: "/v2/databases/{uuid}"}
  delete: {method: DELETE, path: "/v2/databases/{uuid}"}
  id: {param: uuid, from: id}
  envelope: database
  settle: {field: status, ready: [online], failed: [error]}
  serverFields: {status: creating}
  sample: {name: db-1, engine: pg, size: db-s-1vcpu-1gb}
- kind: KubernetesCluster
  group: kubernetes.example.hfl.dev
  version: v1alpha1
  plural: kubernetesclusters
  shape: crud
  create: {method: POST, path: /v2/kubernetes/clusters}
  read: {method: GET, path: "/v2/kubernetes/clusters/{cluster_id}"}
  update: {method: PUT, path: "/v2/kubernetes/clusters/{cluster_id}"}
  delete: {method: DELETE, path: "/v2/kubernetes/clusters/{cluster_id}"}
  id: {param: cluster_id, from: id}
  envelope: kubernetes_cluster
  settle: {field: status.state, ready: [running], failed: [error, invalid]}
  serverFields: {status: {}}
  sample: {name: k8s-1, region: nyc1, version: "1.31"}
`), stateVendor, nil)
}
