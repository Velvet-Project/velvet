# Velvet extension contract

Velvet starts with no plugins installed or enabled. Administrators choose a source and exact
version, then review the declared permissions before allowing the package to execute in WASI.
Adding or enabling a source never installs or activates a plugin.

## Plugin sources

The administrator-managed source list is persisted in the Core database. The official source is
always present and may be disabled, but cannot be deleted. Its default index URL is
`https://github.com/Velvet-Project/velvet-plugin-releases/releases/latest/download/index.json`.
Override it with `VELVET_PLUGIN_OFFICIAL_SOURCE_URL`.

Sources and package URLs require HTTPS and public IP addresses. DNS answers are checked before a
source is saved and again for every connection; Velvet dials the checked numeric address, uses no
proxy, and checks redirects. Private, link-local, multicast, unspecified and reserved addresses
are refused. For local development only, `VELVET_PLUGIN_ALLOW_LOOPBACK_HTTP=true` permits HTTP
and HTTPS on literal loopback addresses or `localhost`. It never permits other private addresses.
`VELVET_PLUGIN_MAX_WORKERS` bounds how many plugin worker processes run at once across every
plugin (see Permission and process boundary).

The index has `schemaVersion: "1"`, a source `name`, and `plugins`. Each plugin has `id`, `name`,
`description`, and `versions`; each version has `version`, `minServerVersion`, `url`, lowercase
64-character `sha256`, RFC3339 `releasedAt`, and `changelog`, plus an optional `sigstoreBundle`
(below). Package and bundle URLs may be absolute or relative to the index URL. Unknown schemas, invalid versions, duplicate plugin IDs or versions,
and unsafe package URLs are rejected. Versions use SemVer precedence. Development builds identified
as `dev` or an empty version skip the minimum server version check; versioned builds enforce it.

### Private GitHub feed

An administrator can opt a server into the private `Velvet-Project/velvet-plugins` feed.
Create a GitHub fine-grained token limited to that repository and **Contents (read-only)**.
Mount a file containing only the token, readable by the server user. Set
`VELVET_PLUGIN_PRIVATE_GITHUB_TOKEN_FILE` to its absolute path and restart the server.
For Docker Compose, merge this into a local override, keeping the token outside the checkout.

```yaml
services:
  velvet-server:
    environment:
      VELVET_PLUGIN_PRIVATE_GITHUB_TOKEN_FILE: /run/secrets/plugin-feed
    secrets:
      - plugin-feed
secrets:
  plugin-feed:
    file: /absolute/path/to/private-feed-token
```

Under **Administration → Plugins**, the server-managed **Velvet Private** source should appear.
Choose a **Private** plugin, install it, and review the requested permissions before enabling it.
Private packages are unselected by default at first run. **In review** is a separate label.
For the private AFDB build, use `private.velvetproject.metadata.afdb` when connecting the
installed metadata provider. The private installation has a distinct ID from any future
public release. Private updates are selected manually.

The server reads the latest GitHub release from this repository using the
release API. The latest release must be a private feed snapshot with an `index.json` asset and
the named packages. GitHub API and release asset hosts must be reachable. The token is reread
for each API request and never forwarded to storage redirects, UIs or plugins. Rotate by replacing
the file. Remove the setting and restart to hide the feed. Existing installations remain.
An unreadable token or unavailable feed leaves other working sources accessible.

Private packages use GitHub repository access, SHA-256 validation and package digest checks.
They are not official signed packages. Only this source can supply `private.velvetproject.*`.
The feed does not change official verification or allow generic sources to attach credentials.

### Signed official releases

Packages and the index from the official source must carry a Sigstore signature. Velvet reads the
index bundle at `<index URL>.sigstore.json` and each version's `sigstoreBundle`, and verifies both
before staging, along with the SHA-256. A signature needs a Fulcio certificate chain and a Rekor
inclusion proof, both checked offline against the Sigstore public-good trusted root embedded in the
server; installs make no calls to Sigstore. The certificate must name an allowed identity
(`pluginsign.OfficialIdentities`): issuer `https://token.actions.githubusercontent.com`, subject
`https://github.com/Velvet-Project/velvet-plugins/.github/workflows/release.yml@refs/tags/v*`, build
trigger `push` and source repository `https://github.com/Velvet-Project/velvet-plugins`. The runner
environment is not checked yet, because releases still sign on self-hosted runners.
The list can hold more than one identity, so the release can move without breaking installs. A
mirror set with `VELVET_PLUGIN_OFFICIAL_SOURCE_URL` must serve the same signed files.

The catalog lists each official version's `signature` (`verified` with the signer, `unsigned`,
`invalid` or `untrusted_signer`). Only `verified` versions install or upgrade; others fail with
`plugin_signature_missing`, `plugin_signature_invalid` or `plugin_signature_untrusted`, with no
fallback. An unsigned official index (releases before signing) stays listed but installs nothing
from the official source. Installed plugins keep running; the rule covers new installs and
upgrades. Third-party sources keep the SHA-256 check only, and bundled plugins are covered by the
image's own attestations.

The signed official index may also carry `serial` (a monotonic integer), `expires` (RFC 3339) and
`revoked` (a list of `{id, version}`). Velvet keeps the highest serial it accepted per official URL,
with the newest revocation list, in `<VELVET_EXTENSION_DIR>/plugin-sources/`. Once a serial has been
seen, an index with a lower serial or none is refused, and so is an expired one: the official
source then reports as failed and installs from it answer 503 `plugin_index_stale`. An index without
a serial is accepted, with an info log, until the first one with a serial. Revoked versions are
never offered as updates, are not applied by bundled or official updates, and answer 409
`plugin_version_revoked`. Only a verified index changes the stored serial or revocations. The Web
admin hides revoked versions, says when the installed one is revoked, and asks for confirmation
before any downgrade.

Refresh the trusted root during release prep with `scripts/refresh-sigstore-root.sh`, which
fetches it through Sigstore's TUF repository, and commit the result.

### Official namespace and install origin

IDs starting with `app.velvet.` or `app.velvetproject.` (`extensions.ReservedIDPrefixes`), and every
ID a verified official index has listed, are first-party. Velvet installs or upgrades them only from
the official source with a verified package bundle, or from the bundled directory. A third-party
source or an upload answers 403 `extension_reserved_id`.

Each installation records its `origin`: source ID, `official`, `bundled` or `third-party`, and the
signer of an official package. Official and bundled form one class, third-party the other. Updates,
staged updates and bundled upgrades must keep the class (409 `extension_origin_mismatch`), and the
catalog offers updates only from sources of the installation's class. When an ID is installed again
after an uninstall that kept its data, the kept data, broker-owned data, invocation evidence and the
metadata provider credentials stored for that plugin ID are erased first if the new package comes
from the other class.

Installations from before origins were recorded are inferred: reserved IDs as official, so they keep
receiving official and bundled updates, and every other ID as third-party. Data kept by an earlier
uninstall is classified the same way.

### Official plugin ID move

Official plugins moved from `app.velvet.X` to `app.velvetproject.X` (the project's domain,
`velvetproject.app`, reversed). The legacy namespace stays reserved, so nobody can take a legacy ID.

On start, before storage opens, Velvet moves every official or bundled installation under a legacy
ID, and data an uninstall kept under one, to the current ID (`Registry.MigrateLegacyIDs`): its
files, package, data, grants, staged update and recovery evidence. Rows keyed by the plugin ID move
after storage migrations, for every legacy ID whether installed or not: metadata providers (their
stored API keys follow the provider), extension jobs, relationship proposals and manual rejections.
Broker-owned data, such as face vectors, moves once the brokers start. Each move is journaled in
`id-renames.json` beside the registry, and a server stopped in the middle finishes it on the next
start. The log names every plugin and row count moved. Audit records keep the ID they were written
under.

Actor pseudonyms are an HMAC of the plugin ID and the person's subject, so a moved plugin keeps
deriving them from its legacy ID (`identity-ids.json`, the identity ledger). Favorites, history,
resume points, ratings and saved searches stay with the same people. Backups carry that identity
(`identityId` in the package), and a backup made before the move restores under the current IDs
with the legacy pseudonyms; its database rows move once the restore completes.

A plugin keeps its legacy ID, and the log says why, when the current ID is already installed beside
it (uninstall one of the two, then restart), or while an update or an interrupted invocation awaits
recovery (resolve it, then restart). Requests, job records and credential bindings that still name
a legacy ID reach the moved plugin: `/api/v1/extensions/app.velvet.X/...` answers for
`app.velvetproject.X` unless an installation still has the legacy ID, and an entry of
`VELVET_EXTENSION_CREDENTIAL_BINDINGS_JSON` for a legacy ID serves the current one unless it has its own.

The official index lists each moved plugin under its current ID with `formerIds`. Velvet reads
`formerIds` only from the verified official index and the bundled one: an installation under a
former ID shows as that plugin, installing the current ID beside it is refused, and a package built
under a former ID installs under the entry's ID. An official index from before the move is read the
same way, each legacy entry as its current ID. Older servers ignore `formerIds`: they list the moved
plugins as new ones they cannot install (each new version requires this server version or later),
and their installations under legacy IDs receive no further updates until the server is upgraded.

### Bundled plugins

The production image ships first-party plugins in `/usr/share/velvet/plugins`, read through
`VELVET_BUNDLED_PLUGINS_DIR` (an absolute path; unset in development). When that directory holds
an `index.json` in the schema above, Velvet lists a read-only source with ID `bundled`, named
"Bundled with Velvet", before the persisted sources. It is never stored, always enabled, and
refuses disable and delete with `plugin_bundled_source_read_only`. Its package URLs must be plain
file names beside the index; absolute paths, `..`, subdirectories and symlinks leaving the
directory are refused. Installing from it reads local files only, then verifies the SHA-256 and
envelope and stages for review exactly like a remote source. Bundled plugins are classified
`recommended`, so first-run setup pre-selects them; nothing installs until the administrator
confirms, and installed plugins can be disabled or removed like any other. Once installed, a
bundled plugin follows the newer versions later images ship (below).

### Automatic upgrades of bundled plugins

On start, before any plugin runs, Velvet compares each **installed** plugin with the bundle. When
the bundle holds a newer version that this server satisfies (its `minServerVersion`), Velvet reads
the package from the bundle and verifies its SHA-256 against the bundle index, its envelope
digest, and its manifest ID and version, exactly as an install does. Then:

- If the new version asks for nothing beyond what the installed version was granted, it replaces
  the installed version and runs with the same grants and state (an enabled plugin is enabled
  again; a disabled one stays disabled), running its pending migrations the normal way. "Nothing
  beyond" means its permissions are within the current grants (a permission the administrator
  withheld counts as not granted) and it widens none of the other authority-bearing declarations:
  event subscriptions, tasks, routes, resources and resource contracts, identity URLs, outbound
  HTTP hosts, methods and credential handles, provider endpoint hosts, host brokers, database
  requirements, and sensitive data. Every enforced limit and budget is a ceiling, so raising one
  is wider too: the resource limits (timeout, concurrent tasks, event retries, storage and response
  bytes) and the outbound HTTP budgets (request count, request and response bytes, timeout and
  redirects). A plugin holding `events:read` that adds a subscription, or one raising its storage
  limit, for example, waits for review. One exception: a newer generation of a resource
  contract the installed version already declares is not asking for more. A contract is named
  `<resource>.v<N>`; when the resource is already declared, the installed version declares earlier
  generations of the same family, and the new generation is higher than all of them (user-data
  adding `home-rails.v8` beside `home-rails.v1` to `v7`), it is within the grant. This applies only
  to the bundle's own packages and signed official packages; an update from any other source compares contracts
  strictly, and a new resource, a new contract family, a generation below the highest, or any
  other widening still waits for review.
- If it asks for more, it is staged beside the installed version as the installation's
  `pendingUpdate`. The installed version keeps its state, grants and runtime. Admin → Plugins
  shows "Update needs review" with what the update adds compared with the running version, each
  declaration before and after; approving it activates the extension with the update's digest
  (`POST /api/v1/extensions/{id}/activate`), which applies it the same way.
- A plugin still awaiting review runs nothing, so its staged package is replaced by the newer one,
  which awaits the same review.

**There is no automatic rollback.** A failed or interrupted upgrade leaves the plugin disabled
until an administrator retries it. The reason is data safety: once the new version's migrations
may have run, the old code must never run again on data they reshaped, and Velvet cannot always
tell from its ledger whether one did (a migration's data publishes just before its ledger entry
is written). Velvet does not snapshot plugin data to roll it back.

Before applying an update, whether automatic or approved by an administrator, Velvet records a
durable "update in progress" marker on the installation with the digest installed before it. The
update owns the plugin until it ends: approving, enabling, disabling, uninstalling, upgrading,
staging, restoring data or resolving an event gap from anywhere else fails with 409
`extension_update_in_progress`, also at the update's own digest. The new version replaces the old
one in one registry write; only after it lands is the old version's runtime (its credential and
workspaces) removed, so until then the old version keeps running as it was. Then:

- A failure before the new version replaces the old one (its package cannot be staged) changes
  nothing: the old version keeps running. On the next start, a marker whose installation still has
  the digest from before is cleared and nothing else changes.
- Once the replacement has begun, any failure, of activation, a migration or completing it, leaves
  the plugin **disabled at the new version** with the failure recorded at its digest. A server stop
  at any of those steps does the same on the next start, before any plugin runs, with the reason
  `interrupted`. An update the server stopped just after it finished is kept as finished.
- Admin → Plugins then shows "Retry update". It activates the installed digest again
  (`POST /api/v1/extensions/{id}/activate`) with the update's grants, under the same durable
  marker: the digest and the migrations the ledger records are kept, and only the migrations that
  remain run. A retry that fails, expires or is interrupted ends the same way, disabled at the new
  version and retryable, never stuck migrating. A successful retry clears the failure and leaves
  the plugin enabled, or disabled when the administrator had disabled it before the update.
  Migrations remain at-least-once: one whose data published in the instant before its ledger entry
  was written runs again on the retry, so migrations must be idempotent.

Plugin data is published by moving `data` aside to `runtime/previous-data` and the new workspace
into `data`. When the server stops between those two moves, the previous data is put back: on the
next start for every plugin, and again, under the plugin's workspace lock, before activation
creates its directories or an upgrade removes runtime entries. An empty `data` directory created
in the meantime does not hide it. The interrupted publication was never acknowledged, so its
migration or invocation runs again against the recovered data. While a durable invocation's or a
protected restore's journal exists, that journal owns `runtime/previous-data` and its own recovery
decides which data survives: a durable continuation that deliberately emptied its store and
recorded a committed broker result keeps the store empty.

The installation's `updateFailure` records the version and the outcome: `verification_failed` or
`staging_failed` (nothing replaced; the old version runs on), `activation_failed` (disabled at the
new version for a retry), or `interrupted` (the server stopped during the update; disabled at the
new version for a retry). A later update that fails before replacing anything never hides a
failure at the installed version. Recording a failure runs under its own bounded context, so the
deadline that failed an update or a retry does not also stop disabling or recording it. A failed
or staged version is not retried automatically on every start; the next newer version is, and an
update applied over a failed one leaves the plugin in the state the failed one was to leave it in.
One plugin's failure never stops the others or startup.
Each outcome is written to the server log and to the audit log as `plugin.bundled_upgrade` by the
`system` actor, with the target `<id>@<version>`.

Velvet never installs a bundled plugin that is not installed, never downgrades, and never touches
a plugin version from another source: only versions in the bundle are applied. Set
`VELVET_PLUGIN_AUTO_UPGRADE_BUNDLED=false` to turn automatic upgrades off; a newer bundled
version then stages for review. Each plugin's upgrade, migrations included, is bounded to two
minutes.

### Official updates

Every hour, and once shortly after start, Velvet checks the official source for newer signed
versions of installed official plugins. It fetches nothing when no installed plugin has an official
origin. Each version passes the checks an install does (index signature, expiry and rollback,
checksum, Sigstore signature, manifest ID and version), and a revoked or incompatible version is
never applied. A version that asks for nothing beyond the current grants replaces the installed
one, keeping its state and grants, as in bundled upgrades. One that asks for more is staged beside
it for review while the installed version keeps running. A plugin awaiting review has its staged
package replaced by the newer one. The Update button on an official plugin follows the same rule.
A check never applies over a plugin that changed while it ran; it tries again next time.

Only newer versions apply automatically. A downgrade an administrator chooses goes to review, but
the next check moves the plugin back to the newest official version; to hold an older version, set
`VELVET_PLUGIN_AUTO_UPDATE_OFFICIAL=false`.

When the installed version is revoked, the newest good version replaces it. When none replaces
it, because there is none or it was staged for review or could not be fetched, an enabled
client plugin is turned off (an administrator can turn it back on) and a server plugin is logged
and audited but keeps running. Set `VELVET_PLUGIN_AUTO_UPDATE_OFFICIAL=false` to turn this off;
updates then go to review. Each outcome is written to the server log and to the audit log as
`plugin.official_update` by the `system` actor, with the target `<id>@<version>` and request ID
`scheduled`.

`scripts/bundle-plugins.mjs <velvet-plugins-dir>` builds the bundle into `bundled-plugins/`
(ignored by Git except `.gitkeep`) with the velvet-plugins packaging code. It fails when a
bundled plugin has no released manifest yet. The Dockerfile's `plugins-bundle` stage runs it when
the build is given a velvet-plugins checkout as a named context
(`docker build --build-context velvet-plugins=<checkout> ...`; `deploy/compose/build-local-images.sh`
passes the committed checkout named by `VELVET_PLUGINS_REPO`, the sibling `../velvet-plugins` by
default, and builds with `BUNDLED_PLUGINS=optional` when there is none) and the production image copies the result. Because the upgrade migration moves TMDB and
stash-box providers onto these plugins, the production target fails to build unless the bundle
carries both `app.velvetproject.metadata.tmdb` and `app.velvetproject.metadata.stashbox`. A build that is never
released may opt out with `--build-arg BUNDLED_PLUGINS=optional`; its migrated providers then report
their plugin as not installed. The release workflow checks out the velvet-plugins
repository with a short-lived read-only token from an org-owned GitHub App (the
`VELVET_PLUGINS_APP_CLIENT_ID` variable and `VELVET_PLUGINS_APP_PRIVATE_KEY` secret;
`VELVET_PLUGINS_REF` optionally pins the commit), and the direct-install archive carries the bundle
under `share/velvet/plugins`.

Indexes are capped at 4 MiB and packages at 90 MiB. Each catalog or installation request has a
60-second total download budget, including download DNS resolution. Source validation has a
10-second DNS budget, connection setup and TLS have 10-second budgets, response headers have a
30-second budget and a 64 KiB cap, and at most five redirects are followed.

## Administrator API

- `GET /api/v1/plugin-sources` lists sources.
- `POST /api/v1/plugin-sources` adds `{name, url}` and enables the source.
- `PATCH /api/v1/plugin-sources/{sourceId}` sets `{enabled}`.
- `DELETE /api/v1/plugin-sources/{sourceId}` removes a non-official source.
- `GET /api/v1/plugins` aggregates enabled sources, keeping separate rows with their `sourceId`,
  installed version and update availability. Sources whose index cannot be read are listed in
  `failedSources` while another source answers; when every enabled source fails, the request
  returns `503 plugin_source_failed` naming one source.
- `POST /api/v1/plugins/install` requires `{sourceId, extensionId, version}`. Velvet never guesses
  a source, even when only one currently provides the plugin. The package's SHA-256 must match
  the index, and its manifest ID and version must match the selection. Installing an already
  installed ID stages an update. Explicitly choosing an older version stages a downgrade.

All these operations require administrator authorization and negotiate the v1 API contract.
A disabled source cannot supply an installation. Every install, update or downgrade stops in
`awaiting_review`; it never grants permissions or enables execution implicitly.

## Manual uploads and integrity

`POST /api/v1/extensions` remains the manual fallback. The request is
`{package: <envelope>, acknowledgeUnlistedSource: true}`. The existing manual update operation,
`PUT /api/v1/extensions/{extensionId}`, requires the same acknowledgment.
Without acknowledgment Velvet returns HTTP 400 with
`extension_unlisted_source_acknowledgement_required`.
Uploads are third-party, so they cannot install or replace a first-party plugin (see Official
namespace and install origin).

The envelope retains `manifest`, base64 `executable`, and `digest`. The digest is SHA-256 over the
exact manifest bytes, one zero byte, and executable bytes. The executable remains capped at 64 MiB.
The envelope digest and manifest validation remain mandatory for both source installs and uploads.
Legacy signature, key ID and delegation properties are ignored, including on older signed packages.
No publisher key, trust root or revocation list is needed. The former signing environment variables
are ignored at startup with one warning, and no signing-state file is read or written.

Stable source errors are `invalid_plugin_source` (400), `plugin_source_required` (400),
`plugin_checksum_mismatch` (400), `plugin_server_version_incompatible` (400),
`plugin_source_not_found` (404), `plugin_version_not_found` (404),
`plugin_official_source_required` (409), `plugin_source_conflict` (409), and
`plugin_source_failed` (503). Invalid package identity, version, envelope or digest returns
`extension_verification_failed` (400). Existing extension lifecycle errors remain unchanged.

## Permission review and activation

The review response displays the declared API contract (`v1`), permissions, events, tasks, routes,
resources, storage and concurrency limits, and timestamp migrations. The Web admin shows a first
install the same detail as an update, compared with nothing installed: host brokers, outbound hosts
and methods, credential handles, and every limit and budget. Approving the review grants all of it. A storage limit of 1 GiB or more
is called out, since the plugin chooses it and its data shares the server's volume. Activation approves an explicit
permission subset bound to the package digest. Every update or downgrade revokes the old runtime
credential and requires renewed review, except an automatic bundled upgrade or official update that asks for
nothing beyond its current grants (see Automatic upgrades of bundled plugins and Official updates). Owned data remains
in the plugin namespace.

Runtime credentials stay server-side. Disabling makes the existing token unusable while disabled;
explicit Enable reuses it. Updating or uninstalling revokes the runtime for the
extension. They are never returned by the admin API, included in exports, or passed to clients.

## Permission and process boundary

The supported grants are:

- `catalog:read` and `catalog:write` for bounded versioned catalog operations;
- `events:read` for declared post-commit events;
- `tasks:run` for declared tasks and extension-owned migrations;
- `resources:write` for declared extension resources; and
- `user-data:store` for data stored only under that extension's namespace;
- `http-fetch:allowlist` for Core-brokered requests to exact reviewed HTTPS hosts; and
- `secret:provider-credential` for named opaque credential handles declared with that HTTP policy.

An extension requesting HTTP declares `httpBroker` in its manifest: exact hosts, GET/POST
methods, opaque credential handles, and request/response/time/redirect budgets. Activation grants the
HTTP and credential permissions separately. The registry derives the runtime policy from that reviewed
manifest; callers cannot submit a new host, raise a limit, or name an undeclared handle. Details and fixed
Core ceilings are in [`extension-brokers.md`](extension-brokers.md).

A WASI capability requests broker work by returning a `brokerRequest` in the v1 response envelope. Core
returns one `brokerResult` by reinvoking the module with the original request. Continuations share the
copy-on-write `/data` workspace. HTTP continuations can also carry bounded JSON state in the envelope.
The reviewed request budget limits continuations, and data commits only after the final successful response.

Velvet invokes the reviewed module through a separate Velvet worker process and bounded JSON on
standard input/output. The pure-Go WASI runtime exposes no network and mounts only a copy-on-write
workspace at `/data`; the package is compiled before invocation and is not mounted into the guest. The first call
to a version compiles it in a process of its own, for at most two minutes, whatever the caller's time limit is. The User
Data plugin is compiled unasked once the server has started, and after it is approved or updated. If a compile
fails, the plugin cannot be used; the server log says why, and it is tried again after 30 seconds, then after longer pauses,
at most 5 minutes, or as soon as it is approved or enabled. One plugin is compiled at a time, and it holds one of the
places for plugin processes. With `VELVET_PLUGIN_MAX_WORKERS=1` no other plugin can run meanwhile.
WASI `random_get` reads the host's cryptographic random source, so every worker draws fresh bytes.
The guest wall and monotonic clocks are deliberately wazero's fake clocks; a plugin that needs the
time takes it from its request.
Invocation has a context deadline, shared per-extension concurrency limit, memory limit, response
limit, cancellation, and a complete owned-storage quota check before the workspace is atomically
published. Writes count against the manifest's `maxStorageBytes` as they happen: a write, truncate or
link that would take the workspace past it fails with `EIO`. Each worker process also lowers its own
file size and CPU time limits, and on Linux its address space (4 GiB); a worker past its CPU limit
exits. Worker processes of all plugins together are bounded by `VELVET_PLUGIN_MAX_WORKERS` (1 to 64,
default the CPU count between 2 and 8); a call waits for a slot within its timeout. Failed, canceled, or oversized workspaces are discarded. The extension contract exposes
no SQL connection, arbitrary SQL command, database filename, host token, component monkey-patching,
native-client JavaScript injection, or unrestricted API-key query parameter. Production operators
should additionally keep the server container's normal read-only media and least-privilege runtime
boundaries; an extension is executable code and must be trusted accordingly.

Requests and responses use the following envelope:

```json
{
  "version": "v1",
  "requestId": "task-unique-id",
  "kind": "task",
  "name": "declared-task",
	"method": "PUT",
	"actor": {
		"id": "extension-scoped-hmac-pseudonym",
		"role": "user"
	},
  "payload": {}
}
```

For authenticated user-facing routes and resources, Velvet supplies the HTTP method and a trusted
actor containing only `user` or `admin` plus a stable HMAC pseudonym scoped to that extension ID.
The raw OIDC subject, username, email, claims, and token are never passed to an extension. Different
extensions cannot use these pseudonyms to correlate the same account. Host events and administrative
migrations omit actor context.

The HMAC key lives only in the persistent extension root. A full `/data` backup preserves actor
mapping on the same instance; an individual extension export intentionally excludes the key, so an
import into another instance cannot correlate accounts from the original server.

The extension returns the same `version` and `requestId`, an `ok` boolean, and either a bounded
`payload` or a safe `error` string.

## Event semantics

Core writes an event to its embedded transactional outbox in the same database transaction as the
catalog mutation. A rollback removes both; a commit makes both durable. A background dispatcher then
fans the event out idempotently to eligible extension queues and removes the Core handoff row only
after every eligible queue has accepted it. This covers catalog changes made by HTTP commands and by
background scan, inspection, reconciliation, metadata, artwork, and assisted-curation work rather
than inferring changes from an HTTP status. Each event includes an immutable ID, type, origin,
transaction ID, ordering key, monotonically increasing sequence, occurrence time, bounded JSON
payload, and an origin trace.

Eligible events are durably queued on the local extension namespace and delivered at least once in
strict sequence order. A failed delivery blocks later events for that extension, records a bounded
exponential retry, and moves to a dead-letter queue after the manifest's retry limit. Restart retains
pending deliveries and attempts. An event whose trace already includes the target extension is not
redelivered, preventing an extension-origin cycle. Disabled, uninstalled, ungranted, or undeclared
subscriptions receive no new events.

The host keeps at most 32 MiB and 2,048 files of pending plus dead-letter events per subscribed
extension. A retained file older than 30 days also trips the retention limit when a new event is
published. When a limit would be crossed, Core durably records the first missed event's digest,
sequence, reason, and retained queue size in the administrator's plugin list, then quarantines only
that subscriber. Its guest is no longer invoked and later events for it are skipped; healthy
subscribers continue to receive the committed event. The success cursor is never advanced for a
skipped event. A separate durable skipped-sequence high-water mark prevents a retried SQL outbox row
from reappearing after resolution. Delivery during quarantine is therefore not at-least-once for that subscriber, and
the missing events cannot be replayed from its queue.

An administrator can resolve the gap through the Plugins page or
`POST /api/v1/extensions/{extensionId}/events/gap/resolve` with the recorded digest and explicit
acknowledgment. This discards that subscriber's pending and dead-letter files, records their counts
and resolution time, and allows future events to queue. It cannot replay skipped events. A crash
during resolution leaves the subscriber quarantined and the same request can be retried. The most
recent resolved gap stays visible until a later gap replaces it. Disabling or upgrading a plugin
does not clear its gap; uninstalling it removes its runtime queue and installation record.

## Owned data, migrations, and export

Extension data lives under `/data/extensions/installed/<extension-id>/data`. Timestamp migration IDs
use `YYYYMMDDHHMMSS_name`, are strictly ordered in the manifest, and invoke only a declared
out-of-process task after activation with `tasks:run`. Velvet records successful receipts beside the
extension data, not in Core PostgreSQL. Delivery is at least once across a crash, so each extension
migration must be idempotent.

Upgrades preserve the owned namespace and run only unapplied migrations after renewed review.
Disable preserves data but stops execution. Export produces a bounded ZIP of `data/` and migration
receipts only. Uninstall-retain removes package/runtime material while keeping owned data; an
explicit uninstall-delete removes the entire extension namespace.

This boundary lets an optional user-data extension own profiles, event histories, cross-device saved
views, favorites, playback history/resume, playlists, preferences, and exclusions without those
tables or retention policies becoming part of Core. A deployment that never installs that extension
stores none of that personalization data.

### User data and clear generations

[Personal sync and recovery](user-data-privacy.md) describes the server key, administrator
acknowledgment, individual consent and storage migration. Core blocks the generic administrator
export and restore routes for this plugin. The restore rules below apply to operator backup
recovery.

User Data 0.12.0 declares `privateStorage.contract: account-documents.v1` in the signed manifest.
The host currently supports this contract only for User Data. A declaration change requires review.
The plugin owns document contents, migrations, erasure and synchronization. Each declared
directory contains `<actor>.json`. The optional `sidecars` directory also exposes that actor's
existing legacy sidecars and lets the plugin create one more file, `<actor>.json.watched`, sealed
like every other document. Only the `scheduled` directory can supply opted-in records to the
release task. The clear-generation directories remain reserved for recovery metadata.

The host provides a filtered view of `/data`. Read or replace a whole encrypted document.
Truncate on write, then sync or close to seal the complete document. Atomic replacement
uses the sibling `.tmp` name and a rename to its final name. Opening an existing document
write-only without truncation is for sync only. Append, random writes, links, and other
renames are unsupported. Stat reports the plaintext length. Upgrade Core before the plugin.

Core reaches the `app.velvetproject.user-data` plugin only through its typed operation catalog
(`internal/userdata`). Every user operation, reads included, goes out under the newest of `home-rails.v6`,
`home-rails.v7`, `home-rails.v8`, `home-rails.v9` and `home-rails.v10` the plugin declares, and every account release-following command under
`release-following.v2`; a plugin without them answers 503 `user_data_upgrade_required`
(`release_following_unavailable` for release following). Saved searches (`list_saved_searches`,
`put_saved_search`, `delete_saved_search`), and a `clear_categories` naming `saved_searches`, need
`home-rails.v7` (user-data 0.5.0); a v6 plugin answers `user_data_upgrade_required` for them alone, and
`capabilities.userData.savedSearchesAvailable` is false. Only Core's own handoff `import` keeps the oldest
contract that carries it, and the release-schedule task keeps its `release-following.v1` bytes.

A saved search is a name, the browse page it reopens (`scenes` or `performers`), that page's
search text, and the page's own filter parameters plus the account settings it reads (for example
`contentCategory` and `vrFilter`). Core bounds it (100 per account; filters an object of at most 32 keys
whose values are strings of at most 500 bytes or arrays of at most 200 non-empty strings, 8192 bytes in
all) and forwards it; neither Core nor the plugin interprets the filters, so, like the settings documents,
saved searches pass Account Scope unfiltered: reopening one runs the page's ordinary, scoped request.
A saved search of the catalog search page (`search`) needs `home-rails.v12` (user-data 0.10.0); an older
plugin is never asked to store one (`user_data_upgrade_required`), and a list names the search page only to
a client that asks for it with `page`.

Leaving out watched scenes (`list_watched`) and taking a scene out of the history (`remove_history`) need
`home-rails.v13`; an older plugin answers `user_data_upgrade_required` for them alone, and
`capabilities.userData.watchedFilterAvailable` is false. The plugin decides what counts as watched. User Data
0.12.0 answers the newest 100 of the history, and for good every scene watched for a minute, or for a quarter of its
length if it is shorter than four minutes, but never after less than five seconds. It keeps at most 44,900 of these
lasting marks, so an answer has at most 45,000 scenes; above that the oldest mark goes. The answer goes into one
catalog query and is never stored, cached or logged by Core. A `catalog:query` call with `watched` is denied:
comparing the two lists would show what a person watched.

Core sends the scene's length from the catalog as `sceneSeconds` beside every view it forwards (`put_history`, and
`sync_apply` for `history`), and leaves it out when unknown or under an older contract. The length in the view itself
comes from the client, is stored as sent, and never decides.

A saved clip (`home-rails.v8`, user-data 0.6.0: `list_clips`, `put_clip`, `delete_clip`, and the
`clips` category) is a scene, a range (`startMs` to `endMs`) and a name: a range a person marked with the player's
A-B loop. Core bounds it (500 per account; `0 <= startMs < endMs <= 1,000,000,000` ms; a name of 1 to 200 bytes)
and forwards it; the plugin stores the scene id it is given and never resolves it. Unlike a saved search, a clip
names a catalog scene, so it is scoped: a put naming a scene outside Account Scope is refused as a missing scene,
and each answered clip is first resolved to the scene it now reads as (`CanonicalSceneIDs`, following
`scene_identity_merges`), then kept only when that scene is listable. A scene identity merge therefore never
rewrites the plugin's data, as with every other scene-keyed user-data record (the source scene stays a redirect),
but a clip saved on the merged-away scene is listed on the surviving one, and the next put of it (a rename) stores
it there. A v7 plugin answers `user_data_upgrade_required` for clips, and a clear naming `clips`, and
`capabilities.userData.clipsAvailable` is false. Under `home-rails.v8` a put of a new clip (or saved search) past its
limit is a capacity refusal: the plugin answers `ok:true`, `status: "limit_reached"`, the category, the limit and the
account's map, Core checks it strictly (the write's own category, a whole limit up to its bound) as
`userdata.ErrLimitReached`, and answers 409 `clip_limit_reached` (`saved_search_limit_reached`). An `ok:false` answer
stays unavailability (503 `user_data_unavailable`), so a full collection never reads as user data being gone.

`home-rails.v9` (user-data 0.7.0) adds `get_timed_action_choices`, `put_timed_action_choice`, and
`delete_timed_action_choice`. Choices share the `settings` clear generation, leaving the twelve-key
map unchanged. Clearing settings deletes choices. Reads and puts require the scene in Account Scope.

`home-rails.v10` (user-data 0.8.0) adds a person's own scene ratings: `get_rating`, `put_rating`,
`delete_rating` and `list_ratings`, and the `ratings` category. A rating is 0.5 to 5 in steps of 0.5, one
per library and scene (5,000 per account; a new one past that is a capacity refusal, 409
`rating_limit_reached`). Reads and writes require the library in Account Scope, and reads, puts and the
scene check also require the scene in it; a delete checks only that the library is listed, as a favorite
delete does. A list leaves out ratings whose scene is no longer in the library. A v9 plugin answers
`user_data_upgrade_required` for ratings, and a clear naming `ratings`, and
`capabilities.userData.ratingsAvailable` is false.

Rolling back: once user-data 0.8.0 has run, its counter files carry the `ratings` key, and a Core without
`home-rails.v10` refuses a user-data restore until the server rolls forward. Normal traffic still works.

Each user-data category has a clear generation, a counter the plugin bumps when the category is cleared
: `resume`, `scene_favorites`, `entity_favorites.performers`, `entity_favorites.studios`,
`entity_favorites.tags`, `playlists`, `history`, `settings`, `recommendation_feedback` and
`release_following`, from `home-rails.v7` `saved_searches`, from `home-rails.v8` `clips`, and from `home-rails.v10` `ratings`. Every write carries `clearGeneration`, the generation of its category, and the plugin
applies it only while that is the current one; otherwise it answers `ok: true` with `status: "erased"`,
the category, and the account's `clearGenerations`, and writes nothing. Clears (`erase_user_data`,
`clear_categories`, `clear_history`, `clear_entity_favorites`, a feedback reset, a release-following
erase) carry no generation and bump their categories in the same invocation. Every home-rails.v6 answer and
every release-following.v2 account answer carries the full map; one without it is outside the contract (503).
Core checks that map strictly (exactly the ten v6 keys, the eleven of home-rails.v7, all twelve under
home-rails.v8 and v9, or all thirteen under home-rails.v10, integers from 0 to
999,999,999,999,999) and
that a refusal names the write's category; anything else is the plugin answering outside the contract.
An `ok: false` answer (including one over a missing or corrupt counter file) is unavailability, never a
refusal: 503 `user_data_unavailable`, and no generations are reported.

Core's handoff `import` is a write too. Legacy rows are older than any clear or restore advance the plugin
has recorded, so for each account Core imports a category's rows only with positive evidence that nothing
cleared or advanced it since: it reads the plugin's stored counters and tombstone for that account (under
the workspace lock), and requires the category's generation to be 0 and the tombstone's high-water mark not
to exceed the counters (no lost or lowered counters). Otherwise the clear wins: the rows are dropped, never
sent, and logged with the account's digest, the category and the row count. This covers any non-zero
generation, all-equal or not (an erase of everything, a restore advance, a counter recovery), counters
restored lower than the high-water mark, lost counters, and unreadable files. The handoff then completes
and Core drops its tables, so user data never stays unavailable over it. A freshly established account
(all zeros, high-water 0) and an account the plugin never saw import everything. The rest is sent in
batches with the account's map from `get_clear_generations` (v6) as `clearGenerations`; when the plugin
refuses a batch (`status: "erased"`: a clear landed between the read and the import) Core reads the
evidence again, drops what moved and sends the rest; batches already acknowledged are not sent again, and
no later attempt can bring a cleared category back. Each account is one snapshot: Core holds restores of the
plugin's data off (the restore-publication lock, taken before the workspace lock as publication does) from
its evidence read through its last import, so no restore can publish older counters, or a tombstone without
counters, in between. A restore reads its whole upload before it takes that lock, and waiting for the
lock (the handoff's or a restore's) stops when its context is canceled, so a slow upload never holds the
handoff up and shutting the handoff down never waits for a restore. If the map still cannot be read
because the counters are lost, Core reads the evidence again and drops the rows rather than failing. At most three attempts per account; the handoff then fails
for a later retry. `ok: false` from the import itself fails as before. Core never sends the legacy `state` resource's
`migration_import` itself.

A restore of any plugin's owned data reads its upload without holding a lock, so what publication depends
on is snapshotted when the restore starts and compared under the workspace lock before it publishes: the
installation's registry record (identity, manifest and its limits and migrations, package digest, state,
grants, credential, the applied-migration ledger, storage choice, install and update times; not the event
delivery bookkeeping). If any of it changed while the upload was read (an upgrade, approval, migration,
disable, enable or reinstall), the restore is refused with 409 `extension_changed_during_restore` and
nothing is published: its backup is from before the change, and a migration already in the ledger would
not run again over it. Every lifecycle change takes the workspace lock, so none can land between the
comparison and publication. A migration publishes its data and writes its ledger entry in one hold of that
lock. A restore is also refused while the installation is migrating (409 `extension_migrating`), checked
when it starts, before the upload is read, and again before it publishes.

A restore of the user-data plugin's owned data is refused with 409 while Core's legacy handoff is pending:
at once, before the upload is read, when it is pending at the start, and before publication when it became
pending, or imported an account, while the upload was read (`extension_changed_during_restore`). The
handoff imports Core's rows account by account and then drops Core's tables, so a restore published while
it runs, or after it ran during the upload, would replace imported rows with a backup that lacks them while
Core no longer has them either. The code says what to do:
- `user_data_handoff_pending`: the handoff is running or retrying; retry the restore once it has finished.
- `user_data_handoff_stopped`: the handoff stopped on a permanent failure (the plugin refused the rows, or
  they belong to a second OIDC issuer) and is not retried on its own, so every user-data restore is refused
  until it is fixed. Find "user-data handoff stopped" in the server log and fix the cause: update or fix
  the plugin, or, for additional OIDC clients on another issuer, configure only the issuer the legacy rows
  belong to until the handoff has run. Then disable and enable the user-data plugin, or restart Velvet, to
  run the handoff again, and restore once it has completed. (Holding the advance, below, is still needed: Core's
legacy rows can come back after a restore with a restore of Core's own database.) A backup-bundle restore
only publishes onto a missing installation, so the handoff, which needs the plugin, cannot be running.

A restore rolls user data back to the backup, including data cleared after the backup was taken; a clear
that succeeds while the upload is read is no different from one made just before the restore. Clients are
never left holding a generation alongside different data: afterwards every category of every account is at
a newer generation than any issued before (below), so every client refetches.

Restoring the plugin's owned data from an installation backup never lowers the
counters. Core merges the archive's `/data/clear-generations/<actor>.json` and
`/data/clear-generations-established/<actor>.json` upward into the installation's current ones: per actor
the larger value of every category and the larger high-water mark, for the union of actors, so an erased
account present only as a tombstone in the archive stays known on a fresh install. Any other file in those
directories is kept from the current data only; a malformed actor file on either side fails the restore.
Then Core runs the plugin's system-only `clear-generations` task (`advance_all_clear_generations`, a
fresh `restoreId`), as the plugin's system actor, until it answers `remaining: 0`, so every client-held
generation is stale and every queued pre-restore edit is refused. Until that succeeds no ordinary user data
is served:
- the pending advance is a marker beside the owned data;
- the provider lookup every user-data call makes runs it first (503 while it is pending or failing);
- the runner refuses ordinary user-data invocations while it is pending, checked under the workspace lock,
  so a call admitted before the restore published cannot slip past it (the advance, the plugin's
  migrations and the legacy handoff are exempt);
- restore publication and the advance are serialized on one lock, and the marker is removed only under it
  and only when it still names the restore just advanced, so an older advance never clears a newer
  restore's marker.

An administrator restore of an enabled store runs the advance at once and fails on `ok: false`; a restore
the installation cannot serve yet (awaiting review) runs it on first use. While Core's legacy handoff still
has rows the advance is held, so the handoff reads the generations as they were and imports against them;
the advance runs after the handoff commits. Repeating a backup-bundle restore of the same bundle is a no-op
when every other file matches and merging the archive's counters into the current ones changes nothing.
The generic task path refuses the task for every caller (`userdata.SystemTask`).

The guarantee rests on the runner. A `user-data:store` invocation holds the installation's workspace lock
for its whole run and publishes its workspace only when it answers `ok: true`, so invocations of one
installation are serial and all-or-nothing whatever `maxConcurrentTasks` admits. A generation check and
its write, or a clear's deletions and bumps, can therefore never interleave with another invocation, and
an invocation that fails or traps leaves nothing behind
(`TestUserDataStoreInvocationsAreSerialAndAllOrNothing`). The plugin cannot lock anything itself; WASI has
no `flock`.

Every resource of the plugin is reserved for Core: the generic
`/api/v1/extensions/{extensionId}/resources/{resource}` endpoint refuses `home-rails`,
`release-following` and the legacy `state` (400 `invalid_extension`) for every caller, method, contract
and operation, so no client can choose an older, unchecked contract, send the handoff import, or erase
the legacy state in the middle of the handoff. No first-party client uses that endpoint for user data.

## Distribution and publication

Plugins release independently of Core. The official source supplies discovery metadata and package
checksums; the WASI sandbox and administrator permission review define the execution boundary.
The planning registry in [first-party-portfolio.md](plugins/first-party-portfolio.md) is review
metadata, not an installation index. Only published releases appear in a live source index.


### Abandoning an unfinished invocation

Disable persists disabled authority even if a direct-store invocation left a corrupt or unfinished
journal. It keeps the existing credential, grants, owned data, and exact journal bytes. A repeated
Disable keeps the same installation timestamp. Disable waits for persistent workers holding the
workspace lock; queued workers and configured task timeouts can exceed the gateway request timeout.
If a request times out, refresh the installation before retrying.

Only administrators see `invocationRecovery`, and only on disabled installations. An actionable
journal token identifies exact evidence bytes; it is not a credential. Enable, activation, upgrades,
owned-data export/import and either uninstall choice remain fenced while a journal entry exists,
including a dangling symlink. Package-only backup export remains available.

Administration → Plugins offers **Abort unfinished invocation** with an explicit acknowledgment.
The equivalent v1 command is `POST /api/v1/extensions/{extensionId}/invocation/abort` with
`expectedDigest`, the exact listed `expectedUpdatedAt`, `journalToken`, and
`acknowledgePreservedEffects: true`. Refresh and review after busy/conflict responses. Abort requires
a disabled current installation, no active calls, a real live data directory, and no pending
protected restore. Missing live data or unsafe evidence requires operator storage repair; abort
never creates an empty replacement or restores `previous-data`.

Abort preserves existing plugin data and committed or partial broker effects. Direct-store writes
from a failed task can remain, and catalog/plugin consistency is not promised. Abort never runs the
guest, dispatches a broker, rolls back changes, or marks an event/job/migration successful. Enable
remains a separate action and may allow queued work to retry through its existing delivery policy.
If the process died during Approve and left a migrating journal, use **Disable → abort → Approve**.
Pending migrations still prevent Enable after abort.

The host archives only the unchanged journal under its private recovery evidence directory,
outside package/runtime trees and ordinary exports. A synced receipt alone is inert. The journal
rename is the commit, performed last; a completed receipt is immutable only alongside its matching
archived regular journal. Exact request retries return that same historical receipt only when no
newer live journal or protected restore exists and no call is active, even after Enable or Upgrade.
A restored live journal plus an inert receipt can be aborted with new valid disabled-generation
preconditions. An old receipt never clears newer live evidence. A sync error returns failure without
undoing a visible rename; retry the exact request to finish durability. Evidence is retained through
upgrade and uninstall-retain; explicit permanent data deletion purges raw recovery journals, retaining only the redacted receipt.
A retry after raw evidence deletion conflicts.

This is a single-writer host-filesystem protocol. Linux and macOS use nonblocking, nofollow regular
file reads; unsupported platforms refuse recovery reads. It does not support several server processes
sharing one registry or an independent hostile OS directory writer. Filesystem directory sync and
rename durability still depend on the host filesystem and storage device.
