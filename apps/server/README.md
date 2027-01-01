# Velvet Server

Velvet Server is the self-hosted library and playback backend for Velvet, a Go service on PostgreSQL. It scans your media into a canonical scene graph,
fingerprints and inspects media, resolves metadata from opt-in providers, plans and serves
playback, and authorizes the environment-configured administrator, OIDC users and scoped device tokens. The API is `api/openapi.yaml`. To
run it with the Web app, see the [install guide](../../docs/install.md).

## Run locally

Go 1.27 or newer is required. Configure PostgreSQL and export `VELVET_ADMIN_USERNAME` and
`VELVET_ADMIN_PASSWORD` (12–1024 bytes), or configure OIDC, before starting the server.
The Compose stack reads these values from `.env`; a direct Go process reads its environment.

For anonymous local development only, explicitly set both `VELVET_DEVELOPMENT_MODE=true` and
`VELVET_DISABLE_AUTH=true`, and bind `VELVET_HTTP_ADDR=127.0.0.1:8080`. Both flags default to false.

```sh
go run ./cmd/velvet-server
```

The server listens on `:8080` by default.

```sh
curl http://localhost:8080/healthz
curl http://localhost:8080/readyz
curl http://localhost:8080/api/v1/system/info
curl http://localhost:8080/api/v1/health
```

After adding filesystem locations to a library, start and inspect its background inventory through
`POST /api/v1/libraries/{libraryId}/scans`, `GET /api/v1/libraries/{libraryId}/scans/{scanId}`,
and `GET /api/v1/libraries/{libraryId}/files`.

Media managers and scripts trigger selective scans through
`POST /api/v1/libraries/{libraryId}/webhooks/library-change`, authenticated with the dedicated
`VELVET_AUTOMATION_DEVICE_TOKEN`. Send `{"event":"added","paths":["/downloads/Studio/Scene.mp4"]}`;
events are `added`, `upgraded`, `renamed` (send the new paths), `deleted`, `changed` and `test`.
An optional `idempotencyKey` (or `X-Webhook-ID` header) deduplicates repeat deliveries. Radarr,
Sonarr and compatible senders post their own webhook body with `?format=arr`.

Each path must resolve inside an enabled filesystem source. Selective scans do not mark unvisited
library files missing; a `deleted` path that is already gone is skipped until the next full scan.
Use `VELVET_WEBHOOK_PATH_MAPPINGS` when sender and Velvet see different paths, for example
`/downloads=/media,/incoming=/archive`. Each returned job tracks one path; inspection,
fingerprinting, artwork and metadata work continue asynchronously.

`POST …/webhooks/whisparr` and `VELVET_WHISPARR_PATH_MAPPINGS` are deprecated aliases for one
release: the route takes an *arr body and scans its first path; the old variable is read only when
the new one is empty.

Provider API keys are saved encrypted with `VELVET_METADATA_CREDENTIAL_KEY` or referenced by
environment variable names beginning with `VELVET_METADATA_`; the API never returns key values.
Outbound requests, draft data and fingerprints stay off for a new provider until an administrator
enables them. Duplicate reviews, assisted curation and applied previews never move or delete files.
Deleting a library source removes only its configuration record, never files; a library must be
empty before it can be deleted. Every endpoint is in the OpenAPI contract.

For the hardened, persistent container deployment, see [docs/deployment.md](docs/deployment.md).
The isolated rights-cleared public demo is documented in
[docs/demo-deployment.md](docs/demo-deployment.md).
The optional, permissioned out-of-process package boundary is documented in
[docs/extensions.md](docs/extensions.md); nothing is installed by default.

## Configuration

| Variable                        | Default     | Purpose                                                             |
| ------------------------------- | ----------- | ------------------------------------------------------------------- |
| `VELVET_HTTP_ADDR`              | `:8080`     | HTTP listen address; needs a numeric port (1–65535)                 |
| `VELVET_SHUTDOWN_TIMEOUT`       | `10s`       | Graceful shutdown deadline                                          |
| `VELVET_DATABASE_DRIVER`        | `postgres`  | Persistence driver: only `postgres` (`sqlite` and `mysql` are refused at startup) |
| `VELVET_DATABASE_DSN`           | `host=localhost port=5432 user=velvet dbname=velvet sslmode=disable` | PostgreSQL connection string, URL or keyword/value |
| `VELVET_REDIS_URL`              | empty       | Optional `redis://host:port` cache for provider search and lookup. `REDIS_URL` is accepted when this is empty. |
| `VELVET_LOG_LEVEL`              | `info`      | Log level: `debug`, `info`, `warn`, or `error`                      |
| `VELVET_FFPROBE_PATH`           | `ffprobe`   | FFprobe executable used only for technical metadata inspection      |
| `VELVET_FFPROBE_CONCURRENCY`    | `2`         | Bounded inspection workers, from 1 through 16                       |
| `VELVET_FFPROBE_TIMEOUT`        | `20s`       | Maximum runtime for one FFprobe inspection                          |
| `VELVET_FFMPEG_PATH`            | `ffmpeg`    | FFmpeg executable used for generated media                          |
| `VELVET_PLAYBACK_COPY_SLOTS`    | `2`         | Concurrent interactive stream copies. Set to `2` or `3`. An empty value uses `2`. See [playback encoder slots](docs/deployment.md#playback-encoder-slots). |
| `VELVET_AAC_ENCODER`            | `aac`       | AAC encoder for converted audio: `aac`, or `libfdk_aac` for an operator's own FFmpeg build that lists it (checked at start; falls back to `aac` with a warning). Never in Velvet's published images; remote workers always use `aac`. See `docs/deployment.md` |
| `VELVET_GENERATED_ASSET_DIR`    | `generated-assets` | Persistent generated-media root                           |
| `VELVET_RUNTIME_DIR`            | system temporary directory | Non-persistent staging and archive extraction root      |
| `VELVET_GENERATED_ASSET_TIMEOUT` | `30s`      | Whole-job generated-media deadline                                  |
| `VELVET_GENERATED_TRANSCODE_TIMEOUT` | `6h` | Whole-job cached-rendition deadline (maximum `24h`)                  |
| `VELVET_HARDWARE_DECODE_STALL_TIMEOUT` | `90s` | Longest one GPU-decoded sprite tile, preview or thumbnail may run (pHash frame grabs always decode on the CPU), from `10s` through `10m` and shorter than `VELVET_GENERATED_FINGERPRINT_TIMEOUT` and `VELVET_GENERATED_SEEK_TIMEOUT`; one that outlasts it is killed and redone in software, and hardware decoding on that GPU device pauses for 30 minutes (see the repository's `docs/operations/background-admission.md`) |
| `VELVET_PLAYBACK_FIRST_OUTPUT_DEADLINE` | `10s` | Startup stall window (`5s`–`5m`). When unset, local Quick Sync can retry with CPU decoding after 5 seconds without an output frame or segment if the server has verified that path. Before publication a stalled hardware transcode restarts in software in the same session. If the viewer is already waiting at the end of the first published segment, Core uses the shorter of the startup and mid-stream windows and asks the client to replace the session. |
| `VELVET_PLAYBACK_STALL_WINDOW` | `30s` | Longest a hardware playback transcode may go without a new segment while a viewer waits at its live edge (`5s`-`10m`); a paused or seeked-back viewer is never counted. A stalled one is killed, its GPU paused, and the session ends with 409 `playback_restart_required` so the player starts a new session at its position |
| `VELVET_PLAYBACK_SOFTWARE_VR_MAX_WIDTH` | `2880` | Longer-edge cap of a software VR playback transcode, which is also held to the area of a 2:1 frame that wide (`960`-`8192`); flat video and derived 2D eyes are unchanged |
| `VELVET_PLAYBACK_SOFTWARE_PRESET` | `superfast` | x264 preset of a software playback transcode: `ultrafast`, `superfast`, `veryfast`, `faster` or `fast` |
| `VELVET_PLAYBACK_VOD` | `true` | Publishes a transcode's complete VOD playlist up front and encodes segments on demand, restarting the encoder at a far seek (see `docs/transcoding.md`) |
| `VELVET_PLAYBACK_SOFTWARE_THREADS` | `0` | Thread budget of a software playback transcode, shared between decoder and encoder (`0`-`256`); `0` is every CPU the server may use |
| `VELVET_FINGERPRINT_LOW_PRIORITY` | `true`    | Runs pHash FFmpeg decodes at `nice -n 19` (and `ionice -c 3` where present) so playback goes first; `false` restores normal priority. Prefer a container CPU weight (`cpu_shares`) to a hard `cpus` cap. pHash values never change; see `docs/media-fingerprints.md` |
| `VELVET_FINGERPRINT_SLOW_SEEK_BUDGET` | `10m` | Longest the accurate-seek fallback of one pHash may run (`1m`–`1h`); past it the pHash is deferred as `fingerprint_deferred_slow_seek`, keeps any older value, and retries after 6 hours, doubling up to 7 days |
| `VELVET_FINGERPRINT_WORKERS`    | `2`         | Concurrent pHash fingerprint jobs, from 1 through 16                |
| `VELVET_SOFTWARE_FINGERPRINT_WORKERS` | `1`   | How many of those may decode frames at once, from 1 through `VELVET_FINGERPRINT_WORKERS`; pHash frames always decode in software, and each job can use every CPU core |
| `VELVET_GENERATED_ASSET_WORKERS` | `4`        | Concurrent background thumbnail, preview, and caption jobs, from 1 through 16 |
| `VELVET_SPRITE_WORKERS`         | `2`         | Concurrent background sprite jobs, from 1 through 16; each decodes a whole video |
| `VELVET_STEREO_PREVIEW_EYE_SIZE` | `480`      | Width and height of each eye of a stereo VR scene's 3D preview, an even number from 128 through 960 |
| `VELVET_STEREO_PREVIEW_CROP_DEGREES` | `90`   | Angle, across and down, each eye's center crop covers in a 3D preview, from 30 through 180 |
| `VELVET_STEREO_PREVIEW_BACKLOG` | `8`         | 3D preview jobs the background walk keeps queued or running at once, from 0 (off) through 64 |
| `VELVET_STEREO_PREVIEW_WORKERS` | `1`         | 3D preview jobs that render at once, from 1 through 16, in their own lane so covers, previews and captions keep their workers |
| `VELVET_SEEK_VIDEO_WORKERS`     | `1`         | Concurrent seek video jobs (the full-length scrub preview DeoVR shows), from 1 through 4; each reads a whole video's keyframes, in its own background lane behind resource admission |
| `VELVET_PHASH_BACKFILL_WORKERS` | `4`        | pHash backfill jobs (recomputing stored pHashes under a newer recipe) that run at once while no media is streaming, from 1 through 16; the processing mode caps them at 1, 2 or 4 |
| `VELVET_PHASH_BACKFILL_STREAMING_WORKERS` | `1` | pHash backfill jobs that run at once while any media is streaming, from 0 (paused) through `VELVET_PHASH_BACKFILL_WORKERS` |
| `VELVET_PHASH_BACKFILL_DISCOVERY_INTERVAL` | `30s` | Per provider, the spacing between the metadata discoveries a changed backfilled pHash enrolls, from `1s` through `1h` |
| `VELVET_VR_TAG_NAMES` | `Virtual Reality,180°` | Comma-separated tag names (matched by name or alias, on the name match key) that make a scanner-managed scene VR when its frame is 2:1 or square; set it empty to turn the tag rule off |
| `VELVET_METADATA_WORKERS`       | `2`         | Concurrent background scene matching and refreshes, from 1 through 8; with the people workers and 2 interactive refreshes it must fit the provider plugin's `maxConcurrentTasks`. These pools, not the processing intensity or the GPU/CPU pause, bound metadata lookups |
| `VELVET_PEOPLE_METADATA_WORKERS` | `2`        | Concurrent background performer and studio refreshes, from 1 through 8 |
| `VELVET_JOB_RETENTION_DAYS`     | `30`        | Days finished jobs and per-run metadata provider history are kept; `0` keeps them indefinitely |
| `VELVET_BOOTSTRAP_DEVICE_TOKEN` | empty       | Optional 32+ character bootstrap device credential                  |
| `VELVET_BOOTSTRAP_DEVICE_TOKEN_SCOPES` | empty | Comma-separated `catalog:read`/`catalog:write`; read-only by default |
| `VELVET_AUTOMATION_DEVICE_TOKEN` | empty | Dedicated 32+ character webhook token with only `scan:trigger` access |
| `VELVET_WEBHOOK_PATH_MAPPINGS` | empty | Comma-separated absolute sender-to-Velvet `source=destination` prefixes (deprecated alias: `VELVET_WHISPARR_PATH_MAPPINGS`) |
| `VELVET_USER_DATA_KEY` | empty | Independent 32-byte key in base64 to wrap the personal sync storage seed. See [upgrade and recovery](docs/user-data-privacy.md) |
| `VELVET_USER_DATA_PREVIOUS_KEY` | empty | Previous key only during an offline rotation |
| `VELVET_PERSONALIZATION_PIN`    | empty       | Optional deployment-wide personalization PIN (1-64 printable characters) clients ask for before switching personalization back on; a deterrent, not access control. Only a keyed digest stays in memory |
| `VELVET_PERSONALIZATION_PIN_FILE` | empty     | Absolute path to a file holding the PIN instead (preferred); setting both, or an empty file, fails startup. See `docs/deployment.md` |
| `VELVET_WEB_GATEWAY_PEERS`      | empty       | IP addresses, CIDR prefixes or DNS names of the Velvet Web gateway as this server sees it; its requests are not charged to the per-address personalization PIN budget (the gateway limits each browser). Forwarded headers are never trusted |
| `VELVET_OIDC_ISSUER`            | empty       | HTTPS issuer; loopback HTTP is accepted only for local development  |
| `VELVET_ADMIN_USERNAME` / `VELVET_ADMIN_PASSWORD` | empty | One server administrator; password 12–1024 bytes. Both values required together. Core restart revokes sessions. |
| `VELVET_DEVELOPMENT_MODE` / `VELVET_DISABLE_AUTH` | false | Both must be true for developer-only anonymous access; never allowed in demo mode. Normal serving requires administrator credentials or OIDC. |
| `VELVET_OIDC_CLIENT_ID`         | empty       | OIDC audience; required together with `VELVET_OIDC_ISSUER`          |
| `VELVET_OIDC_ADDITIONAL_CLIENTS` | `[]` | Server-only JSON array of additional `{ "issuer": "https://...", "client_id": "..." }` pairs; every pair is verified independently and must share the primary subject namespace; system info lists each pair in `authentication.oidcClients` |
| `VELVET_DEPLOYMENT_MODE`        | `production` | Runtime identity: `production` or explicitly isolated `demo`       |
| `VELVET_DEPLOYMENT_ID`          | empty       | Required public-safe instance ID in demo mode                        |
| `VELVET_DEMO_DATA_ROOT`         | empty       | Isolated mutable root containing the demo database socket and generated data |
| `VELVET_DEMO_CORPUS_MANIFEST`   | empty       | Absolute approved rights-manifest path; demo mode only               |
| `VELVET_DEMO_CORPUS_ROOT`       | empty       | Absolute read-only corpus root; demo mode only                        |

Velvet Core requires PostgreSQL and migrates it automatically. SQLite and MySQL support have been
removed: `VELVET_DATABASE_DRIVER=sqlite` or `mysql`, or a DSN naming an SQLite file, fails at
startup with how to move. [Moving an SQLite installation](docs/deployment.md#moving-an-sqlite-installation)
covers existing SQLite data. Migrations hold a transaction-scoped advisory lock, so replicas sharing
one database never race schema changes.

## Verify

```sh
make check
```

This verifies the Go server, exercises the TypeScript SDK against a real local server, and compiles
generated Swift and Kotlin clients against one shared scene fixture. The tests need PostgreSQL:
`make test`, `make sdk-check` and `make check` start a throwaway PostgreSQL 18 container (`scripts/test-postgres.sh`, pinned by digest)
(Docker is required) unless `VELVET_TEST_POSTGRES_ADMIN_DSN` already names a server. Every test
gets its own database, cloned from a migrated template and dropped when it ends. To run `go test`
directly against the same container:

```sh
./scripts/test-postgres.sh run go test ./internal/storage/...
```

## API and SDK

The public contract lives in `api/openapi.yaml`. The first generated reference client is in
`sdk/typescript`:

```sh
npm --prefix sdk/typescript install
npm --prefix sdk/typescript run check
```

Official clients should consume the generated contract instead of copying request and response
models by hand.

Swift, Kotlin, and C# generation and the API compatibility policy are documented in
[docs/sdk.md](docs/sdk.md).

## License

Velvet Server is licensed under the GNU Affero General Public License v3.0 only
(`AGPL-3.0-only`). The public API schema, SDKs, and example extensions are licensed under
Apache 2.0; documentation is CC BY 4.0; and demo-corpus assets retain the per-asset licenses
recorded in the corpus manifest (CC0 and CC BY 3.0). See
[LICENSING.md](LICENSING.md) for the controlling path-level policy and third-party exclusions.
