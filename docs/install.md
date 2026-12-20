# Install Velvet

A step-by-step first install with Docker Compose, plus upgrades, GPUs and backups. The
[README](../README.md) has the short version.

Start with a new Velvet installation. You can scan your media folders or
[import your collection from Stash](../apps/server/docs/stash-import.md); neither needs a
previous Velvet installation or backup. See the [0.4.0 upgrade checklist](release-0.4.0.md) or the
[0.5.0 beta release notes](release-0.5.0.md). The final planned beta series is 0.5.0, followed by 1.0.0.

## Requirements

- **A Linux server** (amd64 or arm64) with Docker Engine and the Docker Compose plugin
  (`docker compose version` should work).
- **Your media** in a folder on that server. Velvet only reads it; it never changes or deletes
  your files.
- Optional: **an OIDC provider for additional users**. The server administrator signs in with
  credentials in `.env`; a single-user installation needs no identity provider.
- **A reverse proxy with HTTPS**, such as Traefik, Caddy or nginx. A reverse proxy is the program
  that receives web traffic for your domain, adds HTTPS and passes requests on to Velvet. You need
  a domain name pointing at it, for example `velvet.example.com`.
  [HTTP/3 at the proxy](operations/http3.md) is optional. Keep HTTP/2 available.
- Optional: a GPU for faster video conversion.

## Install

All commands run on your server.

### 1. Get the files

```sh
git clone https://github.com/Velvet-Project/velvet.git
cd velvet
```

Everything for the install lives in [`deploy/compose`](../deploy/compose/README.md).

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
| `VELVET_VERSION` | The release to run. The example selects `v0.3.0-beta.3`; check the [release notes](https://github.com/Velvet-Project/velvet/releases) for a newer release. |
| `VELVET_MEDIA_PATH` | The folder with your videos, for example `/srv/media`. It must already exist. Velvet sees it as `/media`, read-only. |
| `VELVET_DATA_PATH` | Where Velvet keeps its own data (database, thumbnails, backups), for example `/srv/velvet/data`. |
| `PUID` and `PGID` | The user and group ID Velvet runs as. That user must be able to read your media. `id -u` and `id -g` print yours. |
| `VELVET_PUBLIC_URL` | The `https://` address people will open, for example `https://velvet.example.com`. No path, no trailing slash. |

Use absolute paths (starting with `/`), and keep the media and data folders apart: neither may be
inside the other. Every other setting is explained in the file's comments.

### 4. Set up sign-in

The secrets helper creates `VELVET_ADMIN_USERNAME=admin` and a random `VELVET_ADMIN_PASSWORD`
in `.env`. Use those credentials to sign in, or change them to your preferred values. The password
must be at least 12 bytes. This is one server-owned administrator, with full access; there is no
registration, local account list or password-reset service.

To recover access, edit those values in `.env`, then run from `deploy/compose`:

```sh
docker compose up -d --force-recreate velvet-server velvet-web
```

A plain `docker compose restart` does not reload `.env`. Core restarts revoke all administrator
sessions; otherwise they last 12 hours or until sign-out. Changing the username or password keeps
the same owner and saved personal data. These settings apply to Web and native clients.

For additional users, configure OIDC. In your provider, create a new application (often called a "client") for Velvet:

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

The [provider guides](../apps/web/docs/oidc-providers.md) give the exact settings for each provider,
including one setting Kanidm needs (`VELVET_OIDC_OFFLINE_ACCESS=false`).

Unauthenticated access is available only in explicit development: Core requires
`VELVET_DEVELOPMENT_MODE=true` and `VELVET_DISABLE_AUTH=true`; Web requires
`NODE_ENV=development` and `VITE_DISABLE_AUTH=true`. Production Compose fixes development mode
off and refuses bypass requests. Service tokens alone do not satisfy the production sign-in setup.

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
[Reverse proxies and client addresses](../deploy/compose/README.md#client-addresses-behind-a-proxy-or-cdn)
has ready-made Traefik and nginx settings, and covers CDNs and shared networks.

### 6. Check, download and start

```sh
cd deploy/compose
./preflight.sh
docker compose pull
docker compose up -d --wait
```

`./preflight.sh` ends with `Preflight passed: published images <your selected version>, ...`; otherwise it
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
   (your media folder as Velvet sees it; **Browse server** lists them). Check the location type
   and VR setting, then press **Add source**.
5. Press **Scan** next to the new location. Velvet adds your videos and fingerprints them in the
   background; **Administration → Scanning** shows the progress.

If the server restarts during a library or location scan, Velvet resumes the same job
automatically. Progress counters restart as Velvet checks the folders again. It reuses
committed hashes for unchanged files and rechecks anything left unfinished. A scan you
cancel stays cancelled. A processing pause also survives the restart.

### Organize scenes and films

Add both kinds of locations to **Main Library**. Choose **Films** for `/media/movies/hd`,
**Scenes** for `/media/scenes/hd`, and **Scenes** with VR detection for `/media/vr/scenes`.
VR detection is independent of type. **Mixed** and **Galleries** leave videos without a default type.

**Scenes** and **Films** are separate views of the selected library. Each page shows only
titles of its type. Changing the display name of a location does not reclassify its titles.
Review unclassified titles in **Administration → Review inbox**.

After an upgrade, existing locations start as **Mixed**. Open **Review location types** under
**Administration → Library** to check the folder suggestions and counts. Change any suggestion
or leave it as **Mixed** to skip it. Applying a type updates indexed titles without moving files
or requiring another scan. A new folder still needs its first scan.

For a location with several kinds of content, add a relative folder rule such as
`Archive/Features`. The most specific matching folder wins. If available copies disagree,
open **Administration → Review inbox** and select **Conflicting title types**. A manual choice takes
priority over all folder rules. Default tags and a preferred metadata provider apply to newly
created titles only.

**Coming from Stash?** After adding the locations, follow
[Import from Stash](../apps/server/docs/stash-import.md). The importer shows a preview before
you apply it and leaves your Stash installation and media files alone.

## After installing

**Metadata providers.** Under **Administration → Metadata providers**, add StashDB, ThePornDB,
FansDB or TMDB with your own API key from that service. The provider plugins must be installed
(step 7). **Films** works without TMDB. TMDB lookups require a title classified as a film. Configure
the plugin in the library containing your film locations and confirm its terms.
For a film without an existing TMDB link, a folder such as `Example (2020) {tmdb-123}`
supplies the movie ID for a normal refresh. A manual search or ID takes precedence.
When IDs disagree, Velvet falls back to title search. Film folders do not supply studio names.

With image imports enabled, the TMDB preset uses `image.tmdb.org` for posters, backdrops,
cast portraits and company logos. The first poster takes priority over the backdrop.
Velvet keeps manual artwork selections and only applies credit images through exact TMDB
identities attached to the film. Review outbound discovery permissions before starting a scan.

**Hardware acceleration (optional).** The standard install uses the CPU only. For an Intel or AMD
GPU, add `compose.gpu.yaml` to `COMPOSE_FILE` and set `VELVET_RENDER_DEVICE` and
`VELVET_RENDER_GID`; the comments in [`compose.gpu.yaml`](../deploy/compose/compose.gpu.yaml) show
how to find both. NVIDIA GPUs use the NVIDIA Container Toolkit instead; see
[accelerator device access](../apps/server/deploy/compose/accelerators.md). Velvet uses a GPU only
after testing it, and **Administration → Processing** shows what it found.

**VR headsets and other players (advanced).** Velvet can also serve the DeoVR app on a headset,
and Jellyfin or Emby players. Both are off in the standard install; read
[media player sign-in](../apps/web/docs/device-tokens.md) before turning them on.

## Personal sync

The User Data plugin supports browser-only use. To offer cross-device sync, provision the
separate Core key with `scripts/generate-secrets.sh`. An administrator must select server storage
and accept the hosting warning in **Administration → Plugins → User Data → Data storage**.
Each person can then choose **Settings → Privacy → Sync across devices → Enable sync**.
Signing in with the same account on another browser is enough. Each person can stop sync
everywhere and can separately erase their plugin data. Existing backups and local copies may remain.

The server encrypts synced records. A person who controls the running host can still read them.
See [personal sync and recovery](../apps/server/docs/user-data-privacy.md) before upgrading or rotating keys.

## Later updates

These steps are for an installation you already use. First-time setup and Stash imports do not
use the Velvet restore workflow.

1. Back up (next section) and read the new release's notes. Before the first encrypted sync upgrade,
   also take a protected offline snapshot of the extension root and database. Older servers cannot
   open the migrated storage. Keep the matching keys separately.
2. Run `git pull` in the `velvet` folder, then set `VELVET_VERSION` in `deploy/compose/.env` to the
   new release.
3. Run `scripts/generate-secrets.sh` again; it only adds secrets a new release needs.
4. From `deploy/compose`: `./preflight.sh`, then `docker compose pull`, then
   `docker compose up -d --wait`. Velvet updates its database on start.

## Backups and restore

Create your first Velvet backup after setting up or importing your library. It protects the
Velvet information you have built; it is not a prerequisite for getting started or an import
format for Stash.

A backup holds the database, the catalog, and eligible installed plugins with their data.
Core requires `--encrypt` when an installed User Data plugin holds files, even when disabled.
Save the matching `VELVET_USER_DATA_KEY` separately for recovery. The backup does not
hold your media, Velvet-managed originals (add `--include-managed-media`), the thumbnails and
previews (Velvet makes them again), problem reports, or sensitive plugin data such as People
Identification's, which has its own protected export. From `deploy/compose`:

```sh
docker compose run --rm velvet-server backup create 00000000-0000-4000-8000-000000000001 --encrypt
```

The long ID is the Main Library's, which every installation has. The backup lands in
`backups/` inside your data folder, encrypted with `VELVET_BACKUP_ENCRYPTION_KEY`. Keep a copy off the server and secure the recovery keys separately.

Restoring takes two steps, `backup plan` and then `backup apply`, and goes into a **new or emptied
installation**, not over a running one. The plan checks the backup and changes nothing; apply
needs the exact confirmation the plan prints. See
[installation backup and restore](../apps/server/docs/deployment.md#installation-backup-and-restore)
for the full steps.

## Other ways to install

Both cover Velvet Server only (not the web app):

- [Offline bundle](../apps/server/docs/deployment.md#offline-installation-and-upgrade): every image
  in one archive, for a server without internet access.
- [Direct Linux install](../apps/server/deploy/systemd/README.md): the server binary under systemd,
  without containers.
