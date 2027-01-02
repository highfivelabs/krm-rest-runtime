# Changelog

Every change to krm-rest-runtime is listed here, in the
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) layout, and the
versions follow [Semantic Versioning](https://semver.org/). Before 1.0.0 a
minor version may change what a vendor repository has to do; such a change
is listed under **Changed**, with what to do.

A pull request adds its change under `## [Unreleased]`. To release, a pull
request turns that section into `## [X.Y.Z] - YYYY-MM-DD` and opens a new,
empty `## [Unreleased]` above it. A vendor repository then requires that
version in its `go.mod`, in place of a pseudo-version of a commit.

Versions v0.1.0 to v0.19.1 were tagged before the repository's history was
rewritten for its public release. Their tags are gone from the repository,
but the Go module proxy still serves them, from commits that are not in
this history, so no version at or below v0.19.1 is used again: the first
release from this file is v0.20.0. What changed before this file began is
in the pull requests (#1 to #34).

## [Unreleased]

### Changed

- The spec fields that say which vendor resource an object is (those filling
  a path parameter, or a query parameter or header of its read) no
  longer change once it exists. A parameter sent in the request body is one
  only where the read, the find, or an update or delete path or query names
  it (or the delete of a kind with no update), and in an association. `status.address` records them and every
  later call uses it; while the spec says something else the object is
  `Ready=False, AddressChanged`, saying how to go back. An object made before
  this takes the present values at its next successful read. Generated CRDs
  refuse the edit at the API server too.
  **What to do:** take this version and regenerate, so that the CRDs carry
  the rules. Install the new CRDs before or with the new manager: an older
  CRD lacks the rules, and the reconciler alone holds.
  `overrides.movable: {<Kind>: [<field>]}` names a path parameter the vendor
  changes with the kind's update.
- `kindtest.Promises` also holds the engine to the address not changing
  after creation.
- A kind whose create replaces what is at its ID (a `PUT`, or the same
  request as its update) and whose ID the spec gives is read before it is
  created. One that is there is left as it is, and the object says to take it
  over with `krm.hfl.dev/adopt-id`; before this the create overwrote it. A
  recording made before this lacks that read, so a replay of such a kind
  needs re-recording.
- `kindtest.Promises` plays more: a resource not the object's at the
  object's own identity, a vendor whose create replaces
  (`PROMISE_UPSERT=1` for every kind), and edits of the fields that name a
  resource or end `_id`.

### Fixed

- The ID looked for before a create that replaces, and the one recorded for
  a create that answers none, are read from the request as it is sent: after
  the create's own body or request template and what it writes beside the
  body, not from the spec.
- A delete built from the spec is rendered and its ID read the same way
  before it is sent. Where it differs from the recorded one, it is rendered
  again from the resource or the recorded ID; where that does not settle it,
  no delete is sent and the object says so. A request that carries no ID is
  sent only where the identifiers in it are the ones the resource has.
- A delete with a `{current.*}` header or query reads the resource first
  where its status lacks that field, not only where the status is empty.
- A delete that names what it removes by a field of the spec sends the
  recorded ID, not what the field says by then.
- A delete whose header or query is of the current resource (`{current.*}`)
  reads it first where nothing of it is recorded yet.
- A member of a list of IDs taken over with `adopt-id` becomes Ready.

## [0.34.0] - 2027-01-01

### Removed

- The `live-rerecord.yml` reusable workflow. No GitHub workflow holds a cloud,
  vendor or model credential; a person starts a live run (docs/live.md,
  HFL-1961). A vendor repository deletes its `live.yml`, which called it.

### Fixed

- A kind with `id.find` no longer takes over a resource that only matches the
  spec: it reported it `Ready` and deleted it with the object (HFL-1962). That
  holds after a create of unknown outcome too: the object names the match and
  waits for `krm.hfl.dev/adopt-id`, and deleting it sends no delete for it.
- A create whose answer or ID was lost is no longer sent again, which made
  the resource twice (HFL-1962). The object says `CreateOutcomeUnknown`
  until someone sets `krm.hfl.dev/adopt-id`, or removes
  `krm.hfl.dev/creating` once the vendor shows nothing and the request can no
  longer finish; deleting it waits too. `adopt-id` also answers this for an
  object that has a `status.id`, as a rotating token does.
- At the change of version, stop the old controller first and let requests in
  flight end. Then, before starting the new one, look at the vendor for the
  resource of each object with no `status.id`, of each unfinished rotation,
  and of each object that carries `krm.hfl.dev/creating`; where there is one,
  set `krm.hfl.dev/adopt-id` on its object. An older version writes no note
  of a create, and does not read one, so resolve objects that say
  `CreateOutcomeUnknown` before downgrading.
- More ways a second resource was made, or another's deleted (HFL-1962): a
  503 with `Retry-After`, a POST answered with a redirect, a dial that fails
  after a request was written and any GraphQL error of a mutation that ran
  are no longer taken to mean the create did nothing; a mistyped `adopt-id`
  is not kept and made new at the next sync; a rotating token that cannot be
  written to its Secret is revoked, or recorded to be deleted first; a list
  with more pages than are followed is an error, not "gone"; and a deletion
  looks for what the spec sets.
- A create is no longer sent again through a 307 or 308 redirect, and one the
  API accepted without an ID no longer takes a match that may be another's.
- A `krm.hfl.dev/adopt-id` that no read has confirmed is never recorded in
  `status.id`, whatever the read's error, in observe mode too; observing a
  kind with `id.find` records no match; deleting an object with an unresolved
  create reads what `adopt-id` names before deleting it.
- A unique `id.find` match is taken after an accepted create only while the
  object still looks up what it did then, and a failed read of a match in
  observe mode records nothing.
- A sync that changes nothing writes no status, and a condition's
  `lastTransitionTime` moves only when its status does.

- An example writes `<private-key-pem>` where a spec's sample holds a PEM
  private key, so secret scanners pass on a vendor's generated examples.

### Changed

- An object is no longer queued by an update that changes only its status or
  what the controller itself writes on it. What is waited for is asked for
  again by the reconcile, and a resource just created is looked at again
  within seconds.
- `rest.GraphQLError.NotRun` is new: the answer carried no data at all, so
  nothing ran. No release had the `Partial` field of earlier commits, and
  `NotRun` is not that field renamed or inverted: code built on such a commit
  has to be rethought.
- A kind with `id.find` whose create answers no ID now waits for
  `krm.hfl.dev/adopt-id` unless `id.find.unique` names where the vendor says
  it holds no two alike. Add it where the vendor does.
  Where it does not, rehearsal cassettes recorded before have to be recorded
  again.
- A GraphQL create whose mutation ran and answered an error is sent again only
  where the operation declares `refusals`.

## [0.33.0] - 2026-12-23

### Security

- `spec.fieldRefs` refuses an `apiVersion` outside the vendor's own API
  groups. The reference was read with the manager's rights, so it could take
  a field of a Secret in the object's namespace, which was then sent to the
  vendor and shown in `status.resolvedRefs`. An object with such a reference
  reports `InvalidSpec` and sends nothing; what its status kept of the value
  is taken out, and it can be deleted (where the reference filled part of
  the resource's path, set that field first).
- A value `spec.secretRefs` takes from a Secret no longer shows in
  `status.atProvider`, in conditions, in the error a reconcile returns or in
  the log, also where the API repeats it. `status.hiddenFields` names the
  fields left out. A status written before is cleaned at the object's next
  reconcile. A copy that `spec.fieldRefs` took from another object's status
  goes once that object's own is clean, and not while the copy's object is
  paused. A link, element or grant already made with a field from a
  Secret goes on naming it, as its undo needs it, until the spec sets the
  field or the object is deleted.
- README: being allowed to create a vendor's objects amounts to being
  allowed to use the namespace's Secrets, and a Connection's `baseURL`
  decides where its credentials are sent.

### Changed

- `spec.secretRefs` is refused (`InvalidSpec`) for a field the status has to
  show: the one a kind's ID comes from (`name`, on a kind named by it), and
  the fields of a link, an element or a grant that its undo is made from.
  Set these in the spec.
- `spec.fieldRefs` no longer takes `status.atProvider.<field>` of an object
  that fills that field from a Secret (`InvalidSpec`): name the Secret in
  `spec.secretRefs` of both. A field of its status left out because it holds
  the value (a host name made from it) is not there to take either.
- `status.resolvedRefs` keeps only the references the spec still has.

## [0.32.0] - 2026-12-13

### Added

- Multipart directory uploads (BND-177). A descriptor maps a list of files
  to a repeated form part name and sends each file with its relative path.
  The fake decodes the same names and paths.
- `update.readAfter` refreshes the resource after a write that answers
  with a different object, such as a new version (BND-177).

## [0.31.0] - 2026-12-10

### Added

- `describe:` in `vendor.yaml` (HFL-1167): `{<Kind>: {<spec path>: <text>}}`
  sets a field's CRD description, in our own words, for behaviour a user needs
  and a schema can't say. A kind or path that doesn't exist fails the
  generator.

### Changed

- Generated files carry no description or summary text from a vendor's
  specification, whatever its license. `gen/krmgen.py` drops it when it
  loads a spec or a hand-written source, and the report no longer counts
  described fields. `gen/factsonly.py` now removes, and with `--check`
  refuses, every such string in a vendor repository's generator inputs; it
  no longer takes `--spec`. In a vendor repository: run
  `factsonly.py <checkout>`, then regenerate, and drop `descriptionSource`
  from `vendor.yaml`.

## [0.30.0] - 2026-12-09

### Added

- `live.yaml`, per kind (HFL-1162): `lag`, the wait after each write for an
  API that answers it late; `driftOmit`, fields a read answers and a
  `driftFull` write must leave out.
- Live runs redact what names the account without being told (HFL-1162): the
  host under `pagerduty.com` and `snowflakecomputing.com`, account and
  organization names, organization IDs, Snowflake's external IDs and AWS IAM user ARNs.

- `immutable: true` on a SQL field (krmgen): the CRD refuses a change, for a
  write-only field with no `alter`.

### Fixed

- A SQL read that holds a name only in full now says the spec's unqualified
  name must be qualified, rather than never finding it and creating again.
- The live harness reads a resource as the controller does where the read has
  its own `envelope` (HFL-1162): an empty list is "gone".

## [0.29.0] - 2026-12-09

### Added

- `gen/specpin.py <vendor.yaml>` (HFL-860): downloads each spec that
  `vendor.yaml` pins by `sha256`, for one served from a vendor's own host,
  and refuses it when its checksum differs. A vendor repository's
  `fetch-specs.sh` can call it in place of its own `curl` and `sha256sum`.
- `compare: nameObject` (HFL-860): a name or ID, text or a number, read back
  as the object it names (`{"id": 104, "name": "cx22"}`).

### Fixed

- The fake, for APIs that make links by actions (HFL-860): several link
  kinds read on one parent answer together; a call is told apart by the
  literals inside its lists and by a literal `null`; and a create that
  awaits an operation answers the object beside it where the kind takes its
  ID from the create (`{"image": ..., "action": ...}`).

### Changed

- krmgen refuses a spec that is not the pinned one: a `sha256` spec whose
  file has another checksum, or a `url` with neither a 40-character commit
  nor a `sha256`. Nothing to do unless a repository has such a url: set
  `sha256` to the file's checksum.

## [0.28.0] - 2026-12-09

### Added

- Calls a single write cannot make (HFL-1140): `await` on a CRUD kind's
  create; `merge` and `then` on a REST update (krmgen: `overrides.then`);
  `adopt.id`, for a resource another's read names; `{current.*}` on a link
  kind's create; paths starting `/../`, which replace the base URL's version.
- krmgen: `overrides.paramFields` names an element kind's params too.

### Fixed

- A `compare` path may end in `[]`: each element of a list of values.

## [0.27.0] - 2026-12-08

### Added

- `settle` on a REST kind (BND-236): a resource made or changed after the
  call answers (DigitalOcean's droplet: `status: new`, then `active`) is
  Ready only once a read's status is one of `ready`. Until then it is
  `Settling`, read again every 15s; one of `failed` fails the sync. krmgen
  `overrides.settle`; the fake answers the first ready status; the live
  harness waits up to `timeout`.
- krmgen `overrides.variants: {<item path>: <field>}`: of a `oneOf`/`anyOf`
  create body, only the variant with the field (DigitalOcean's one droplet,
  `name`, not several, `names`).

## [0.26.0] - 2026-12-08

### Added

- `spec.fieldRefs` fills a field inside an object with a dotted key:
  `scope.workspace_id: {kind: Workspace, name: ws}` sets
  `spec.scope.workspace_id`, making `spec.scope` where it is not set. A
  value set there as well is refused, as for a top-level field, and
  `status.resolvedRefs` keeps the dotted key. The generator turns an ID
  that a spec object requires (`id`, or a name ending in `_id`, `Id` or
  `ID`) into a CEL rule that a dotted fieldRefs key also meets (BND-220).
  A vendor repository picks it up on its next `generate`; nothing else to
  do.
- `link` on an assoc kind (BND-233): a link made and undone by calls and
  read back as an ID on its parent (DigitalOcean's volume attachment, read
  as the volume's `droplet_ids`; a reserved IP assignment, read as the IP's
  `droplet`). A spec changed since it was last applied undoes the old link
  and makes the new one, and an undo is sent only while the link is there.
- An assoc's `create` and `delete` take `request` (the whole body, built
  from the spec) and `await` (the operation the call answers, read until
  done), as an action's calls do. Hand-written kinds (`hack/gen/kinds/`)
  take `shape: assoc`, `link` and `await`.
- The fake answers a link kind's parent read from its links, tells a
  link's calls from other kinds' actions on the same path by their literal
  values, and answers an assoc's undo on a literal path the create's
  template matches too (`/v2/projects/default/resources`).
- `Reconciler.Undo`: a live test's cleanup undoes an assoc's link as
  deleting its object does, building and awaiting the call.

## [0.25.0] - 2026-12-07

### Added

- `krm.hfl.dev/reconcile-policy: observe` works for element, association,
  set and SQL kinds: their own sync runs with an API client that sends
  only the kind's reads and refuses every other call before it leaves.
  Ready (`Observed`) means managing would write nothing; otherwise
  `Drifted`, with `status.drift` naming the call it would make. They no
  longer answer `ObserveUnsupported`.
- `krm.hfl.dev/adopt-state` carries a rotating token's expiry
  (`{"rotation": {"expiresAt": ...}}`), and `reconciler.AdoptAnnotations`
  writes it: an adopted token is replaced on the source's schedule, not on
  the destination's first reconcile.
- `kindtest.Relocation` observes every shape and moves rotating tokens;
  it skips only drafts.

### Removed

- `kindtest.NotObservable` and `kindtest.RelocationSkip`: no shape is left
  out of the relocation test any more.

## [0.24.0] - 2026-12-06

### Added

- `actions` on a kind: fields the API changes by calls of their own rather
  than by the update, as DigitalOcean resizes or renames a droplet with
  `POST /v2/droplets/{droplet_id}/actions`. A drifted field's calls are
  made in order and the update leaves it out; a kind with actions and no
  update can be changed through them. A call may carry `when` (made only
  where the resource has those values: power off only an active droplet)
  and `await` (wait for the asynchronous operation it answers until it is
  done, failing on a failed status). krmgen adds them with
  `overrides.actions`; the fake and the rehearsal run them. A live run's
  drift step changes an action field through its action (it had no update
  to send it by, and failed). The fake numbers the operations it answers
  apart from resource IDs, so adding actions moves no other kind's
  recording.

## [0.23.0] - 2026-12-04

### Added

- `protect` on a kind: deletion protection, for a Terraform provider's
  `deletion_protection` that is on by default. Deleting the object sends
  nothing until it is annotated `krm.hfl.dev/deletion-policy: delete`;
  until then it stays, Ready False with reason `DeletionProtected` and the
  message saying what deleting loses. `abandon` still releases it. The
  kind tests check both steps.
- `read.goneIf`: fields whose being set means the resource is gone though
  the API still answers it (an archived resource's `archived_at`). Such a
  read counts as not found, so the resource is made again, as after a
  delete outside Kubernetes. The kind tests check it.

## [0.22.0] - 2026-12-04

### Added

- `reconciler.AdoptAnnotations(source)`: the annotations an object on
  another cluster needs to take over the source's resource.
- A hand-written kind's file may name its API group (`group: agents`), as
  a SQL kind's may; else the group is still the longest Terraform type's
  first word. For vendors whose type names start with a release stage
  rather than an area (Anthropic's `anthropic_beta_agent`).
- `descriptionSource` in vendor.yaml: what the report says field
  descriptions come from, for a vendor with no OpenAPI spec. Unset, the
  report reads as before.

### Changed

- An unknown value of `krm.hfl.dev/deletion-policy` or
  `krm.hfl.dev/reconcile-policy` (`abandn`, `Pause`) is no longer guessed
  at. Before, an unknown deletion policy deleted the resource and an
  unknown reconcile policy managed it. Now the object sends nothing, its
  deletion waits (the finalizer stays), and a `Paused` condition with
  reason `InvalidAnnotation` names the value until it is fixed.
  `deletion-policy` takes `abandon` or `delete`; none still deletes.
- `krm.hfl.dev/adopt-applied-hash` is replaced by `krm.hfl.dev/adopt-state`,
  a JSON object of the previous object's status fields a read cannot show
  (`{"appliedHash": "..."}`), so a move can carry more of them later
  (rotation schedules) under one name. A mover that wrote
  adopt-applied-hash writes adopt-state instead, or uses
  `AdoptAnnotations`.

## [0.21.0] - 2026-12-04

### Added

- Moving a resource between clusters without writing it
  (`docs/relocation.md`): `krm.hfl.dev/reconcile-policy` is `manage` (the
  default), `observe` (read only; `status.drift` and `status.unverifiable`
  list what differs or cannot be read, and Ready says whether the spec is
  the resource) or `pause` (nothing sent at all). An observed or paused
  object's deletion releases the resource, as `deletion-policy: abandon`
  does.
- `krm.hfl.dev/adopt-applied-hash`: the applied hash of the object that
  managed the resource before. Where it matches, adopting a kind with
  write-only fields writes nothing.
- `kindtest.Relocation`: the relocation conformance steps for every kind
  of a vendor (create, fence, release, adopt observed, manage, restart,
  roll back, delete) on the fake API, checking that nothing is written.
  A vendor repository calls it from a test, with its known gaps.
- `--namespaces`: a manager that watches and reconciles only the
  namespaces named, with a leader election of its own, so it can run per
  tenant namespace with a namespaced Role.
- `fake.Server.Snapshot`: a deep copy of what the fake API holds.

### Changed

- `krm.hfl.dev/adopt-id` naming a resource that is not there fails the
  object (`NotFound`) instead of creating a new resource.
- SQL object kinds (Snowflake) take `krm.hfl.dev/adopt-id`: an object
  that names the existing object's ID reads it and alters only what
  differs, where before it always ran CREATE, which refused the taken name.
  The ID must still be the one the spec names.
- `fake.Server.Calls` also counts each SQL statement by what it does
  (`SQL CREATE`, `SQL CALL <procedure>`).
- Deleting an object with `deletion-policy: abandon` no longer reads its
  Connection, its Secret or the objects it refers to: none of them need
  exist any more.
- `hack/fuzz.sh` ends by naming the targets that failed, so a failed
  fuzz step in `hack/ci.sh` (which shows its last lines) says which.

### Fixed

- Redaction left a credential of a known shape after a `%` in text that
  reads as a form (`%<token>=`, or a value `k=%<token>`): the `%` either
  unescaped into the credential (`%dd` of `ddapp_`) or was not valid
  escaping. Names and values are now read both as written and unescaped.
  Found by `FuzzRedactToken` (HFL-1033).
- Redaction of text that starts with a JSON value and goes on
  (`{}<token>`, two JSON values) left what followed the value as it was,
  or dropped it. Such text is redacted as prose (HFL-1033).
- Redacting a cassette's text twice now gives what redacting it once did.
  One pass could leave text that a second pass read differently, so the
  second redacted more: a form value whose unescaped reading (`+` is a
  space) holds another URL, or a secret cut short at a mark in text that
  was not JSON until redacted. Redaction now repeats until nothing changes,
  and a form value redacted in its unescaped reading is escaped again.
  Found by `FuzzRedact` (HFL-1033).

## [0.20.0] - 2026-12-03

### Added

- Rate limits, kept per vendor account (a base URL and its credentials)
  across every controller. A 429, a 503 or 403 with `Retry-After`, or a
  rate-limit header that says none are left, pauses the account for as long
  as the vendor says: no request is sent to it until then. The request
  fails with a `*rest.RateLimitedError`, and the reconciler requeues the
  object for when the pause ends, in place of retrying with backoff
  (HFL-994).
- `--api-qps` and `--api-burst`: a token bucket for each account's
  requests, 10 a second and 20 at once unless the vendor names its own rate
  in the new `rest.Vendor.RateLimit` (HFL-994).
- `--allowed-hosts`: the only hosts a Connection may reach, under either
  endpoint policy (`rest.Policy.AllowedHosts`) (HFL-994).
- Fuzz targets for path expansion, pagination links, rate-limit headers,
  SQL values and names, and redaction, with `hack/fuzz.sh` to run them.
  `hack/ci.sh` runs each for 10 seconds, and the tests under the race
  detector (HFL-994).
- This changelog (HFL-994).

### Changed

- `--endpoints=any` no longer reaches anything at all. Under either policy
  the client now refuses a link-local or cloud metadata address
  (`169.254.0.0/16`, `fe80::/10`, `fd00:ec2::/32`, `168.63.129.16`,
  `100.100.100.200`), an unspecified, multicast or broadcast address, a URL
  that is not http or https or that carries a user or password, http to a
  public address, a redirect to another host or port, and a redirect from
  https to http. A vendor's own client (`rest.HTTPClient`) is bound the
  same way. Nothing to do, unless a Connection relied on one of these: an
  API that answers with a redirect to another host now fails with
  `endpoint policy: a redirect from ... to another host` (HFL-994).
- A Ready object is read again every 10 minutes and up to a minute more
  (`reconciler.ResyncJitter`), not every 10 minutes exactly (HFL-994).
- The manager limits each account to 10 requests a second by default.
  `--api-qps=-1` is the behavior of before (HFL-994).

### Fixed

- `sqlapi.Expression` refused a NUL only outside a string constant, a
  quoted identifier or a `$$` string; it now refuses one anywhere, as every
  other SQL type does. Found by `FuzzValue` (HFL-994).
- Redaction left a credential of a known shape in text that reads as a
  form with the credential where a name would be (`<token>=`: a token that
  ends in base64's padding). Found by `FuzzRedactToken` (HFL-994).
- An endpoint-policy error no longer shows a token written as the user of
  a base URL (`https://token@host`) (HFL-994).
