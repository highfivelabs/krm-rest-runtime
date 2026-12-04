# Moving a resource between clusters

A resource that one cluster's object manages can be handed to another
cluster's object, and back, without the vendor's resource being written,
re-created or deleted. Bundt does this when it moves a tenant from one
Cluster shard to another (an upgrade is such a move); the same steps hand
a resource from one kind to another that stands for it.

This page has the steps, what each extension supports (the matrix), and
how the steps are tested.

## The steps

Two objects never manage one resource at once: the source lets go before
the destination takes over.

1. **Fence the source.** `krm.hfl.dev/reconcile-policy: pause`. Its
   controller sends nothing from then on, not even a read, and adds a
   `Paused` condition; the rest of the status stays as it was.
2. **Release it.** `krm.hfl.dev/deletion-policy: abandon`, then delete the
   object. The finalizer goes and no delete is sent. Neither the
   Connection nor the objects it refers to need to exist any more. (A
   paused or observed object is released the same way when deleted: only
   a managed one is ever deleted in the API.)
3. **Adopt it, observed first.** On the destination, apply the same spec
   with:
   - `krm.hfl.dev/adopt-id`: the source's `status.id` (kinds without an
     ID, whose path is all spec fields, need none);
   - `krm.hfl.dev/adopt-state`: `{"appliedHash": "<the source's status.appliedHash>"}`;
   - `krm.hfl.dev/reconcile-policy: observe`.

   `reconciler.AdoptAnnotations(source)` builds the first two from the
   source object.

   The resource is read and never written. `status.drift` lists each spec
   field the API holds differently; `status.unverifiable` lists each one
   no read can show (write-only fields), unless adopt-state's applied hash vouches
   that they are what was last written. `Ready` is `True` (reason
   `Observed`) only when both lists are empty. This is the zero-diff
   proof: until it holds, nothing has been written and the move can be
   undone by deleting the destination object and resuming the source.
   An adopt-id that names nothing fails the object (`NotFound`); nothing
   is ever created on adoption.
4. **Manage it.** Remove `reconcile-policy`. With no drift, the first
   reconcile and every one after it write nothing.
5. **Roll back** the same way in the other direction: fence and release
   the destination, adopt at the source.

Secrets an object writes from its resource's create-only answers
(`spec.writeSecretRef`, a kind's `secretOutputs`: an API key's secret, a
token) cannot be read again. Copy that Secret to the destination
namespace before step 3, without its `ownerReferences` (they name the
source object, and Kubernetes would delete the copy), or the destination
has no secret to give its consumers.

### Annotations

| Annotation | Values | Read |
| --- | --- | --- |
| `krm.hfl.dev/deletion-policy` | `abandon`, or `delete` (the default; a protected kind deletes only when it is set) | on deletion |
| `krm.hfl.dev/reconcile-policy` | `manage` (the default), `observe`, `pause` | every reconcile |
| `krm.hfl.dev/adopt-id` | the resource's ID, as `status.id` holds it | while `status.id` is empty |
| `krm.hfl.dev/adopt-state` | a JSON object of the previous object's status fields a read cannot show: `appliedHash` | while `status.appliedHash` is empty |

A value the controller does not know (`abandn`, `Pause`, adopt-state that
is not JSON) is never guessed at: the object sends nothing, its deletion
waits, and a `Paused` condition (reason `InvalidAnnotation`) names the
value. Fixing the annotation lets it carry on.

The upstream-based extensions use their upstream's own annotations (below).

## Matrix

What each extension supports, as of this repository's `main` and the
extensions' `main`. **present**: works for every kind; **partial**: works
with the exceptions noted; **missing**: no mechanism.

Capabilities:

1. **Release**: deleting the object leaves the resource untouched, by one
   annotation.
2. **Adopt**: a new object takes the resource over by its ID, never
   creates, writes nothing when the spec is the resource.
3. **Fence**: one annotation stops the source's controller writing.
4. **Observe**: spec-against-API drift reported without writing.
5. **Identity in status**: the ID adoption needs is in status.
6. **Tenant identity**: no default or global credential; each object's
   credential is read by name, uncached, through its own namespace's
   configuration; references never leave the namespace; on hosted shards,
   endpoints are limited. One trusted controller per provider serves every
   tenant on a shard (see [Trust](#trust)).
7. **Restart safety**: a reconcile after adoption, or after a restart, has
   no side effects.
8. **Rollback**: the steps work back the other way.

### Generated SaaS extensions (on this runtime)

Every kind of every `*-krm-extensions` repository runs on this
repository's one reconciler, so their behaviour is this runtime's, except
where a kind's shape or a vendor's hooks differ.

| Repository | Kinds | 1 Release | 2 Adopt | 3 Fence | 4 Observe | 5 Identity | 6 Tenant | 7 Restart | 8 Rollback |
| --- | ---: | --- | --- | --- | --- | --- | --- | --- | --- |
| krm-rest-runtime (all generated kinds) | | present | present | present | partial (a) | present | present (b) | present | present |
| anthropic-krm-extensions | 26 | present (f) | present (f) | present | present | present | present (b) | present | present |
| cloudflare-krm-extensions | 258 | present | present | present | present | present | present (b) | present | present |
| confluent-krm-extensions | 62 | present | present | present | partial: 1 kind (a) | present | present (b) | present | present |
| datadog-krm-extensions | 166 | present | present | present | partial: 1 kind (a) | present | present (b) | present | present |
| github-krm-extensions | 75 | present | present (c) | present | partial: 4 kinds (a) | present | present (b) | present | present |
| gitlab-krm-extensions | 141 | present | present | present | partial: 1 kind (a) | present | present (b) | present | present |
| grafana-krm-extensions | 111 | present | partial (d) | present | partial: 2 kinds (a) | present | present (b) | partial (d) | partial (d) |
| mongodbatlas-krm-extensions | 53 | present (e) | present | present | partial: 1 kind (a) | present | present (b) | present | present |
| okta-krm-extensions | 114 | present | present | present | partial: 3 kinds (a) | present | present (b) | present | present |
| pagerduty-krm-extensions | 46 | present | present | present | partial: 2 kinds (a) | present | present (b) | present | present |
| sentry-krm-extensions | 21 | present | present | present | partial: 1 kind (a) | present | present (b) | present | present |
| snowflake-krm-extensions | 112 | present | present | present | partial: 76 kinds (a) | present | present (b) | present | present |
| vault-krm-extensions | 117 | present | present | present | partial: 2 kinds (a) | present | present (b) | present | present |

(a) Element, association, set and SQL kinds have no single read to
compare, so `observe` answers `ObserveUnsupported`. They adopt straight
into `manage`, which the conformance test shows writes nothing for every
one of them; only the zero-diff report before cutover is missing.

(b) Secrets are never cached, never listed or watched, and are read by
name in the object's own namespace through its `Connection`
(`TestSecretsAreNotCached`, `TestSecretsReadByNameInOwnNamespace`);
`fieldRefs` resolve only in the object's namespace
(`TestFieldRefsStayInTheNamespace`); there is no
cluster-wide default `Connection`. A hosted shard runs each manager with
`--endpoints=public` (and `--allowed-hosts` where a vendor has fixed
hosts), so no tenant's `Connection` can reach the shard's own network;
the default, `any`, is for a customer's own cluster, where a Connection may
name a service inside it. `--namespaces` can still run a manager for some
namespaces only; hosted shards do not need it (see [Trust](#trust)).

(c) GitHub's secret kinds seal their value with a fresh nonce on every
write, so without adopt-state's applied hash the destination writes each once
(the same value). With it, nothing.

(d) The three rotating-token kinds (`CloudAccessPolicyRotatingToken`,
`CloudStackServiceAccountRotatingToken`, `ServiceAccountRotatingToken`)
keep their rotation schedule in status. A destination without it issues a
new token at once and retires the adopted one. Every other Grafana kind is
present.

(e) Deleting a `ProjectServiceAccount` without `abandon` also deletes the
organization's service account; with `abandon` nothing is sent.

(f) Eleven Anthropic kinds are protected from deletion (`protect`), as the
provider's `deletion_protection` is on by default: deleting the object
sends nothing until it is annotated `deletion-policy: delete`, so a source
object deleted by mistake loses nothing. Archived resources count as gone
(`read.goneIf`), so adopting an archived ID makes a new resource rather
than managing the archived one. Four write-only fields (a telemetry
destination's `headers`, a tunnel certificate's `ca_certificate_pem`, a
federation rule's `workspace_id`, a memory's `precondition`) are written
once on adoption without `adopt-state`, as (c).

### Cloud gap fillers (on their upstream's runtime)

These run on the upstream operator's own reconciler and annotations, so
their capabilities are mostly the upstream's. Their hand-written kinds
are listed where they differ.

| Repository | 1 Release | 2 Adopt | 3 Fence | 4 Observe | 5 Identity | 6 Tenant | 7 Restart | 8 Rollback |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| config-connector-extensions | present | partial | present | missing | partial | partial | partial | partial |
| ack-extensions | present | partial | partial | partial | partial | partial | partial | partial |
| aso-extensions | present | partial | present | partial | partial | partial | partial | partial |

**config-connector-extensions** (Config Connector's `directbase`
reconciler):

- Release: `cnrm.cloud.google.com/deletion-policy: abandon`; deleting
  makes no call and resolves no reference.
- Adopt: by `spec.resourceID` or name, then a diff-gated update. Kinds
  whose ID the server assigns (`ComputeOrganizationSecurityPolicy`,
  `SQLAdminBackup`, `SecretManagerSecretVersion`, `ChronicleRule`,
  `DataCatalogTag`, `AIPlatformReasoningEngine`,
  `FirestoreBackupSchedule`) adopt only with `spec.resourceID` copied from
  the source. `SQLUser` re-sends its password and roles, and
  `EndpointsService` rolls out a new config, on adoption.
  `ArtifactRegistryRepository` replaces the repository when a custom
  upstream URI differs.
- Fence: `cnrm.cloud.google.com/actuation-mode: Paused`. A paused object is
  never finalized, so set `abandon` in the same update that resumes it.
  The optional slot lease (`--slot`) covers only kinds that take labels.
- Observe: none. Paused skips reads too.
- Identity: `status.externalRef` on 80 of 86 hand-written kinds; not on
  `ComputeAutoscaler`, `ComputeRegionAutoscaler`, `ComputeRouter`,
  `ComputeRegionNetworkFirewallPolicy` (selfLink only),
  `ComputeOrganizationSecurityPolicy` (policyId only),
  `ComputeOrganizationSecurityPolicyAssociation` (none).
- Tenant: namespaced mode runs a manager per `ConfigConnectorContext`
  with a namespaced cache and its own service account; cluster mode (the
  default) is one identity for every tenant, so a hosted shard runs
  namespaced mode.
- Rollback: symmetric, but `ProjectDefaultServiceAccounts` keeps what to
  restore on delete in status, which does not move.

**ack-extensions** (ACK runtime v0.67.0, and the Cloud Control
controller, which is built on it):

- Release: `services.k8s.aws/deletion-policy: retain`. Set it on each
  object: a namespace or controller default is not on the object.
- Adopt: `services.k8s.aws/adoption-policy: adopt-or-create` with
  `adoption-fields` updates only on a difference; `adopt` copies the AWS
  state into the spec instead. Broken for `DefaultSecurityGroup`,
  `DefaultNetworkACL`, `DefaultRouteTable`, `DefaultVPC`, `AccountAlias`
  and `AccountPasswordPolicy`, whose reads need a status field a new
  object does not have. `SSHPublicKey` needs `adoption-fields`, or it
  uploads a second key.
- Fence: none that stops reads; `services.k8s.aws/read-only: "true"`
  stops writes and deletes.
- Observe: `read-only` logs drift but does not report it in status.
- Identity: `status.ackResourceMetadata.arn`, except
  `RolePolicyAttachment` and `TrafficSourceAttachment` (no ARN).
- Tenant: an `ACKContext` runs a manager per namespace as that
  environment's role, Secrets read uncached; beside ACK's controller it
  falls back to the controller's identity, which a hosted shard must not
  have.
- Restart: `s3` `Object` writes a new version on adoption (its etag is in
  status); Cloud Control types with write-only properties re-send them
  once; default tags that name a controller version differ between
  clusters.

**aso-extensions** (Azure Service Operator v2's generic reconciler):

- Release: `serviceoperator.azure.com/reconcile-policy: detach-on-delete`,
  enforced before any kind's delete runs, hand-written ones included.
- Fence: `reconcile-policy: skip`; the optional slot lease covers kinds
  that take tags.
- Adopt and restart: generated kinds PUT on every reconcile, so adoption
  writes even with no difference (the PUT does not create a second
  resource). The hand-written ARM and Key Vault kinds read and write only
  on a difference. The PostgreSQL and Azure SQL local users re-set their
  password on every reconcile.
- Observe: `skip` reads status for generated kinds but reports no drift.
- Identity: `status.id` (the ARM ID) for ARM kinds; a data-plane URL or
  Graph ID for Key Vault and Entra kinds; none for database users.
- Tenant: per-resource credential, then the namespace's `aso-credential`,
  then the global credential; a hosted shard sets no global credential
  and turns strict workload identity on.
- Rollback: the steps in reverse; nothing specific.

### Counts

Over the 17 rows above (the runtime, 13 SaaS extensions, 3 cloud gap
fillers):

| Capability | present | partial | missing |
| --- | ---: | ---: | ---: |
| 1 Release | 17 | 0 | 0 |
| 2 Adopt | 13 | 4 | 0 |
| 3 Fence | 16 | 1 | 0 |
| 4 Observe | 2 | 14 | 1 |
| 5 Identity in status | 14 | 3 | 0 |
| 6 Tenant identity | 14 | 3 | 0 |
| 7 Restart safety | 13 | 4 | 0 |
| 8 Rollback | 13 | 4 | 0 |

## Trust

A hosted shard runs only the curated set of controllers: this runtime's
extensions, and the upstream operators (Config Connector, ACK, ASO) run on
the vendors' behalf. Each provider has one controller on a shard, serving
every tenant whose Component uses that provider version set. It is
trusted to keep tenants apart in its own code, by the rules in (b) above,
each held by a test; there is no controller, or manager, per tenant.

A controller a customer uploads to the registry is listed in that
customer's catalog, but runs only on the customer's own infrastructure,
never on a hosted shard.

What a hosted shard's install sets:

- the runtime's managers: `--endpoints=public`, and `--allowed-hosts`
  where the vendor's hosts are fixed;
- Config Connector: namespaced mode;
- ACK: an `ACKContext` per tenant namespace, and no controller identity;
- ASO: no global credential, strict workload identity.

## How it is tested

`kindtest.Relocation` runs the steps for every kind of a vendor's
`types.yaml` on the fake API, with two clusters (two Kubernetes clients)
and one vendor account:

1. create on A; Ready;
2. fence A: no call of any kind;
3. release A and delete it: no call, the object goes;
4. adopt on B, observed: Ready with no drift (kinds that cannot be
   observed go straight to manage);
5. manage B, reconciled twice as after a restart: Ready, the same
   `status.id`;
6. roll back: fence and release B, adopt on a fresh A;
7. delete A: the resource goes, as for any object.

Steps 3 to 6 check that nothing was written twice over: no call that can
change the API (a method other than the kind's reads, a GraphQL mutation,
a SQL statement other than its reads) and every object the fake holds as
it was. A vendor repository calls it from a test, naming any kind it
cannot move yet:

```go
func TestRelocation(t *testing.T) {
	kindtest.Relocation(t, Types, Vendor, Hooks, nil)
}
```

Rotating tokens are skipped with their reason (note (d) above). The fake
is built from the descriptors, so this shows the controller writes
nothing when the API answers as the descriptor says; that a vendor's
real API answers that way is for the live run.
