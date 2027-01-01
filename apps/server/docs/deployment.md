# Self-hosted deployment

Velvet Server does not require a Velvet-operated cloud service. This page covers the Server-only
Compose file in `apps/server` (`compose.yaml`): the server with PostgreSQL, ephemeral Valkey, one
persistent Velvet directory, and one read-only parent media mount. To run Velvet with the Web app,
use the [install guide](../../../docs/install.md) and [`deploy/compose`](../../../deploy/compose/README.md).

## Start and verify

From `apps/server`:

```sh
cp .env.example .env
# Edit .env and set VELVET_MEDIA_PATH and VELVET_POSTGRES_PASSWORD first.
docker compose build --build-arg BUNDLED_PLUGINS=optional
docker compose up -d
docker compose ps
```

The production image must bundle the first-party plugins from a `velvet-plugins` checkout
(`docker build --build-context velvet-plugins=<checkout> .`). `BUNDLED_PLUGINS=optional` builds
without them for a local image that is never released; its migrated providers then report their
plugin as not installed. To run a published image instead, set `VELVET_SERVER_IMAGE` in `.env` and
use `docker compose pull`.

Before starting the deployment, set `VELVET_MEDIA_PATH` in `.env` to an existing highest safe
common parent of the media folders. Compose fails instead of creating an empty source directory
when that path is missing. For
example, mounting `/srv/library` produces `/media/movies`, `/media/scenes`, and `/media/vr`
inside the container without flattening their directory hierarchy. Register those child paths as
separate locations in your Velvet library. Velvet does not scan `/media` implicitly.

The API is published on port `8080` by default. Set `VELVET_PORT` before starting Compose to choose
a different host port. Restrict that port with the host firewall or a trusted reverse proxy. Every
versioned catalog operation is authenticated. OIDC `user` identities can read catalog
resources; OIDC `admin` identities can also execute administrative commands. Unknown roles and
missing credentials fail closed.

## Configuration

For optional private S3-compatible artwork storage, see [Managed artwork storage](managed-storage.md).
Local storage remains the default; the optional Compose overlay affects only new managed files.

Compose fixes the container listen address and uses the private PostgreSQL service by default.
Set `VELVET_POSTGRES_PASSWORD` through the local `.env` file or an operator-owned secret mechanism;
never commit a production password or DSN. `PUID` and `PGID` select the non-root host identity that
writes `./data`; the short-lived initialization container creates and assigns its persistent
subdirectories before the server starts. Operators can also set `VELVET_LOG_LEVEL` and
`VELVET_SHUTDOWN_TIMEOUT`.

In this Server-only Compose file Valkey is ephemeral (`--appendonly no`) and the server gets no
`VELVET_REDIS_URL`. The `deploy/compose` stack persists Valkey and uses it for caches and sessions.
Losing Valkey never loses a library: PostgreSQL holds the durable state.

Service images: `.env.example` names the PostgreSQL, Valkey and initialization images
(`VELVET_POSTGRES_IMAGE`, `VELVET_VALKEY_IMAGE`, `VELVET_INIT_IMAGE`) by the same tag and digest as
`compose.yaml`. Those are the exact images the release vulnerability gate scans
(`scripts/deps/third-party-images.txt`), and `.env` overrides the Compose defaults, so keep those
lines as copied. A bare tag such as `postgres:17-trixie` would run whatever that tag points to at
the time, not the scanned image. The offline bundle's `images.env`, loaded after `.env`, replaces
them with the tags it loaded from `images.tar` (see "Offline installation and upgrade").

PostgreSQL versions: Compose and the offline bundle ship PostgreSQL 17 (`postgres:17-trixie`,
pinned by digest), and CI runs the server tests against PostgreSQL 18. No hard minimum is declared;
the provider ID details read was also checked on PostgreSQL 15.

Before moving an existing Alpine database to Debian, follow the
[database upgrade guide](../../../docs/install.md#bundled-postgresql-upgrade-from-alpine-to-debian).

### Using an external PostgreSQL

For the Web and Server stack, follow the [external PostgreSQL instructions](../../../deploy/compose/README.md#external-postgresql).
For Server alone in an `apps/server` checkout, set these entries in `.env` and set
`VELVET_POSTGRES_PASSWORD` to the database role's password.

```dotenv
COMPOSE_FILE=compose.yaml:../../deploy/compose/compose.external-postgres.yaml
VELVET_DATABASE_DSN='host=db.example.org port=5432 user=velvet dbname=velvet sslmode=verify-full'
```

The overlay removes the bundled service and its volume declaration. Existing data stays in
place. The isolated offline bundle uses its own database. When running the binary directly,
set `VELVET_DATABASE_DSN` and supply the password through `PGPASSWORD`.

Velvet runs every connection it opens, from the server and from its commands, with PostgreSQL's JIT off:
it sends `jit=off` as a connection startup parameter, which takes precedence over the server's
configuration, `ALTER SYSTEM`, `ALTER ROLE`/`ALTER DATABASE` settings and the DSN's own `options`.
You don't need to change anything on the server, and Velvet's sessions keep JIT off even when
other databases on it use JIT. There is no setting to turn it back on: JIT compilation only slowed
Velvet's short indexed queries. A connection pooler in front of PostgreSQL must accept the `jit`
startup parameter and pass it to the server. If it drops the parameter instead, Velvet's sessions
fall back to the server's default.

If your PostgreSQL runs in a container, give it 1 GB of shared memory: `shm_size: "1gb"` in Compose, or
`--shm-size=1g` with `docker run`. With Docker's default, some searches can fail. The bundled PostgreSQL
already has this setting.

If you log slow statements (`log_min_duration_statement` or `auto_explain`), PostgreSQL also writes
their values by default. These can name what a person searched for, blocked or watched. Set
`log_parameter_max_length = 0`, and `auto_explain.log_parameter_max_length = 0` where you use that
module. The bundled PostgreSQL already has the first setting.

`VELVET_BOOTSTRAP_DEVICE_TOKEN` optionally enables a temporary device credential. It must contain
at least 32 characters, must be supplied through an
operator-owned secret mechanism, and is compared through a one-way digest in constant time. OIDC
verification is enabled by setting both `VELVET_OIDC_ISSUER` and `VELVET_OIDC_CLIENT_ID`; Velvet
uses issuer discovery and the issuer's JWKS to verify audience, signature, issuer, and expiry. Velvet
accepts only JWT access tokens as bearer credentials, never ID tokens. RFC 9068 access tokens typed
`at+jwt` or `application/at+jwt` (case-insensitive) are preferred. Untyped or `JWT`-typed tokens
are treated as access tokens when they carry an OAuth `scope` or `scp` claim, which ID tokens never
define (Keycloak, Authentik, Entra ID and Okta access tokens all do). A token with neither an
`at+jwt` type nor a scope is rejected if it carries an ID-token claim: `nonce`, `at_hash`, `c_hash`,
or a payload `typ` of `ID`. An `azp` claim, when present, must equal the configured client ID.
Authentik access tokens repeat the sign-in `nonce`; they are accepted because they carry `scope`.
Velvet reads roles from the `roles` claim (or Keycloak's `realm_access.roles`); the Authentik
provider must emit `admin` or `user` there through a scope mapping on a scope the client requests.
Issuer URLs must use HTTPS outside loopback-only local development.
`VELVET_OIDC_ADDITIONAL_CLIENTS` adds issuer and client ID pairs for native apps with their own OIDC
clients (a JSON array of `{ "issuer": "https://auth.example.com/...", "client_id": "..." }`, at most 16).
Each pair is verified on its own, and every pair must share the primary subject namespace. On providers
that give each application its own issuer, set that application's issuer. `GET /api/v1/system/info`
lists every pair (no secrets) in `authentication.oidcClients`, so each app discovers its own issuer.
When a bearer token is rejected, Core logs its unverified `iss` and `aud` at debug level (at most once
every ten seconds, never the token), which shows which issuer or client an app signed in with. A
rejection can also be an expired or badly signed token, and during a burst only the first one is logged.
The token's comma-separated `VELVET_BOOTSTRAP_DEVICE_TOKEN_SCOPES` may contain `catalog:read`,
`catalog:write`, and `server:admin`; an omitted scope list is read-only. `server:admin` is intended
only for an operator-controlled, auth-disabled local appliance gateway during initial setup. Never
expose that credential to a browser or reuse it for a normal OIDC deployment. Media players get
account-bound credentials instead (see "Media player credentials" below). Capability discovery
reports each verifier's configured state truthfully.

`VELVET_PROTOCOL_SERVICE_TOKEN` is a separate, optional server-to-server credential for bundled
protocol adapters such as Jellyfin/Emby. It must contain at least 32 characters and grants only
`catalog:read` plus `media:download`; it is never exposed to protocol clients. Keep it distinct from
the bootstrap device token and configure the same secret only in the protocol adapter process.

### Media player credentials

Jellyfin/Emby players and DeoVR sign in with a username and a 12-character code that the signed-in
account creates under Settings → Devices (`createDeviceCredential`). Core owns them:

- **Configuration.** Set `VELVET_DEVICE_CREDENTIAL_KEY` to a base64-encoded 32-byte key
  (`openssl rand -base64 32`) on Core, and the same `VELVET_PROTOCOL_SERVICE_TOKEN` on Core and the
  Web gateway.
  Without the key the credential operations answer `503 device_credentials_unavailable` and no
  credential is accepted. Demo mode rejects the key. `VELVET_DEVICE_OWNER_REVALIDATE_DAYS` (1 to
  365, default 30) is how long credentials keep working after their owner's last request to Core
  with an OIDC token, that is the last time the owner used Velvet Web or a native app.
- **Storage.** `user_device_credentials` keeps, per credential, an
  HMAC-SHA256 digest of the username and code under the key, the owner's identity sealed with
  AES-256-GCM under a key derived from the code, the owner's account id (the principal identity
  digest), device name, purpose, creation, last use, expiry, owner last seen and revocation. Neither
  the code nor the owner's subject can be read from the database, and the digest gives nothing to
  guess against offline without the key. Installation backups include the table; a restore keeps
  devices paired only if the same key is configured. Changing the key invalidates every credential.
- **Limits.** `general` credentials work with every player adapter, last 180 days by default (at
  most 365) and an account holds at most 20; `deovr` credentials work only with the DeoVR and HereSphere adapters,
  last at most 30 days and an account holds at most 3. Creation is limited to 30 an hour per
  principal. Only an OIDC user may list, create or revoke credentials; a device gets 403.
- **Use.** The gateway adapters present a player's credential to Core on the player's behalf:
  authenticated as the protocol service, they add `Velvet-Device-Credential` (base64 of
  `username:code`), `Velvet-Device-Protocol` and `Velvet-Device-Source` (the player's address). Core
  accepts these headers from no other identity, so a credential never authenticates a direct
  request. Core then acts as the owner (`user_device` principal: the owner's user data, playback
  sessions and client policy, user role only, catalog reads only: never administration, catalog
  writes or extension calls, and original downloads only while the owner's effective client policy
  allows downloads and original media; never offline grants), checking on every request that the credential is
  not revoked or expired and that its owner was seen within the revalidation window. An owner who
  makes a request without a `user` or `admin` role (disabled at the identity provider) loses every
  credential. Last use is recorded at most once a minute.
- **Retired credentials.** When a user pairs a replacement, the account's revoked and expired
  credential rows are purged, but their digests stay in `user_device_credential_retirements` until
  each credential's own expiry plus 30 days, so a replaced player that keeps retrying is still
  "known but unusable" and never spends a guessing budget.
- **Guessing.** Players always get one generic refusal from the gateway. Core tells the protocol
  service more, so that only real guesses are counted: a wrong guess is `401
  authentication_required`; a credential that exists but cannot be used now (revoked, expired,
  owner not seen within the window, another protocol's) is `401 device_credential_unusable` and is
  never a guess; a credential store outage or a missing key is `503 device_credentials_unavailable`,
  never a guess either. Wrong guesses are budgeted per source (20 per 15 minutes), per username and
  source (10) and per username across at least five sources (50); an exhausted source answers 429
  `device_credential_throttled`, and a username under a distributed guess refuses only wrong
  guesses, never the valid credential, so a revoked player retrying behind a household's address
  cannot lock out the other players there. The source is the player address the gateway derives
  like the PIN limiter (socket address, IPv4-mapped folded to IPv4, IPv6 as its /64,
  `X-Forwarded-For` read only from the reverse proxy with `VELVET_WEB_BEHIND_PROXY`, which is safe
  only when Web's port is reachable only by the proxy, or from peers in
  `VELVET_WEB_TRUSTED_PROXIES`, and, with `VELVET_WEB_PROXY_SECRET_FILE` set, only on requests
  carrying the proxy's hop value); Core accepts it only
  from the protocol service. Each exhausted budget is audited once per window as
  `device_credential.authenticate` / `failure_burst` with an opaque key; creation and revocation are
  audited with the credential id. Codes are never stored, logged or audited.
- **Paired players.** A player can also be paired instead of
  typing a username and code made in Settings: with a one-time **pairing code** the signed-in user
  makes under Settings → Devices → *Pair a device* (`createDevicePairingCode`; 12 characters
  grouped in fours, redeemable once within 15 minutes, at most five unused per account), or by
  **QuickConnect**: the player starts a pairing and shows six digits for 10 minutes, the signed-in
  user enters them under *Approve a TV code* (`approveQuickConnect`), and the player redeems the
  approved pairing with its polling secret. Either way the player receives a random 32-byte token
  once; `user_device_credentials` keeps only its keyed digest and the owner sealed under a key the
  token derives (`secret_kind` `token`, with the client and device names the player sent).
  `device_pairings` holds each pairing until it is redeemed or lapses (keyed digests of the code
  and secret, the owner sealed under a key derived from the server key and the pairing id, the
  account id), and is purged a day after expiry. A paired token stops working after 90 days
  without use, when it or its account is revoked, and while its owner has not signed in within
  `VELVET_DEVICE_OWNER_REVALIDATE_DAYS`; it counts towards the account's 20 general credentials.
  Wrong pairing codes spend the same per-source budgets as wrong guesses. Approvals are limited to
  10 per 15 minutes per user and 30 per client address (the gateway budgets browsers' addresses
  itself; Core does for direct callers); starting QuickConnect is limited to 10 per 15 minutes per
  player address and 1,000 live pairings. *Sign out everywhere* (`revokeAllDeviceCredentials`)
  revokes every player of the signed-in account. Every account-wide revocation (sign out
  everywhere, an administrator cutting off the account, an owner seen without a `user` or `admin`
  role, an identity-provider logout) also ends the account's unredeemed pairing codes and approved
  QuickConnect pairings in the same transaction, and pairing approval and redemption take the same
  per-account lock, so no pairing made before a revocation can mint a credential after it. Making
  codes, approving, redeeming, revoking and a credential refused for owner revalidation (once per
  credential per hour) are audited (`device_pairing.create|approve|redeem`,
  `device_credential.revoke|revoke_all|admin_revoke`, `device_credential.revalidate`); an owner
  signing in without a `user` or `admin` role is audited as `device_credential.revalidate` /
  `owner_disabled`. Codes, secrets and tokens are never stored,
  logged or audited. Protocol hosts (the Jellyfin protocol plugin, a later release) call Core's
  token lookup and pairing functions; no public route accepts a token yet.
- **Administration.** Administration → Media players lists every account's players
  (`listAllDeviceCredentials`) and removes one (`adminRevokeDeviceCredential`), audited with the
  credential and account ids; Settings → Devices shows only the viewer's own.
- **Cutting off an account.** An administrator revokes every credential of an account with
  `revokeAccountDeviceCredentials` (`POST /api/v1/admin/device-credentials/revoke`, `{accountId}`,
  the account's `EffectiveClientPolicy.accountId`); administrators only, audited as
  `device_credential.revoke_account` with the account id and count.
- **Revocation on identity-provider logout.** With `VELVET_REVOKE_DEVICE_TOKENS_ON_LOGOUT=true` on
  the Web gateway, a back-channel logout that names a user (`sub`) is relayed, as received, to
  `revokeDeviceCredentialsOnLogout` (`POST /api/v1/device-credentials/logout-revocations`,
  `{logoutToken}`, protocol service token only), so a user disabled at the identity provider loses
  their players at once instead of after the revalidation window. The gateway cannot name an
  account: Core verifies the token itself against the provider and signing keys it already uses
  for access tokens (`VELVET_OIDC_ISSUER`): signature, issuer, audience, an `iat` no older than ten
  minutes (one minute of skew), an unexpired `exp` if present, the back-channel logout event, a
  `sub`, a `jti`, and no `nonce`; it derives the account from the verified issuer and subject, and
  accepts each `jti` once (`oidc_logout_token_ids`, kept until the token is too old to be accepted).
  The `jti` claim and the revocation are one database transaction: both commit or neither does, so
  a failure leaves no claim and the provider's retry works, while a replay of a committed logout
  answers `409 logout_token_replayed` and touches nothing (players paired since stay). A stolen
  protocol service token therefore revokes
  nothing without a fresh logout token signed by the provider for that account. Logout tokens are
  addressed to the Web client: set `VELVET_OIDC_LOGOUT_CLIENT_ID` to the Web client's OIDC client id
  when it differs from `VELVET_OIDC_CLIENT_ID` (the audience Core accepts in access tokens). The
  provider must sign logout tokens with a key published in its JWKS (an asymmetric algorithm; Core
  holds no client secret, so HS256 logout tokens are refused and the gateway answers the provider
  `400`). Without OIDC or `VELVET_DEVICE_CREDENTIAL_KEY` the operation answers `503`. With the
  setting off the gateway never calls it.
- **Downloads.** Core lets a player download an original only while the owner's client policy
  allows downloads and original media. The Web Jellyfin adapter answers `403` to a player's
  download request even with `JELLYFIN_ENABLE_DOWNLOADS=true`.
- **Device class.** Player calls carry `Velvet-Device-Class: protocol`, so a `protocol` device-class
  rule in the client policy applies to them.

OIDC access tokens must expose a direct `user` or `admin` value in either the `roles` claim or the
Keycloak-compatible `realm_access.roles` claim. Other role values are ignored. Velvet does not yet
model VR entitlements, library-group mapping, or additional human roles.

`/api/v1/health` runs independent database, catalog, scanner, and media-runtime probes and reports
accelerators, and optional adapters. Stash and outbound metadata are disabled optional components
and never participate in `/readyz`. `/api/v1/audit/events` exposes bounded immutable redacted
administrative attempts and terminal results to admins only. `VELVET_AUDIT_RETENTION_DAYS` defaults to
`90`; set it to `0` to retain audit events indefinitely. Anonymous authentication-denial audit writes are
sampled per direct client address; Velvet does not trust forwarded-address headers by default.

### VR playback

VR playback goes through the DeoVR or HereSphere app. Both adapters are off in the standard stack:
set `VR_ENABLED=true` and `VELVET_SERVER_CATALOG_TOKEN` on Web (for example in a Compose override),
then sign in with a `deovr` or `general` media player credential (above): DeoVR at `/deovr`,
HereSphere at `/heresphere`. Velvet Web has no in-browser VR player.

### Gateway request budgets

The Web gateway limits the API requests it forwards for browsers and native apps, per minute:

| Class | Requests | Per client | Per address |
|---|---|---|---|
| Browse | catalog, account, settings and admin requests | 300 | 600 |
| Media | thumbnails, stills, clip thumbnails and image originals | 1,200 | 2,400 |
| Playback | client policy, library list, playback sessions and segments, resume points, history, and Web's `/api/config` and `/api/plugins` | 300 | 600 |

A client is one credential: a native app's or player's `Authorization` header, or a signed-in
browser session. Anonymous requests from one address share one client budget. Several devices
behind one address (a home network, an office, a proxy Web does not trust) each get their own
client budget, and the per-address ceiling still stops an address that rotates credentials. Web
does not verify the credential; Velvet Server does. Once an address reaches its ceiling, its
requests are refused without being charged to any client. A spent budget answers
`429 {"error":{"code":"rate_limited"}}` with `Retry-After` in seconds; `RateLimit` headers describe
the client's own budget.
Personalization PIN checks and QuickConnect approvals also have their own budgets (below, and in
[Media player credentials](#media-player-credentials)).

The address is the client's own only when Web trusts the proxy in front of it (see
`deploy/compose/README.md`). If the proxy is not trusted, everyone shares the proxy's address and
its ceiling. A native app's sign-in sends about 40 API requests and 150 or more thumbnails in its
first few seconds.

Every 429 from Velvet Server also carries `Retry-After`.

### Personalization PIN

`VELVET_PERSONALIZATION_PIN` optionally sets one deployment-wide PIN that clients ask for before they
switch personalization back on, so a casual viewer on a shared screen cannot reveal viewing history with
one tap. `VELVET_PERSONALIZATION_PIN_FILE` names a file holding it instead; prefer the file (a mounted
container secret: `deploy/compose/personalization-pin.example.yaml`). The server removes
`VELVET_PERSONALIZATION_PIN` from its own environment as soon as it is read, so FFmpeg, ffprobe and
plugins never inherit it, but the file never enters the environment at all. Set only one of the two:
both set, an empty file, a relative path, or a PIN that is not 1-64 printable characters fails startup
without repeating the value. Surrounding whitespace, such as a trailing newline, is not part of the PIN.
The server keeps only an HMAC-SHA-256 digest under a random per-process key, MACs every candidate padded
to one fixed length, and compares digests in constant time.

`GET /api/v1/account/personalization-pin` reports whether a PIN is required, and
`POST /api/v1/account/personalization-pin/verify` checks one. Both need a signed-in reader and are never
cached. Without a configured PIN, verify answers `409 personalization_pin_not_configured` and clients skip
the prompt. Incorrect PINs are budgeted per principal (10 per 15 minutes; the main control) and per direct
client address (30 per 15 minutes). A spent budget answers `429 personalization_pin_rate_limited` with
`Retry-After`, logs `personalization PIN verification locked out` and records a `locked_out` audit event
once per budget and window. Neither the log nor the audit event carries the PIN or the address.

Behind the Web gateway every browser reaches the server from the gateway's address, so a few signed-in
people spending their own budgets would empty that one address budget for everyone. Name the gateway in
`VELVET_WEB_GATEWAY_PEERS` (IP addresses, CIDR prefixes or DNS names such as the Compose service
`velvet-web`, which the compose stack in `deploy/compose` sets by default; names are re-resolved every 30
seconds). Requests from it are then not charged to the server's address budget; the gateway limits verify
attempts per client address (30 per 15 minutes) for browsers and for native clients it proxies. Only the
direct TCP peer is compared by the server, and forwarded-address headers are never trusted there. The
gateway keys its budget on its own direct peer too, never on hop-count `trust proxy`; it reads
`X-Forwarded-For` only when Web trusts that peer: `VELVET_WEB_BEHIND_PROXY=true` (every direct peer is
then the reverse proxy, so Web's port must be reachable only by the proxy) or Web's `VELVET_WEB_TRUSTED_PROXIES` (listed addresses; with behind-proxy, a CDN's
egress ranges). With `VELVET_WEB_PROXY_SECRET_FILE`, the proxy must also prove each hop with a
shared value in one request header, which Web strips before forwarding; requests without it are keyed on
the direct peer. All are unset by default; see `deploy/compose/README.md`. Native API paths in a non-canonical
spelling (an encoded unreserved character or separator, a dot or empty segment) are refused before any
budget is checked. Native clients that reach the server directly keep the server's per-address cap.

When a PIN is configured, each browser shows personalization on only once it has been unlocked there with
the PIN: a synced, restored or imported "on" (another device switching it on, or Settings → "Use server
version") leaves a browser that was not unlocked showing off, while the account's document keeps the other
device's value. Switching off, on any device, syncs everywhere and locks every browser again. A browser
that has not yet learned whether a PIN is required treats it as required, so a new browser, or one whose
site data was cleared, shows personalization off until the PIN is entered there once, even when the
account has it on. Without a PIN, sync wins as before. The unlock and the last PIN status are kept per
account in the browser's local storage.

With authentication disabled (the private appliance profile), every browser uses the gateway's single
service credential, so all browsers share one principal budget: ten incorrect PINs from any browser lock
the prompt for every browser for up to 15 minutes. The gateway's per-browser limit still applies first.

The PIN is a client deterrent, not an access boundary: the server checks it nowhere else, and a signed-in
person can still read their own history and preferences through the API without it.

### Performance journeys and startup diagnostics

Clients report numbers-only journey timings to `POST /api/v1/performance/journey-timings`
(`recordJourneyTimings`). Any catalog reader, including a `catalog:read` device token, may send up to
50 samples per request and 60 requests per minute per principal. Each stored sample contains only the
journey name, platform, build label, client duration, optional server duration, and a minute-precision
receipt time; no identity, scene, path, address, or user-agent value is stored. Administrators read
nearest-rank p50/p75/p95 per journey and platform from
`GET /api/v1/performance/journey-timings/summary?window=24h|7d|30d`; groups with fewer than five
samples report only their count. `VELVET_PERFORMANCE_JOURNEYS` is `on` by default; `off` returns
`404 performance_journeys_disabled` from both operations. `VELVET_PERFORMANCE_RETENTION_DAYS`
defaults to `30` (1-365); samples are pruned daily.

The playback pipeline records server-side play-to-first-frame stages in memory: session creation,
pipeline start (encoder or remuxer start, completed-package reuse, or joining an in-flight package),
first published segment, and first segment served. When the first segment is served it logs one
`playback startup` line containing the opaque session handle, the pipeline mode, and four stage
durations in milliseconds. `GET /api/v1/performance/playback-startup` (administrators only) aggregates
the latest 200 starts since the process started; nothing is persisted.

`VELVET_PPROF=on` mounts Go's `net/http/pprof` handlers under `/api/v1/admin/debug/pprof/` for
administrators only (`admin` role or a `server:admin` device token); the default `off` returns `404`.
The handlers are audited like other administrative routes, send `Cache-Control: no-store`, and omit
`cmdline`. They are an operator diagnostic, not part of the versioned API contract. Capture with an
admin bearer token, then inspect locally, for example
`curl -H "Authorization: Bearer $TOKEN" -o heap.pprof https://velvet.example/api/v1/admin/debug/pprof/heap`
and `go tool pprof -http=: heap.pprof`. The server's 30-second write timeout rejects `profile` and
`trace` requests at or above 30 seconds, so pass an explicit shorter window such as `?seconds=20`
(and keep it below any reverse-proxy timeout). Turn pprof off again after diagnosis.

Metadata provider API keys saved in Velvet are encrypted with `VELVET_METADATA_CREDENTIAL_KEY`; a
provider can instead reference an environment variable whose name begins with `VELVET_METADATA_`.
The API never returns key values. Creating a
provider never enables outbound traffic. An administrator must explicitly enable outbound access,
and must separately opt into draft or fingerprint transfer. Runs enforce the configured HTTPS
endpoint, field allowlist, timeout, retry count, and decompressed result-size limit; redirects are
not followed. Provider-downloaded performer galleries require both the per-provider automatic
gallery option and the instance-wide `VELVET_METADATA_IMAGE_IMPORTS=true` gate. The instance gate
defaults off; imported images remain under `/data/velvet/images/performers/gallery`.

The supplied image ships BtbN FFmpeg-Builds' static GPL build of upstream FFmpeg 8.1
(`release/8.1`, unpatched, GPL-3.0-or-later, no nonfree parts), downloaded and pinned per
architecture by SHA-256 as recorded in `internal/buildinfo/ffmpeg.lock.json`; FFmpeg is not compiled
in the image, and no distribution FFmpeg package is installed. It links only glibc and libgcc.

The media and runtime layers come from velvet-base
([Velvet-Project/velvet-base](https://github.com/Velvet-Project/velvet-base),
`ghcr.io/velvet-project/velvet-base`), built and published from its own repository with dated tags.
`apps/server/Dockerfile` starts from it pinned by tag and index digest, so a server build only adds
the server's static binaries and license texts. The server build fails unless the base's
`/usr/share/velvet/ffmpeg.lock.json` carries the same pins as `internal/buildinfo/ffmpeg.lock.json`
(its Stash parity records aside), so a base bump cannot change FFmpeg without the matching lock
change here; the image then ships the server's lock. Everything below this paragraph describes what
the base holds, unless it names the server.

The image is distroless: its base is `gcr.io/distroless/cc-debian13`, pinned by digest (Debian 13's
glibc, libgcc, libstdc++, OpenSSL, CA certificates and time zones, and the `nonroot` user 65532 that
owns `/data`), and it has no shell, package manager or coreutils. Onto it the build copies the GPU
runtimes the packaged FFmpeg opens when a device is present. Debian trixie's `mesa-va-drivers` (AMD
and other Mesa VAAPI devices) comes on every architecture. On amd64 Intel's media stack comes too,
built from pinned upstream source in the base's build rather than taken from Debian
(velvet-base's `docs/intel-media-stack.md`): the iHD VAAPI driver 26.3.5 in its free-kernel build, gmmlib, libva and
the VPL GPU runtime for QSV (Intel Tiger Lake and newer; Broadwell to Ice Lake use VAAPI through iHD;
Intel GPUs older than Broadwell would need `i965-va-driver`, which is not installed, and use
software). It installs under `/opt/velvet-media`. Mesa and the Intel stack are copied with every
Debian package of their shared-library closure the base lacks (LLVM, libdrm and the rest), whole
but for documentation, so data files such as libdrm's `amdgpu.ids` come too; `nice` and `ionice` are
copied alone for low-priority background FFmpeg jobs. Every copied package and its version is recorded in
`/usr/share/velvet/runtime-packages.txt`, so an image can be traced to the GPU userspace it ships;
each one's copyright notice is installed at `/usr/share/doc/<package>/copyright` and its dpkg record
in `/var/lib/dpkg/status.d/`, beside the base's own, so image scanners see it.
velvet-base's `scripts/runtime-rootfs.sh` does the copying, and its build checks the result from a
Debian stage that holds the base's root filesystem: it runs the base's own dynamic linker in a chroot
on every ELF file in it and fails on any library or symbol version it cannot find, fails if a shell,
apt or dpkg is present, and runs the FFmpeg contract checks (the lock's version, no nonfree parts,
every codec, filter and hardware path Velvet uses, an H.264 encode read back) on the base's FFmpeg as
its user. The server build checks its own root filesystem again the same way
(`scripts/check-rootfs.sh`: every ELF file, the Velvet binaries included, through the base's linker
cache; no shell, apt or dpkg; every recorded package with its notice), and runs the base's FFmpeg as
the image's user. Each image copies its check stage's output
(`/usr/share/velvet/runtime-closure.txt`, the list of files checked), so no build skips the checks.

Security fixes reach the two halves differently. Each velvet-base publish (weekly, and whenever its
inputs change) upgrades the copied GPU packages to Debian's current versions (recorded in
`runtime-packages.txt`, so two builds can be compared); the distroless packages (glibc, OpenSSL, the
CA bundle, tzdata) change only when velvet-base bumps its pinned `gcr.io/distroless/cc-debian13`
digest, and its linker check fails if a copied library needs a newer glibc than that has. The server
picks either up only by moving its pinned velvet-base digest (in `apps/server/Dockerfile` and
`scripts/deps/third-party-images.txt` together), so every release bumps it to the latest base.

With no shell, `docker exec <container> sh` does not work. Run the image's binaries directly
(`docker exec <container> /velvet-server healthcheck http://127.0.0.1:8080/readyz`, or
`/opt/velvet-media/bin/ffprobe`), copy files out with `docker cp`, or debug from a separate container
that joins the server's namespaces (`docker run --rm -it --pid container:<container>
--network container:<container> debian:trixie-slim`).

To ask an image or a running container which build it is, run `velvet-server version`
(`docker run --rm <image> version`, or `docker exec <container> /velvet-server version`). It prints
one JSON object (`version`, `commit`, `builtAt`, `packageType`, `goVersion`, `os`, `arch`) and exits
0 without reading configuration, opening storage or listening on a port. The binary's commands are:

| Command | What it does |
| --- | --- |
| `velvet-server` (no arguments) | Starts the server; this is the image's entrypoint. |
| `velvet-server version` | Prints build metadata as JSON. |
| `velvet-server healthcheck <readiness-url>` | Exits 0 when the readiness URL returns 200. |
| `velvet-server backup create\|list\|plan\|apply ...` | Installation backup and restore (see below). |
| `velvet-server extension-worker ...` | Internal: the sandboxed extension runner the server starts itself. |
| `velvet-server help` | Prints usage. |

Any other argument prints usage to stderr and exits 2; it never starts a server.

VAAPI picks each render node's own driver (no fixed `LIBVA_DRIVER_NAME`) from one directory,
`LIBVA_DRIVERS_PATH=/opt/velvet-media/dri`: the built iHD driver and links to Mesa's. NVIDIA's
libraries come from the host's driver through the NVIDIA container toolkit, which adds them to the
image's linker configuration (`/etc/ld.so.conf.d`); see velvet-base's `docs/intel-media-stack.md` for why the
distroless base does not get in its way. `scripts/media/hw-smoke.sh` checks VAAPI and QSV decodes of
an image on a GPU host without a shell in it.
Hardware video is vendor-neutral: NVIDIA (CUDA/NVENC), Intel and AMD on Linux (VAAPI),
Intel Quick Sync, Apple VideoToolbox, AMD on Windows (D3D11VA decode, AMF encode) and ARM
(v4l2m2m). One backend graph table (`internal/hwgraph`) builds every operation's FFmpeg graph per
backend: preview segments, sprite tiles, cover frames, stereo eye crops, the seek video, pHash
frame grabs and playback transcodes. Where a backend has a GPU scaler in the FFmpeg build
(`scale_cuda`/`scale_npp`, `scale_vaapi`, `vpp_qsv`/`scale_qsv`, `scale_vt`) frames stay on the
GPU until they are small; otherwise the GPU decodes and the CPU scales, and the administrator's
device page says why. Small generated assets encode on the CPU with libx264 or MJPEG, the same
recipe on every backend; playback encodes on the device's H.264 encoder. libx264 remains the
software fallback. AV1 sources decode in software with dav1d. The exact command of every backend
and operation is pinned in `internal/generatedassets/testdata/gpu_graph_table.golden`.

Before a graph is used on a device it runs once on a one-frame synthetic clip; the result is kept
per FFmpeg build, device and operation in memory, and a failed probe disables only that graph on
that device (retried after an hour).

Each GPU's playback graphs are also probed for HEVC: two seconds of 8192x4096, then 4096x2160,
must encode at real time or faster. A client that plays HEVC gets HEVC conversions up to the
largest size that passed; with none, conversions stay H.264. Software conversions are always H.264.
Some drivers refuse a hardware encoder with FFmpeg's default settings but accept it in another
mode. For example, on an Intel Raptor Lake iGPU `h264_qsv` refuses to open with the defaults and
opens with `-low_power 1`. Velvet does not hard-code a mode. The playback probe tries the
encoder's modes in a fixed order and stops at the first one that passes:

| Backend | Modes, in the order tried |
| --- | --- |
| QSV (`h264_qsv`) | `default`, `low_power_on` (`-low_power 1`), `low_power_off` (`-low_power 0`) |
| VAAPI (`h264_vaapi`) | `default`, `low_power_on` (`-low_power 1`, the driver's low-power entrypoint) |
| NVENC, AMF, VideoToolbox, v4l2m2m | `default` only |

Each mode is tried with the rate control live playback uses: the target bitrate, capped at that
rate with a two-second buffer. A mode that works only with a different rate control is therefore
not used, and Velvet never changes output quality to make an encoder open. Only failures that a mode
can cause move the probe on to the next mode: the encoder refused to open (`encoder_open_failed`),
the run failed, or its output was wrong. A timeout, a busy device or a missing probe clip ends the
probe. Each mode gets the time limits of one probe, so the probe runs at most once per listed mode.
The mode that passed is part of the probe result, kept with it per FFmpeg build (including its
runtime identity) and device, so a new build or driver probes again. Live playback and packaged
renditions on that device both encode in that mode. A packaged rendition keeps its own rate control
(a target bitrate only) and still runs its per-file check in that mode before it uses the GPU, so a
mode that refuses that rate control falls back to software. When no mode passes, the device's
playback graph is disabled as for any failed probe. The device page then shows each mode tried and
the reason it failed (`encodeModeFailures`); after a pass it shows the chosen mode (`encodeMode`).
The server logs one line per device and operation with the chosen mode, or with every mode's
failure.
The stall breaker is keyed per device (a stable `pci:` or `nvidia:GPU-` key where one is readable,
else a render node, `cuda:N`, `d3d11va:N`, `videotoolbox`, `v4l2m2m`), so a wedged GPU never pauses
another one.
Every hardware decode uses one FFmpeg decode thread, and an Intel GPU decodes one beyond-UHD HEVC
source at a time (playback first); a GPU decode that prints a reset error such as `Failed to sync
surface` counts as a stall, while a failed picture (VA status 23) is only redone in software and
never counts. See `docs/operations/background-admission.md`.
`VELVET_HARDWARE_DEVICES` lists the devices the server may use (empty: all sensed) and
`VELVET_BACKGROUND_HARDWARE_DEVICE` pins background decodes to one of them, or to `software`;
playback prefers the strongest healthy encoder (NVIDIA, AMF, QSV, VAAPI, VideoToolbox, v4l2m2m).
Stable forms survive renumbering: `vaapi:pci:0000:00:02.0`, `nvidia:GPU-<uuid>` (see `nvidia-smi -L`).
A `pci:` key comes from the host's sysfs entry for the render node, so map each node into the
container under its host name (not `renderD129` as `renderD128`). A `GPU-` selector needs every
NVIDIA GPU visible to the container in default order. Otherwise use the runtime selector.
Name a background pin in the same selector form as its `VELVET_HARDWARE_DEVICES` entry: startup
reads no hardware to match a render node to a `pci:` key.

The server senses GPUs again every 5 minutes and probes a new one without a restart. A GPU it
sensed before and no longer finds is listed as lost on the admin Media devices page; **Re-probe
GPUs** there re-runs every probe (a GPU busy with playback is re-probed once idle) and clears the
lost list.

Upgrade and rollback: the first start writes GPU outage clocks and quarantine rows under stable
keys. An older binary cannot match them, so after a rollback those outage clocks stay until they
are cleared or expire. Remembered encoder overshoot restarts once (its key is now v2).
Background work (previews, sprites, stereo previews, seek videos) uses a device's GPU only
where it is faster there: the first job of each source class (codec, bit depth, size) on a device
times the operation's own graph on its source, on the GPU and in software (three alternated rounds,
fastest of each), and the GPU is used only when it takes under 90% of software's time; a tie runs
on the CPU. The measurement is kept in memory per FFmpeg build, device, operation and source class,
taken again after 24 hours, a new build or a new device, and shown on the device page. Without a
qualifying measurement, the job uses the CPU. A failed or stalled GPU waits an hour for another
attempt. When the 90-second comparison budget expires without a GPU failure, a later job can
retry after five minutes. Canceling a job cancels its measurement without a retry delay.

For sources above 4096 × 2304 pixels in total, the preview benchmark samples two short cuts
near the start to limit cold reads. The actual preview keeps its full set of cuts and durations.
`VELVET_BACKGROUND_HARDWARE_DEVICE` restricts background work to one device, which must still pass
the rule, or to `software`, which plans no GPU; thumbnails and packaged renditions obey it and
`VELVET_HARDWARE_DEVICES` too. Fingerprints never decode on a GPU: every pHash frame
grab is software, so pHash values are Stash's on every backend. A real decode that stalls sends that
device's work of that operation to the CPU for an hour, past the breaker's cooldown. A graph probe's
own preparation (the probe clip, a pHash reference frame) never trips a
device's stall breaker; only its hardware run producing nothing does. A paused background queue
never holds what a person asks for: "Generate selected" moves an output that is already queued to
the front, and starting playback creates or promotes the played rendition's preview, scrubber
frames and timing, and missing cover (two at a time, at most 16 in flight); those playback jobs
still wait while memory, I/O or CPU pressure defers background work. An AMF encode on a D3D11
adapter other than the default (`amf:1` and up in `VELVET_HARDWARE_DEVICES`) has not been proven on
a second AMD adapter, so playback and packaged renditions encode in software there; that adapter
still decodes background work.
Every device, its health and its graph per operation are listed at
`/api/v1/system/media-devices` and on the Web admin Processing page. `scripts/gpu-smoke.sh` runs
every operation on every device of a host and reports per-backend timing.

The Intel media driver loaded at runtime is iHD 26.3.5, built from source in velvet-base's
free-kernel configuration (velvet-base's `docs/intel-media-stack.md`).
The build enables the redistributable GPL-compatible profile and rejects nonfree configuration.
Generated thumbnails, scene/gallery covers, image thumbnails, and marker frames are written under
`/data/generated`. Operators may tune the bounded
whole-job deadline (maximum four minutes) with `VELVET_GENERATED_ASSET_TIMEOUT`; `VELVET_FFMPEG_PATH` and
`VELVET_GENERATED_ASSET_DIR` must be configured together with a positive timeout in custom images.
Full cached renditions use the separate `VELVET_GENERATED_TRANSCODE_TIMEOUT` deadline (six hours by
default, maximum twenty-four hours) and renew their durable worker lease while FFmpeg is active.
Generated-asset API responses expose checksums and lifecycle state, never the internal storage key
or a media source path. Administrators can inspect the Packaged → Visible → Usable → Healthy →
Eligible capability graph at `/api/v1/system/media-capabilities`; a single thumbnail intentionally
uses the software executor unless a later operation-specific planner proves and selects hardware,
and all executor failures remain in the asset's attempt history before safe software fallback.
An expired worker lease is retried automatically up to the job's bounded attempt limit. A deterministic
FFmpeg failure does not spin in an automatic retry loop; it remains failed with its attempt evidence
until an administrator explicitly requests regeneration.

## Persistent data and backups

The host `./data` directory is Velvet's only application-owned persistence mount:

```text
/data/
├── generated/  # thumbnails, posters, previews, sprites, and generated renditions
├── backups/    # operator-requested database backups and manifests
├── exports/    # explicit portable catalog exports
├── extensions/ # explicitly installed packages and their isolated owned data
├── instance/   # small instance-owned identity state when required
└── velvet/     # durable Velvet-managed images, clips, and imports
```

The initialization container creates these directories with mode `0750` before Velvet starts.
Temporary archive extraction, FFmpeg staging, and live transcodes use the `/run/velvet` tmpfs and
do not survive restart. Validated generated media is copied into a destination-side partial file,
flushed, and atomically published within `/data/generated`.
PostgreSQL keeps its internal files in the separately managed `velvet-postgres` volume. Velvet's
portable installation backups are written beneath `/data/backups`; native database snapshots may
also be retained there by the operator. General customer media remains read-only under `/media` and
is referenced by checksum rather than copied.

### Moving an SQLite installation

Velvet Core requires PostgreSQL. A server still configured with
`VELVET_DATABASE_DRIVER=sqlite`, or with a DSN that names an SQLite file such as
`/data/instance/velvet.db`, refuses to start and says so; it never touches the file. There is no
in-place conversion. Move the data with the driver-neutral installation backup, on the release you
already run, before upgrading:

1. On the current release, still on SQLite, create an encrypted backup of the default library
   (`velvet-server backup create <library-id> --encrypt`), keeping `VELVET_BACKUP_ENCRYPTION_KEY`
   and `VELVET_METADATA_CREDENTIAL_KEY`.
2. Start that same release against an empty PostgreSQL database (`VELVET_DATABASE_DRIVER=postgres`
   and `VELVET_DATABASE_DSN`), with the same `/data` mount and keys, so it migrates the empty
   database, then stop it.
3. Plan and apply the restore there (`velvet-server backup plan`, then `backup apply` with the
   plan's confirmation), and resolve any reported conflicts before applying.
4. Upgrade to the PostgreSQL-only release. Keep the SQLite file until the restored installation is
   verified.

Take PostgreSQL's own snapshots with `pg_dump` or the provider's backup tooling; the portable
installation backup below works alongside them. After restoring a `pg_dump` snapshot, run `ANALYZE`
on the database before starting Velvet: a dump holds no planner statistics, and pages are slow
without them.

### Velvet-managed media

The complete `/media` mount remains read-only. Imported images, approved clips, and other
non-derivable media written by Velvet live inside the existing application-owned mount at
`/data/velvet`; no additional host mount is required:

```yaml
services:
  velvet-server:
    environment:
      VELVET_WRITABLE_MEDIA_ROOTS: /data/velvet
      VELVET_SOURCE_BROWSE_ROOTS: /media
      VELVET_METADATA_IMAGE_DIR: /data/velvet/images/performers/gallery
```

The startup allowlist is restricted to `/data/velvet`; general library sources beneath `/media`
remain read-only. The optional admin folder picker lists directories only beneath
`VELVET_SOURCE_BROWSE_ROOTS`; it cannot browse the rest of the host filesystem. A library source
still requires explicit writable policy before physical file
operations can mutate it. Rebuildable thumbnails, HLS, previews, transcodes, sprites, and
fingerprints stay under `/data/generated`; backups stay under `/data/backups`.

The generated directory is a rebuildable performance layer: database backups preserve the selected
artwork recipe, asset identity, and canonical target. Generated bytes may be omitted from a backup;
after restore, use the generated-asset or catalog-artwork administration view to regenerate the
preserved assets from enabled library sources. Include `/data/generated` only when avoiding that
post-restore work is worth the additional backup size.

Provider-imported originals are not rebuildable cache entries. They live under `/data/velvet` and
are included only by `backup create --include-managed-media`; use that option whenever provider
images or approved clips are not independently retained at their upstream source.

### Network mounts and media inspection

For a filesystem library, give Velvet an absolute path to readable, seekable files.
Mount network shares on the host first and expose the mount inside the server
container. A read-only media mount is sufficient for playback. This applies to
local disks and to mounted NFS, SMB and CephFS libraries.

On Linux kernel CephFS mounts, Velvet uses bounded read-ahead for local VR and
portrait playback. A resume requests data around the preceding MP4 keyframe.
If the index is unavailable, Velvet requests the beginning of the file. Up to
two read-ahead jobs can run, including at most one speculative job. These hints
use private file descriptors and leave the mount and FFmpeg settings unchanged.

Velvet reads media on network shares (NFS, SMB) as it does local disks, and keeps one share that
stops answering from holding up the rest. A media path lookup counts against the mount it leads to:
the locator is placed by the mount table (`/proc/self/mountinfo` on Linux, `getfsstat` on macOS),
read on every lookup without touching any share, and where it leads through symlinks is worked out
on that mount's lookup slot within the caller's deadline (at most 2 seconds). A library re-pointed
to another share is followed at once. At most four lookups run at once, two per mount; a mount whose
lookup outlived its caller, or that answered with a network error (timed out, I/O error, stale
handle), is skipped until that lookup returns and for three minutes after. Library source paths must
be absolute (or URLs). Velvet never resolves a source path against its working directory, and never
guesses where a relative path saved by an earlier version pointed. A filesystem source whose path is
not an absolute local path (relative, or a URL) is **disabled** at startup, with the reason
`unresolved_locator` shown on the source (`disabledReason`), and one warning names them: like any
disabled source it is not scanned, inspected, played, hashed or used for generated assets, and its
work waits. A generated asset whose only copy is on a disabled source is not attempted: it is
recorded as `source_disabled`, spends no attempt and is not retried, and enabling the source again,
however it was disabled, queues it at once. Resuming is eventually consistent: a sweep at startup and
every five minutes also queues any waiting asset whose file is readable again on an enabled source,
so a resume a race missed happens within minutes; a sweep that reaches its bound runs again a second
later, while it is still queuing something, until nothing is left. An asset whose file has no readable copy at all (a deletion in progress)
waits the same way (`no_readable_copy`), spending no attempt, and is queued again when a copy is back:
at once when a failed deletion restores the file, otherwise by the sweep. A generation waits at most five seconds for a
source someone is changing, then goes back to the queue without spending an attempt. The source cannot be enabled
again until it has an absolute path; enabling it with one also queues again, at once, the
inspections and generated assets of every kind that failed because it could not be read or was
disabled (archive members included). Alternatively, set `VELVET_LEGACY_SOURCE_BASE` to the absolute
directory those paths were relative to (the working directory the earlier server ran in, for
example `/app` in the container image): at startup each relative path Velvet disabled is then made
absolute against it, once, the path kept exactly as written under that directory, enabled again and
its waiting work queued, all in one transaction, each change logged as a warning. A source an
administrator disabled is never converted. A path whose absolute form is already another source's
is left as it is, disabled, with a warning.

A file whose share is not answering is deferred, not failed: its inspection waits 3 minutes,
doubling after each consecutive deferral up to 6 hours, and keeps its attempts. After 10 in a row,
FFprobe timing out on that file counts as the file's again, so a share that only reads slowly cannot
defer a file forever. A graceful shutdown keeps the attempt of the inspection in hand, and so does a
restart after a crash, up to 10 times in a row for one file; a file that keeps the server from
finishing past that fails as `interrupted`, and one left pending with its attempts spent fails at
startup as `attempts_exhausted`. Retrying a failed inspection resets its attempts. If FFprobe is missing, inspections wait for it, one file
per round backing off the same way (a round that finds nothing to inspect is not counted), and
are released as soon as it is back, including by a restart that finds it. `/api/v1/health` then
reports `media_runtime` as `unavailable`, but the server stays `ready`: it still serves its catalog
and playback, and `/readyz` does not depend on FFprobe.

FFprobe itself can still hang where the operating system cannot interrupt it: a process blocked in
uninterruptible kernel I/O on a dead hard-mounted share ignores even `SIGKILL` until the share
answers or is unmounted, and the check that tells a dead share from a broken file runs only after
FFprobe exits. Such a process holds its inspection worker, not the lookup slots. The slot limits
above keep a dead share from taking every lookup; mount network shares `soft` (or with a short
`timeo`/`retrans`) where that suits your data, so the kernel gives up instead.

### Installation backup and restore

The local operator CLI creates a versioned, checksummed backup containing a driver-neutral snapshot
of the complete Core database, the portable catalog used for remap validation, and exact installed
extension packages with their owned data, migration receipts, and the host key that keeps
extension-scoped user pseudonyms stable. Generated bytes are excluded, and so are problem reports
(see [Problem reports](problem-reports.md) for how long deleted reports last in PostgreSQL's own
backups).
`/data/velvet` is included only when explicitly requested:

```bash
velvet-server backup create 00000000-0000-4000-8000-000000000001 --encrypt
velvet-server backup create 00000000-0000-4000-8000-000000000001 --encrypt --include-managed-media
velvet-server backup list 00000000-0000-4000-8000-000000000001
```

Set `VELVET_BACKUP_ENCRYPTION_KEY` to a base64-encoded 32-byte external secret and pass `--encrypt`
to encrypt an archive. The key is never stored in the archive. Keep it in the deployment secret
store; losing it makes encrypted backups unrecoverable.
Use `--encrypt` whenever an installed User Data plugin has records, even when disabled.
Recovery of migrated records also requires the matching `VELVET_USER_DATA_KEY`.
Keep it separately. Read [personal sync and recovery](user-data-privacy.md) before the first upgrade.

Metadata-provider API keys are encrypted with the separate base64-encoded 32-byte
`VELVET_METADATA_CREDENTIAL_KEY`. Keep that key in the deployment secret store and reuse it after
an in-place database restore; changing or losing it makes existing provider credentials unreadable.

Restore is deliberately two-step. The plan verifies the archive and every entry checksum, performs
database and catalog dry runs, and reports database, extension, and managed-media conflicts without
writing anything. Apply accepts only the exact confirmation emitted by that plan, creates a new
pre-restore recovery backup, refuses to overwrite existing different state, and resumes safely when
already-restored bytes match. Restored extensions are installed disabled and awaiting fresh review;
credentials and permission grants are never restored.

A fresh database contains default rows created by migrations. Restore can advance untouched
maintenance cursors and replace the original built-in plugin index URL with its current
official URL. A changed cursor or a customized plugin source still requires review. If a
plan lists conflicts, keep the existing installation intact and try a clean, isolated
database with the same schema before applying the plan.

```bash
velvet-server backup plan <library-id> <backup-id>
velvet-server backup apply <library-id> <restore-id> 'APPLY_RESTORE:<plan-digest>'
```

Stop the serving container before `backup apply`; run the command as a one-shot container with the
same database and `/data` mount. Restore into a new or emptied installation: generated media is not
in a backup, so restored assets are regenerated, and a plan against an installation that still has
those assets ready reports a `generated_assets` conflict. Backup and restore outcomes remain in
the database, including interrupted/failed attempts. The snapshot is a canonical, driver-neutral
contract, preserving stable Core identifiers while allowing explicit source and path remaps, which
is also how an SQLite installation moves to PostgreSQL. Core runs on PostgreSQL only;
`VELVET_DATABASE_DRIVER=sqlite` or `mysql` fails at startup.

After the apply, run `ANALYZE` on the database before starting the server, so a large library is
not slow at first. With the bundled database:

```bash
docker compose exec -T postgres psql -U velvet -d velvet -v ON_ERROR_STOP=1 -c 'ANALYZE'
```

Restored extensions need review before activation. Each extension's owned data stays in its own
directory, outside the Core schema; uninstall can keep it for a later reinstall or delete it.
[Extensions](extensions.md) covers plugin sources, bundled plugins and their automatic upgrades,
manual uploads, and owned-data exports.

## Upgrade and rollback

1. Back up the database and media according to the operator's retention policy.
2. Pull or build the intended immutable image version.
3. Run `docker compose up -d` and wait for the service to report healthy.
4. Verify `/api/v1/system/info` and a representative library operation.

**Media players must pair again** after upgrading to the release with Core media player credentials
(migration `20261112002000`). The Web gateway's Valkey device tokens (`velvet:device-token:*`,
keyed by `VELVET_DEVICE_TOKEN_SECRET`) are not migrated: Core never saw their owners and stores
credentials differently. Set `VELVET_DEVICE_CREDENTIAL_KEY` on Core, then each user creates a new
credential under Settings → Devices and signs the player in again with the new username and code.
The old `/api/device-tokens` gateway routes answer `410 device_tokens_replaced`, and old codes are
refused. The leftover Valkey keys are inert; delete them with
`valkey-cli --scan --pattern 'velvet:device-token:*' | xargs valkey-cli del` when convenient.
`VELVET_DEVICE_TOKEN_SECRET` stays in use only to sign the DeoVR adapter's short-lived media URLs.

**Personalization PIN moves from Web to Velvet Server**. Web no longer reads `STEALTH_PIN`
and no longer serves `POST /api/verify-pin`. Before upgrading, move the value to Velvet Server as
`VELVET_PERSONALIZATION_PIN` (or `VELVET_PERSONALIZATION_PIN_FILE`) and remove `STEALTH_PIN` from Web's
environment; an unmoved PIN simply stops being asked for, and Web logs a startup error naming the
leftover `STEALTH_PIN` (never its value). Verifying now needs a signed-in session and no longer accepts
any input when no PIN is configured. Set `VELVET_WEB_GATEWAY_PEERS` to the gateway (the `deploy/compose`
profile defaults to `velvet-web`). See [Personalization PIN](#personalization-pin).

Schema migrations are embedded in the Velvet Server binary, run automatically, and are
forward-only. Each migration has an immutable 14-digit UTC timestamp ID; startup validates their
order, and tests pin the statement history. On PostgreSQL, startup takes a transaction-scoped
advisory lock before migrating, so replicas sharing one database apply each migration once while
the others wait and then observe the result. A binary rollback may
not understand a newer schema, so restore the matching pre-upgrade database backup when a schema
rollback is needed.

### Offline installation and upgrade

An architecture-specific offline bundle is published with each release, containing the
Velvet Server, PostgreSQL, Valkey, and initialization images, the Compose manifests, and SHA-256
checksums. On a connected staging machine, operators may create the same bundle from already
verified images with `scripts/create-offline-bundle.sh`—the script never pulls an image itself.
It bundles only the PostgreSQL, Valkey and initialization images the release vulnerability gate
scans: a `VELVET_POSTGRES_IMAGE`, `VELVET_VALKEY_IMAGE` or `VELVET_INIT_IMAGE` in its environment
that is not exactly a reference in `scripts/deps/third-party-images.txt` (a bare tag from an old
`.env`, say) stops it with exit 2 before anything is saved.

On the isolated host, verify `SHA256SUMS`, then load and start without registry access:

```sh
docker load --input images.tar
cp .env.example .env
# Set VELVET_MEDIA_PATH and VELVET_POSTGRES_PASSWORD. Bundle pins load last: images.env's
# loaded tags replace .env's digest-pinned service images, which `docker load` cannot select.
set -a; . ./.env; . ./images.env; set +a
docker compose -f compose.yaml -f compose.offline.yaml up -d
```

The offline override uses `pull_policy: never` and an internal-only Docker network. Startup still
runs every embedded migration before readiness. For an offline upgrade, create and copy a complete
installation backup first, load the replacement bundle, render the Compose configuration, and then
recreate the server. No install or migration step contacts Velvet or another vendor service.

### Rootless and hardware variants

Rootful Compose runs the server as `PUID:PGID` after the bounded initialization container prepares
`./data`. With rootless Docker, pre-create `./data` and the media parent as the daemon user and add
`-f compose.rootless.yaml`; container UID 0 maps to that unprivileged host user, capabilities remain
dropped, the root filesystem stays read-only, and `/media` remains read-only. Rootless support
depends on the host filesystem and subordinate-ID configuration.

Hardware access is never granted by the base manifests. See
[`deploy/compose/accelerators.md`](../deploy/compose/accelerators.md) for least-privilege render-device
overrides. Unsupported rootless/device combinations use software rather than weakening isolation.

### Operator-supplied FFmpeg

The image's FFmpeg is the pinned BtbN build above. An operator may run an FFmpeg of their own
instead, such as jellyfin-ffmpeg, by mounting it read-only and pointing the existing
`VELVET_FFMPEG_PATH` and `VELVET_FFPROBE_PATH` at it:

```sh
VELVET_OPERATOR_FFMPEG_DIR=/srv/ffmpeg \
  docker compose -f compose.yaml -f deploy/compose/operator-ffmpeg.example.yaml up -d
```

`VELVET_OPERATOR_FFMPEG_DIR` is a host directory holding `ffmpeg` and `ffprobe`; the overlay
mounts it at `/opt/operator-ffmpeg` and sets both paths. Use a statically linked build (for
jellyfin-ffmpeg, its "portable" Linux build): the image's read-only root provides only glibc and the
GPU runtimes listed above, and VAAPI drivers are found through the image's `LIBVA_DRIVERS_PATH`.

**Why it is not bundled.** jellyfin-ffmpeg's GPL builds link the Fraunhofer FDK AAC encoder
(`libfdk_aac`), which upstream FFmpeg treats as nonfree and incompatible with the GPL, so those builds
cannot be redistributed under the GPL. Velvet therefore never downloads, copies or redistributes
jellyfin-ffmpeg, in the image, CI artifacts or any Compose file (a contract test checks that nothing
tracked fetches it); you obtain it yourself, under its license. See the image's
`/usr/share/licenses/velvet-server/NOTICE.md` (velvet-base's `media/NOTICE.md`).

**What Velvet does with it.** Nothing is blocked: capability and GPU probes sense what the build
offers, as they do for the packaged one. At start the server identifies the build once, in the
background and within 30 seconds: both paths must be regular files (a symlink is followed), each
binary is hashed up to 256 MiB, and `ffmpeg` and `ffprobe` each run with their output capped at 1 MiB,
so a wrong path (a device, a FIFO, an endless writer) is reported, never waited on. It logs one
informational line saying whether it is the packaged FFmpeg (its binaries match the digests in
`ffmpeg.lock.json`) or an operator-supplied one, with its version and path, and whether it is a
nonfree build or links fdk-aac. The administrator-only `GET /api/v1/system/media-devices` returns the
same as `ffmpeg`: both paths, version, build configuration, `packaged`, `suppliedByOperator`,
`nonfree` and `fdkAac` (null, meaning unknown, when a command that settles them failed),
`stashParity` (`verified` only for the packaged build on an architecture whose
Stash parity goldens CI runs against the image's own binaries, amd64 and arm64; `unverified` for any
other build, because Velvet cannot know which build it is), `state` (`identifying` until identification
finishes) and `error` when any identification command failed, with what was learned before it kept. The public `GET /api/v1/system/info` keeps
describing only the packaged build.

**Stash parity.** pHashes must match Stash's for identification to work. Only the packaged FFmpeg
is verified: CI and the release workflow run the Stash parity goldens inside the release image on
amd64 and arm64, and no image is published unless they pass. Velvet reports any other build as
`unverified`; its pHashes may not match Stash's.

### Choosing libfdk_aac on your own FFmpeg

Playback and cached renditions encode converted audio with FFmpeg's own `aac` encoder. An operator
who runs their own FFmpeg build (above) that includes Fraunhofer's `libfdk_aac` may opt in to it:

```sh
VELVET_AAC_ENCODER=libfdk_aac
```

`VELVET_AAC_ENCODER` accepts `aac` (the default) or `libfdk_aac`. Velvet never switches encoder on its
own just because a build lists `libfdk_aac`. With the opt-in set, the server checks once at start that
`VELVET_FFMPEG_PATH` lists `libfdk_aac` in `ffmpeg -encoders`. If it does not, or the check fails, the
server logs one warning and keeps using `aac`, and playback carries on. The bitrate and channel layout
are the same with either encoder. Remote transcode workers always encode with `aac`, whatever this
setting says.

`libfdk_aac` is nonfree and cannot be redistributed with Velvet's GPL FFmpeg. Velvet's published
images and release artifacts never include it, and this setting does not add it. If you enable it, you
supply the FFmpeg build and are responsible for complying with `libfdk_aac`'s license terms.

### Release evidence and diagnostics

The official image exposes its OCI version, revision, build time, source, and license labels. It
also contains `/usr/share/velvet/ffmpeg.lock.json`, the applicable FFmpeg GPL texts, and a runtime
notice under `/usr/share/licenses/velvet-server`. The separately published release OCI archive
carries a BuildKit provenance attestation and SPDX-compatible OCI SBOM attestation. A Docker-save
offline bundle is checksummed but does not claim to retain OCI referrer attestations.

`GET /api/v1/system/info` reports the packaged FFmpeg version/source digest, license profile,
whether that build has network protocols compiled in (it does; every ffmpeg and ffprobe command
Velvet runs opens its inputs under `-protocol_whitelist file,crypto,data`, and URLs nested in a
local HLS, DASH or concat file are held to the same list, so no media file can make it fetch over
the network), software-fallback contract, package type, and the truthful availability of SBOM
evidence. Source builds and Docker-save bundles report that evidence as unavailable.
`GET /api/v1/system/media-capabilities` reports the current device-specific accelerator probes and
health. These are separate deliberately: image contents are reproducible, while device visibility
and driver health are properties of the running host.

Release CI boots the image with no network, upgrades the previous release, and runs the full
private workflow (sign-in, scan, browse, playback, artwork, encrypted backup and restore) on an
isolated network; the release fails if the server or the backup CLI tries to reach any other
address. Optional metadata providers, gallery downloads, Stash migration, submissions, telemetry, remote
backup, and synchronization remain inactive unless an administrator separately configures and
invokes the corresponding integration.

The public demo uses a distinct image target, identity registration, database, storage tree,
read-only synthetic corpus, and release proof. It is never a production fallback. See
[`docs/demo-deployment.md`](demo-deployment.md) for the rights manifest, deterministic bootstrap,
and isolation contract.

Structured request logs contain only request ID, method, matched route template, response status,
and duration. Query strings, request bodies, raw subjects, secrets, filesystem paths, customer
metadata, fingerprints, and media-derived identifiers are not logged or returned by diagnostics.
The one exception is the configured FFmpeg and ffprobe executable paths, which the startup log
and the administrator-only device listing name so an operator can see which build is in use (see
[Operator-supplied FFmpeg](#operator-supplied-ffmpeg)); no media, data or library path is reported.

### Direct Linux installation

A supported non-container path is provided under [`deploy/systemd`](../deploy/systemd). It uses the
same release binary and bundled media executables, dedicated `/data`, read-only `/media`, tmpfs-style
`/run/velvet`, automatic embedded migrations, hardened systemd service, and explicit rollback rule.
No package manager or network request runs at service startup.

## Shutdown

```sh
docker compose stop
```

Compose sends `SIGTERM`; Velvet stops accepting ready traffic, drains the HTTP server within
`VELVET_SHUTDOWN_TIMEOUT`, and closes the database. Use `docker compose down` to remove the
containers and network. The `./data` directory and named `velvet-postgres` volume remain unless an
operator explicitly removes them.


## Slow API requests

When an API request crosses ten seconds, Core samples the PostgreSQL connections currently working
on that request. The WARN emitted on completion carries the route template, elapsed milliseconds,
wait events, query fingerprints, and blocking process IDs with their query fingerprints and command
categories. The sample can report no active query or an unavailable database when it cannot observe
a wait. PostgreSQL query IDs are preferred. A process-salted fingerprint identifies statements
that have no query ID yet, including statements blocked during planning. SQL text and bind values
stay out of the diagnostic. Core limits both samples and warnings to one every ten seconds.

A `HEAD` or `GET` of a playback master playlist with `wait=1` holds up to ten seconds for the first
segments, so its slow-request warnings while playback starts are expected.

## Playback encoder slots

Core can run two playback conversions and, by default, two interactive stream copies at once.
A copy uses a separate slot when the server can keep the original video and copy or omit the
audio without tone mapping or subtitle conversion. Downloads use the encoder pool.

Set `VELVET_PLAYBACK_COPY_SLOTS` to `2` or `3` in the server environment or Compose `.env`.
Omitting it or leaving it blank selects `2`. Restart the server after changing the setting,
or recreate the server container with Compose. Two slots let a viewer keep playing the
current stream while a replacement starts, for example when switching audio tracks.

Try `3` only if storage can sustain three concurrent reads. A third copy can delay seeks or
drain a viewer's buffer. It also leaves less bandwidth per copy within the same 45-minute
packaging deadline. For example, three copies sharing 40 MB/s equally could each read at
most 36 GB in that time, about an hour of 80 Mbit/s video before overhead. A longer copy
could time out during playback. Test your highest-bitrate titles together and return to
`2` if playback suffers. Encoder and download limits stay the same.

Additional sessions wait for a slot. A session whose
on-demand encode has run ahead of its viewer gives its slot back until the viewer catches up, so a
paused or abandoned play does not keep others from starting; when its viewer catches up it waits
for a slot again, however long that takes. A new session that finds no free slot within 45 seconds
ends with `503 playback_busy` and `Retry-After` on its master playlist and resources; the client
asks for a new plan after it. A session that joins another session's encode of the same package
that has no slot yet waits no longer either; a download's encode it joins then skips the queue of
other downloads. Downloads wait as long as they must. The log shows `playback waits for an encoder
slot`, then `playback took an encoder slot` or `playback found no free encoder slot` (`… for the
encode it joined` for a joining session), and `playback waits for another holder of its package`
when one waits behind another encode of the same package. A session that joins an on-demand
encode paused ahead of its first viewer gets the segments made so far at once (`a viewer joined a
paused on-demand run`). Packages already cached start without a slot.

`VELVET_PLAYBACK_PAUSED_IDLE_TIMEOUT` (default `10m`, range `1m`–`2h`) ends an on-demand
encode paused ahead of its viewers when none of its sessions requests a segment or media
playlist for that period. The clock starts when the encode pauses, and any viewer's request
renews it; catching up a joining session alone does not. The same idle limit applies while
the run waits to reclaim an encoder slot. An actively polling paused player keeps its run.
A missing session DELETE therefore no longer holds the flight, decode slot
and package until the 45-minute packaging deadline. The server logs the idle ending and
marks affected sessions `playback_restart_required`; a returning player creates a new session
at its current position. A download sharing that encode follows a new encode to finish its
package.
