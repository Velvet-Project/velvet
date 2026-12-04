# First-party plugin portfolio

Which first-party plugins exist, who owns each problem, and what must be true before an entry
becomes installable. The machine-readable planning registry is
[`first-party-portfolio.json`](first-party-portfolio.json), validated by
[`first-party-portfolio.schema.json`](first-party-portfolio.schema.json).

## Non-installation guarantee

**Adding a catalog never installs a plugin.** A catalog is discovery metadata, not an authorization
grant. Core ships with zero plugins installed or enabled. An administrator must select an exact
source and exact package version, verify its checksum, install it, and then review its permissions
and data lifecycle before activation. Recommended means “the project expects many installations to find this
useful”; it never means installed, enabled, or consented by default. The production image bundles
some first-party plugins (see [Bundled plugins](../extensions.md#bundled-plugins)); first-run setup
offers them, and they install only after the administrator confirms.

No planned entry is installable: the planning registry sets `installable`, `defaultInstalled`, and
`defaultEnabled` to false. Planning metadata must never be interpreted as a package URL or install instruction.

## Portfolio taxonomy

- **Recommended** — broadly useful, maintained first-party functionality that remains an explicit
  administrator choice. User Data is the initial example.
- **Optional** — a supported integration or specialized capability that many deployments do not
  need, including individual metadata providers and client-local interactive drivers.
- **Experimental** — available only after its security, privacy, resource, and compatibility gates
  pass; support and data-format stability may be narrower. People Identification is explicitly in
  this class because it handles biometric-derived data.
- **Migration-only** — visible only during an explicit migration window, supports a bounded
  allowlist, and is removed after verified cutover.

There is no public “private” classification. Community, private and operator extensions use their
own publisher IDs and catalogs and are never presented as Velvet first-party software. Example
extensions remain SDK examples, not supported products. Internal deployment packages remain
private and cannot enter the public catalog accidentally.

## Repository and package identity

First-party plugin source lives in the `Velvet-Project/velvet-plugins` monorepo. Each plugin has a
stable reverse-domain package ID and a unique `plugins/<package>` source directory. Renaming a
product does not change its package ID. Splitting or merging packages requires an explicit migration,
replacement IDs, and deprecation record. The extension SDK, OpenAPI, and examples remain in
`velvet-server` under Apache-2.0; production first-party plugin code is AGPL-3.0-only.

The official source is maintained by `org.velvet-project`. Its release index names exact package
versions and SHA-256 checksums. Core checks the index schema, network destinations, checksum,
package envelope digest, manifest identity and minimum server version before staging a package for
administrator permission review. Publication does not require signing keys or a key ceremony.

## Catalog and review contract

A live catalog entry must contain the stable ID, display name, version, immutable package URL,
SHA-256 digest, publisher, source and issue URLs, license, Core/SDK
compatibility range, classification, release channel, permissions, broker capabilities, exact
network destinations, owned-data lifecycle, resource ceilings, privacy disclosures, support status,
and deprecation/replacement facts. Mutable “latest” package URLs are forbidden.

Publication requires all gates listed in the machine-readable registry. Every release needs
reproducible build evidence and an SBOM; checksum and envelope digest verification; exact permission and
outbound-host review; bounded CPU, memory, storage, concurrency, cancellation, and retry evidence;
export, erasure, disable, uninstall, backup, and restore tests; privacy and manual-authority review;
localization and accessibility coverage; compatibility conformance; and a named maintainer. Review
is repeated when permissions, brokers, destinations, owned data, or privacy classification changes.

The planning entries currently target Core API `>=api-v0.1.0 <api-v1.0.0`. Server extensions target
extension contract `v1`; the interactive client package targets `timed-action-driver-v1` and the VR
Hub targets `webxr-player-v1`. A live release must narrow these planning ranges to the versions
proven by its conformance run, and Core must reject installation outside that range. Supporting the
latest two stable Core releases is the maintenance promise; the compatibility range is the
install-time authority.

Client plugins (`distribution: client-plugin`) are official only. Core installs and enables one only
from the official source with a verified Sigstore signature, refuses uploads, bundled copies and
backup restores of them, and serves their files to Web from the verified bundle, which it never
unpacks. An enabled client plugin needs a supported API version and a slug no other enabled client
plugin uses.

Core's v1 extension permissions remain the only permissions a package may request directly:
`catalog:read`, `catalog:write`, `events:read`, `tasks:run`, `resources:write`, and
`user-data:store`. Capabilities named under `requiredBrokers` are architectural prerequisites, not
secretly granted permissions. Their presence keeps an entry blocked until Core implements and
reviews the broker. Extensions receive no database handle, arbitrary SQL, unrestricted filesystem,
ambient network, server credential, or customer path.

## Portfolio ownership

| Package | Class | Owned problem | Publication posture |
| --- | --- | --- | --- |
| `app.velvetproject.user-data` | Recommended | Profiles, favorites, history, playlists, ratings, and recommendation state outside Core | First stable priority; explicit install only |
| `app.velvetproject.metadata.stashdb` | Optional | StashDB identity resolution, metadata, and performer galleries | Exact-host broker and immutable release required |
| `app.velvetproject.metadata.theporndb` | Optional | ThePornDB metadata and marker proposals | Markers implemented over `metadata-provider.v1`; unreleased |
| `app.velvetproject.metadata.tmdb` | Optional | Normal-film and television metadata | Implemented over `metadata-provider.v1` and bundled with the server, replacing Core's retired `tmdb` adapter; release needs provider attribution UI |
| `app.velvetproject.metadata.babepedia` | Experimental | Babepedia performer metadata and galleries | Implemented over `metadata-provider.v1`; unreleased |
| `app.velvetproject.metadata.boobpedia` | Experimental | Boobpedia performer metadata and portraits | Implemented over `metadata-provider.v1`; unreleased |
| `app.velvetproject.metadata.timestamp-trade` | Experimental | timestamp.trade timing evidence | Implemented over `metadata-provider.v1`; unreleased |
| `app.velvetproject.people-identification` | Experimental | Face seeding, clustering, and multi-person tag proposals | Biometric privacy and vector/media brokers required |
| `app.velvetproject.migration.stash-compat` | Migration-only | Bounded Stash cutover operations | Hidden outside migration mode and time-bounded |
| `app.velvetproject.interactive.local-drivers` | Optional | Client-local funscript device drivers | Driver safety matrix and client registry required |
| `app.velvetproject.protocol.dlna` | Experimental | Optional local DLNA/UPnP adapter | Demand, threat model, and LAN broker required |

Metadata providers remain separate packages because they have different credentials, terms,
destinations, attribution, failure modes, and operator consent. They share Core's provider proposal,
provenance, refresh, and manual-authority contracts instead of duplicating those systems. There is no
generic arbitrary-host gallery scraper in the first-party portfolio.

People Identification owns embeddings, profiles, clusters, model artifacts, and vector indexes.
Core owns authentication, canonical relationships, provider provenance, durable job lifecycle,
audit, and manual authority. It requires PostgreSQL with pgvector. The plugin has no network access and cannot upload biometric-
derived data. Disabling it stops analysis while accepted Core tags remain. Uninstall provides an
explicit retain-private-state or permanently-destroy choice.

Interactive drivers run at the client boundary. They require an explicit connection gesture,
capability checks, range and speed limits, a permanent stop control, and deterministic disconnect.
Neither scripts nor device activity are sent to a proprietary device cloud. DLNA is intentionally
demand-gated rather than promised: no adapter ships until LAN discovery, opaque playback resources,
revocation, bounded device state, and a threat model have conformance evidence.

## Data lifecycle rules

Every plugin declares the records it owns and separate behavior for retention, export, erasure,
disable, and uninstall. Disable stops work and access but is not erasure. Uninstall must present the
documented choice before deleting owned data. Sensitive plugin data is excluded from general Core
catalog exports unless the administrator explicitly requests a protected plugin export.

Accepted Core facts survive plugin disable and uninstall. Provider refreshes never delete downloaded
images or accepted Core metadata. A removed upstream object retains provenance and becomes
unavailable through Core's retention model. Manual relationships, manual metadata, rejections,
identity corrections, and safety choices remain authoritative over plugin proposals and reruns.

Network access is deny-by-default. Outbound HTTP uses the `http-fetch:allowlist` broker
([Extension capability brokers](../extension-brokers.md)) with exact hosts; wildcards and arbitrary
redirects are forbidden. Credentials stay Core-owned and reach a plugin only as scoped handles. A
host returned in a provider response is not trusted until it is on the reviewed allowlist. People
Identification and User Data have no network permission; local interactive drivers and a future
DLNA adapter stay within their local boundary.

## Support and deprecation

A stable first-party plugin supports the latest two stable Core releases and receives at least twelve
months of maintenance from its release. Deprecation is announced at least 180 days and two Core minor
releases before removal. A deprecation notice names the reason, replacement, data export path,
compatibility end, and uninstall consequences. Security withdrawals may happen immediately by removing the affected version from the source
index; operators should disable affected installed plugins. Source withdrawal does not remotely
disable already installed packages.

Experimental packages publish their narrower support promise and cannot silently graduate. Migration
packages publish an end date and verified exit path. A plugin without a maintainer is deprecated; it
is not left indefinitely “recommended.” Stable IDs and historical manifests remain available
for verification even after package retirement.

## Stash-era workflow decisions

The machine-readable registry is authoritative for these mappings:

- Babepedia Gallery and its performer-gallery behavior belong to the Babepedia connector. Boobpedia
  performer pages belong to the Boobpedia connector. The generic Performer Gallery Scraper is rejected
  because arbitrary hosts defeat permission and terms review.
- StashDB Performer Gallery and Stash Matched Performer Scrape are one StashDB connector workflow.
- The Porn DB Markers belongs to the ThePornDB connector; imported markers are proposals. Core's
  built-in `tpdb_markers` adapter is retired in favor of that plugin.
- timestamp.trade remains a narrow experimental source connector. Core's built-in `timestamp_trade`
  adapter is retired in favor of that plugin.
- stash-box GraphQL metadata (StashDB, ThePornDB, FansDB, administrator-approved custom endpoints)
  comes from `app.velvetproject.metadata.stashbox`, bundled with the server; Core's built-in `stash_box`
  adapter is retired in favor of that plugin, as the `tmdb` adapter is for
  `app.velvetproject.metadata.tmdb`. The planned StashDB gallery connector entry is not yet reconciled
  with it.
- Stash User Data becomes the optional User Data plugin and is never installed by default.
- Extended Stats is Core search/statistics, Tag Graph is Core catalog discovery, and Duplicate Tag
  Finder is Core dedupe/curation. Creating plugins for them would produce competing authorities.

These ownership choices prevent two first-party packages from mutating the same domain independently.
New candidates must name one owned problem, explain why Core is not the correct owner, identify every
overlap, and either consolidate or explicitly reject the competing behavior before catalog review.
