# Isolated public demo deployment

The Velvet public demo is a separate Velvet Server deployment containing only the synthetic,
rights-cleared corpus in [`demo/corpus`](../demo/corpus). It is not a hosted customer service and
has no route to a production database, media mount, identity client, credential, signing key,
backup, extension directory, or customer-data path.

When replacing an Alpine-based demo, start a fresh demo project with an empty data path and
volume. Update both demo image settings from the example and repopulate the synthetic corpus.

## Build the approved corpus and image

Build the ordinary production image first, then use its pinned network-disabled FFmpeg to produce
the two approved fixtures. Generation runs with `--network=none`; every output must match the size
and SHA-256 recorded in `manifest.json` or publication stops. The recipe disables runtime CPU
optimizations with `-cpuflags 0` and pins filter and encoder execution to one thread so the approved
output is byte-identical across supported architectures, host CPU feature sets, and runner core
counts.

```sh
docker build --build-context velvet-plugins=<velvet-plugins checkout> -t velvet-server:local .
./scripts/create-demo-corpus.sh velvet-server:local ./demo-corpus
docker build --target demo -t velvet-server:demo .
```

The corpus contains:

- a three-second flat MPEG-4/AAC test pattern with two original English captions embedded as
  `mov_text`;
- a three-second synthetic VR180 side-by-side MPEG-4/AAC test pattern.

Both are project-authored synthetic fixtures dedicated under CC0-1.0. The corpus also carries
`media/flat/Big_Buck_Bunny_720p_30s.mp4`, a 30-second excerpt of the Blender Foundation's Big Buck
Bunny under CC-BY-3.0 with the attribution in [`demo/corpus/LICENSE.md`](../demo/corpus/LICENSE.md). The manifest records the
license, provenance URN, attribution, redistribution approval, generator/tool version, scalar
single-threaded CPU-independent recipe, byte size, digest, presentation, stereo layout, and caption
inventory for each asset. No download or external source is consulted during generation or startup.

## Keep identity and persistence separate

```sh
cp demo/.env.example demo/.env
mkdir -p demo-data
docker compose --env-file demo/.env -f demo/compose.yaml up --build
```

Before starting, replace the example issuer and client ID with a demo-only OIDC registration. Do
not reuse a production client, client secret, signing key, administrative account, cookie domain,
or redirect URI. `VELVET_DEMO_DATA_PATH` must be an empty directory on first start. The initializer
adds a deployment-specific marker and refuses any non-empty, unmarked, or differently marked root
before changing ownership of its five managed subdirectories. The demo uses:

- the separately tagged Docker `demo` target and `org.velvet-project.deployment-mode=demo` label;
- `VELVET_DEPLOYMENT_MODE=demo` plus a unique, public-safe deployment ID;
- a dedicated PostgreSQL database, `velvet_demo`, reached only through the Unix socket directory
  `instance/postgres` beneath the required `VELVET_DEMO_DATA_ROOT`. Its `postgres-demo` service has
  no network at all, keeps its data in the demo project's own `velvet-demo-postgres` volume, and
  shares only its socket volume with the demo server. Startup refuses any other database: a TCP
  host, another database name, a socket outside the demo data root, or the SQLite `instance/demo.db`
  of earlier demos (Core is PostgreSQL only now);
- a dedicated `/data` tree for generated assets, backups, extensions, and managed output;
- only `${VELVET_DEMO_CORPUS_PATH}/media`, mounted read-only at `/media/demo`;
- its own OIDC issuer and client ID;
- port `18080` by default.

The demo bootstrap verifies the complete manifest and corpus before opening the server, refuses a
database containing any non-default library or unexpected source, renames the deterministic
default library, creates exactly one read-only corpus source, scans and inspects it, and refuses to
serve unless exactly the declared flat and VR assets become canonical scenes. Repeated startup is
idempotent.

Production is the final/default Docker target. Production mode rejects every demo identity or
corpus environment variable and never reads, seeds, or falls back to demo data. The demo bootstrap
binary and embedded manifest exist only in the explicit `demo` image target.

The demo target is a local, conformance-only build profile. Release CI builds and tests it but does
not publish, sign, or attach the image to a production release. Its OCI labels state
`telemetry-policy=disabled` and `distribution-policy=local-conformance-only`; a future hosted or
distributed demo would require a separate registry, signing identity, publication workflow, and
review rather than inheriting the production release channel.

## Privacy and outbound policy

Core telemetry, hosted libraries, synchronization, remote backups, and customer-data services do
not exist in the demo configuration. Stash and outbound metadata health remain `disabled`.
Installing an extension or configuring a provider remains a separate administrator action and is
not part of the public demo.

The release gate runs the demo image on a Docker internal network with a local, demo-only OIDC
issuer. Linux `strace -e trace=network` covers bootstrap and serving; the gate rejects every IPv4
or IPv6 destination except loopback and that issuer. It then proves catalog browse, search, opaque
HLS playlists and segments, WebVTT caption delivery, and flat/VR metadata through the public v1 API.
Runtime mounts, inherited production canaries, and demo image policy labels are inspected to prove
no production/customer path or credential is present, and that the only database mount is the
demo's own socket volume on a PostgreSQL container without a network. CI publishes
only bounded result, isolation, and destination-count summaries—never raw traces, database files,
tokens, paths, or generated media.

`GET /api/v1/system/info` identifies the deployment as `demo` and returns its public-safe instance
and corpus identifiers. Clients can therefore keep demo and production accounts, caches, and
storage namespaces separate.
