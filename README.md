# Velvet

Velvet is a self-hosted player for your own video library. You run it on your own server, point
it at the media you already have, and watch in a web browser. Velvet organizes your files, finds
their details (titles, performers, studios, tags) and streams them to your devices.

Velvet never hosts, provides or links to content. It only reads and plays what is already on your
disks.

**Status: early pre-release (`v0.2.0-beta.1`).** Expect rough edges, and changes that need manual
steps between releases. Testers are very welcome: see [Help and feedback](#help-and-feedback).

> **Built with AI tools.** We use them on purpose, and so can you. A maintainer approves every
> change; you're responsible for every line you submit. We may decline any pull request. See
> [AI tools](CONTRIBUTING.md#ai-tools).

## Features

- **Scans your folders** and fingerprints each video (pHash and OSHash, with the same values Stash
  computes; MD5 is optional), so scenes are recognized even after a rename.
- **Fills in details** from metadata providers you choose: StashDB, ThePornDB, FansDB and TMDB.
- **Browse and search** scenes, performers, studios, tags and galleries, with saved searches,
  playlists, favorites and recommendations.
- **Plays in any modern browser**, converting a file on the fly when a device cannot play it.
- **Signs people in** through your own identity provider, with administrator and viewer roles.
- **Uses your GPU** (NVIDIA, AMD, Intel, ARM or Apple) when it has proved the GPU works, and
  falls back to the CPU otherwise.
- **Imports from Stash**, takes plugins for extra providers, and backs up the whole installation.

## How it fits together

The standard install runs four containers with Docker Compose:

| Container | What it does |
| --- | --- |
| `velvet-server` | The core: scans your media, keeps the catalog, fetches metadata and streams video. |
| `velvet-web` | The web app people open in a browser. It handles sign-in and is the only part your reverse proxy talks to. |
| `postgres` | PostgreSQL, the database that holds the catalog. |
| `valkey` | Valkey, a fast memory store for caches and sign-in sessions. |

A fifth, short-lived container (`data-init`) prepares the data folders and exits. You do not build
anything: Docker downloads ready-built images for amd64 (most PCs and servers) and arm64 (64-bit
ARM). Only the web app is reachable from outside; the others sit on a private network.

Other ways to install, both covering Velvet Server only (not the web app):

- [Offline bundle](apps/server/docs/deployment.md#offline-installation-and-upgrade): every image
  in one archive, for a server without internet access.
- [Direct Linux install](apps/server/deploy/systemd/README.md): the server binary under systemd,
  without containers.

## Requirements

- **A Linux server** (amd64 or arm64) with Docker Engine and the Docker Compose plugin
  (`docker compose version` should work).
- **Your media** in a folder on that server. Velvet only reads it; it never changes or deletes
  your files.
- **An OIDC provider.** OIDC (OpenID Connect) is the standard sign-in protocol behind "Sign in
  with ..." buttons. Velvet has no accounts or passwords of its own: people sign in through a
  provider you run. There are setup guides for
  [authentik, Keycloak, Authelia, Pocket ID, Kanidm and Tinyauth](apps/web/docs/oidc-providers.md).
- **A reverse proxy with HTTPS**, such as Traefik, Caddy or nginx. A reverse proxy is the program
  that receives web traffic for your domain, adds HTTPS and passes requests on to Velvet. You need
  a domain name pointing at it, for example `velvet.example.com`.
- Optional: a GPU for faster video conversion.

## Install

All commands run on your server.

### 1. Get the files

```sh
git clone https://github.com/Velvet-Project/velvet.git
cd velvet
```

Everything for the install lives in [`deploy/compose`](deploy/compose/README.md).

### 2. Generate the secrets

```sh
scripts/generate-secrets.sh
```

This creates `deploy/compose/.env`, the settings file, from `deploy/compose/.env.example`, and
fills every secret (passwords and encryption keys) with its own random value. You should see
`Created .../deploy/compose/.env from .env.example`, a `Generated VELVET_...` line for each secret,
and a reminder to back the file up.

**Keep `.env` safe.** Only its owner can read it (mode 600). Store a copy somewhere other than the
server: without `VELVET_BACKUP_ENCRYPTION_KEY` an encrypted backup cannot be restored, and without
`VELVET_METADATA_CREDENTIAL_KEY` the provider API keys you save cannot be read. The script never
overwrites a value that is already set, so it is safe to run again.

### 3. Set the basics in `.env`

Open `deploy/compose/.env` in a text editor and set:

| Setting | What to put there |
| --- | --- |
| `VELVET_VERSION` | The release to run. Leave it at `v0.2.0-beta.1`. |
| `VELVET_MEDIA_PATH` | The folder with your videos, for example `/srv/media`. It must already exist. Velvet sees it as `/media`, read-only. |
| `VELVET_DATA_PATH` | Where Velvet keeps its own data (database, thumbnails, backups), for example `/srv/velvet/data`. |
| `PUID` and `PGID` | The user and group ID Velvet runs as. That user must be able to read your media. `id -u` and `id -g` print yours. |
| `VELVET_PUBLIC_URL` | The `https://` address people will open, for example `https://velvet.example.com`. No path, no trailing slash. |

Use absolute paths (starting with `/`), and keep the media and data folders apart: neither may be
inside the other. Every other setting is explained in the file's comments.

### 4. Set up sign-in

In your OIDC provider, create a new application (often called a "client") for Velvet:

1. Make it a **confidential** client (with a client secret).
2. Set the **redirect URI** to your public address plus `/auth/callback`, for example
   `https://velvet.example.com/auth/callback`.
3. Give each person a `roles` claim: `["admin"]` for administrators, `["user"]` for viewers. It
   must appear in **both the access token and UserInfo**, and the access token's audience must
   include the client ID. Keycloak's realm roles (`realm_access.roles`) work too.

Then copy three values into `.env`:

```sh
VELVET_OIDC_ISSUER=https://auth.example.com/...   # the provider's issuer URL
VELVET_OIDC_CLIENT_ID=velvet
VELVET_OIDC_CLIENT_SECRET=...
```

The [provider guides](apps/web/docs/oidc-providers.md) give the exact settings for each provider,
including one setting Kanidm needs (`VELVET_OIDC_OFFLINE_ACCESS=false`).

### 5. Connect your reverse proxy

The web app opens no port on its own. Choose how your reverse proxy reaches it, and set that in
`.env`:

| Your proxy runs... | Add to `.env` | Point the proxy at |
| --- | --- | --- |
| in Docker (for example a Traefik or Caddy container) | `COMPOSE_FILE=compose.yaml:compose.proxy.yaml` and `VELVET_PROXY_NETWORK=<the proxy's Docker network>` | `velvet-web:3000` |
| directly on the server (for example nginx) | `COMPOSE_FILE=compose.yaml:compose.loopback.yaml` | `http://127.0.0.1:13000` |

In both cases also set `VELVET_WEB_BEHIND_PROXY=true`, so Velvet trusts the client addresses and
HTTPS information your proxy passes on. The proxy handles HTTPS; between the proxy and Velvet the
traffic is plain HTTP. `docker network ls` lists the network names.

With the Docker option, keep only the proxy on that network: anything on it can reach the web app
directly.
[Reverse proxies and client addresses](deploy/compose/README.md#client-addresses-behind-a-proxy-or-cdn)
has ready-made Traefik and nginx settings, and covers CDNs and shared networks.

### 6. Check, download and start

```sh
cd deploy/compose
./preflight.sh
docker compose pull
docker compose up -d --wait
```

`./preflight.sh` ends with `Preflight passed: published images v0.2.0-beta.1, ...`; otherwise it
names the setting to fix. `docker compose up -d --wait` returns once every container is healthy;
the first start also sets up the database.

`docker compose ps` shows the containers; `docker compose logs velvet-server velvet-web` shows
their logs. Run every `docker compose` command from `deploy/compose`.

### 7. Open Velvet and add your media

1. Open your public address (for example `https://velvet.example.com`) and sign in as an
   administrator.
2. Velvet offers its **first-run plugin setup**: the recommended plugins (including the metadata
   providers) are preselected, and nothing is installed until you confirm. You can also choose
   **Later** and install them from **Administration → Plugins**.
3. Open **Administration** from the **Quick Settings** menu. Velvet starts with one library,
   **Main Library**; **Create library** adds more.
4. Under **Library**, open **Add a location**, give it a name, and choose a folder under `/media`
   (your media folder as Velvet sees it; **Browse server** lists them). Press **Add source**.
5. Press **Scan** next to the new location. Velvet adds your videos and fingerprints them in the
   background; **Administration → Scanning** shows the progress.

## After installing

**Metadata providers.** Under **Administration → Metadata providers**, add StashDB, ThePornDB,
FansDB or TMDB with your own API key from that service. Velvet then matches scenes by fingerprint
and fills in their details. The provider plugins must be installed (step 7).

**Hardware acceleration (optional).** The standard install uses the CPU only. For an Intel or AMD
GPU, add `compose.gpu.yaml` to `COMPOSE_FILE` and set `VELVET_RENDER_DEVICE` and
`VELVET_RENDER_GID`; the comments in [`compose.gpu.yaml`](deploy/compose/compose.gpu.yaml) show
how to find both. NVIDIA GPUs use the NVIDIA Container Toolkit instead; see
[accelerator device access](apps/server/deploy/compose/accelerators.md). Velvet uses a GPU only
after testing it, and **Administration → Processing** shows what it found.

**VR headsets and other players (advanced).** Velvet can also serve the DeoVR app on a headset,
and Jellyfin or Emby players. Both are off in the standard install; read
[media player sign-in](apps/web/docs/device-tokens.md) before turning them on.

**Upgrading.**

1. Back up (next section) and read the new release's notes.
2. Run `git pull` in the `velvet` folder, then set `VELVET_VERSION` in `deploy/compose/.env` to the
   new release.
3. Run `scripts/generate-secrets.sh` again; it only adds secrets a new release needs.
4. From `deploy/compose`: `./preflight.sh`, then `docker compose pull`, then
   `docker compose up -d --wait`. Velvet updates its database on start.

## Backups and restore

A backup holds the database, the catalog, and the installed plugins with their data. It does not
hold your media, Velvet-managed originals (add `--include-managed-media`), the thumbnails and
previews (Velvet makes them again), problem reports, or sensitive plugin data such as People
Identification's, which has its own protected export. From `deploy/compose`:

```sh
docker compose run --rm velvet-server backup create 00000000-0000-4000-8000-000000000001 --encrypt
```

The long ID is the Main Library's, which every installation has. The backup lands in
`backups/` inside your data folder, encrypted with `VELVET_BACKUP_ENCRYPTION_KEY`. Copy it, and a
copy of `.env`, off the server.

Restoring takes two steps, `backup plan` and then `backup apply`, and goes into a **new or emptied
installation**, not over a running one. The plan checks the backup and changes nothing; apply
needs the exact confirmation the plan prints. See
[installation backup and restore](apps/server/docs/deployment.md#installation-backup-and-restore)
for the full steps.

## Help and feedback

- **Bugs, questions and ideas:** [open an issue](https://github.com/Velvet-Project/velvet/issues/new/choose)
  and pick the **Bug report**, **Question** or **Feature request** form. Leave out file names,
  paths, addresses and credentials.
- **Security problems:** report them privately, never in a public issue. See
  [SECURITY.md](SECURITY.md).
- **Contributing:** see [CONTRIBUTING.md](CONTRIBUTING.md). Pull requests are not open yet.

## License

Velvet Server and the web app are licensed `AGPL-3.0-only`. The API specification and the SDKs are
`Apache-2.0`, so you can build your own clients and plugins under any license. The documentation
is `CC-BY-4.0`, and bundled third-party parts, such as FFmpeg, keep their own licenses.
[LICENSING.md](LICENSING.md) has the details.

## For developers

| Path | What it holds |
| --- | --- |
| [`apps/server`](apps/server) | Velvet Server, in Go: catalog, scanning, metadata, playback, plugins and the API. |
| [`apps/web`](apps/web) | The web app and its Node gateway. |
| [`deploy/compose`](deploy/compose/README.md) | The Docker Compose install, its preflight check and smoke test. |
| [`docs`](docs) | CI, operations and performance notes. |
| [`scripts`](scripts) | Repository checks, the secrets helper and dependency tooling. |

The native apps, the first-party plugins and the server image's media and runtime base
([velvet-base](https://github.com/Velvet-Project/velvet-base): FFmpeg, the GPU runtimes and their
notices, which `apps/server/Dockerfile` pins by digest) live in their own repositories.
[CONTRIBUTING.md](CONTRIBUTING.md) explains how to build and test.
