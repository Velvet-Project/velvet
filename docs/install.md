# Install Velvet

A step-by-step first install with Docker Compose, plus upgrades, GPUs and backups. The
[README](../README.md) has the short version.

Start with a new Velvet installation. You can scan your media folders or
[import your collection from Stash](../apps/server/docs/stash-import.md); neither needs a
previous Velvet installation or backup. If you already run a
Velvet beta, read the [0.7.0-beta.1 release notes](release-0.7.0.md) before you update.

## Requirements

- **A Linux server** (amd64 or arm64) with OpenSSL, Docker Engine and the Docker Compose plugin
  (`docker compose version` should work).
- **Your media** in a folder on that server. Velvet only reads it; it never changes or deletes
  your files.
- Optional: **an OIDC provider for additional users**. The server administrator signs in with
  credentials in `.env`; a single-user installation needs no identity provider.
- For access from another device, preferably **a reverse proxy with HTTPS**, such as Traefik, Caddy or nginx. A reverse proxy is the program
  that receives web traffic for your domain, adds HTTPS and passes requests on to Velvet. You need
  a domain name pointing at it, for example `velvet.example.com`.
  [HTTP/3 at the proxy](operations/http3.md) is optional. Keep HTTP/2 available.
- Optional: a GPU for faster video conversion.

## Install

All commands run on your server.

### 1. Get the files

```sh
git clone --branch v0.7.0-beta.1 https://github.com/Velvet-Project/velvet.git
cd velvet/deploy/compose
```

Everything for the install lives in [`deploy/compose`](../deploy/compose/README.md).

### 2. Create your settings file

Run this block once in `deploy/compose` for a **new installation**. OpenSSL generates an
independent value for each secret and writes them to a private `.env` file. It will not
overwrite an existing file. For an existing installation, [keep your original keys](#later-updates).

```sh
(
  set -e
  tmp=$(mktemp .env.XXXXXX)
  trap 'rm -f "$tmp"' EXIT
  cat > "$tmp" <<EOF
VELVET_VERSION=v0.7.0-beta.1
COMPOSE_FILE=compose.yaml:compose.loopback.yaml
VELVET_PUBLIC_URL=http://127.0.0.1:13000
VELVET_MEDIA_PATH=/srv/media
VELVET_DATA_PATH=/srv/velvet/data
PUID=1000
PGID=1000
VELVET_ADMIN_USERNAME=admin
VELVET_ADMIN_PASSWORD=''

VELVET_POSTGRES_PASSWORD=$(openssl rand -hex 32)
VELVET_BOOTSTRAP_DEVICE_TOKEN=$(openssl rand -hex 32)
VELVET_DEVICE_TOKEN_SECRET=$(openssl rand -hex 32)
VELVET_PROTOCOL_SERVICE_TOKEN=$(openssl rand -hex 32)
VELVET_WEB_SESSION_SECRET=$(openssl rand -hex 64)
VELVET_WEB_ENCRYPTION_KEY=$(openssl rand -base64 32)
VELVET_METADATA_CREDENTIAL_KEY=$(openssl rand -base64 32)
VELVET_DEVICE_CREDENTIAL_KEY=$(openssl rand -base64 32)
VELVET_BACKUP_ENCRYPTION_KEY=$(openssl rand -base64 32)
VELVET_USER_DATA_KEY=$(openssl rand -base64 32)
EOF
  if grep -q '^VELVET_[^=]*=$' "$tmp"; then echo "OpenSSL failed" >&2; exit 1; fi
  ln "$tmp" .env
)
```

### 3. Set the basics in `.env`

Open `.env` in a text editor and set the following values.

| Setting | What to put there |
| --- | --- |
| `VELVET_VERSION` | The release to run. For example, set `v0.7.0-beta.1`. Check the [release notes](https://github.com/Velvet-Project/velvet/releases) for a newer release. |
| `VELVET_MEDIA_PATH` | The folder with your videos, for example `/srv/media`. It must already exist. Velvet sees it as `/media`, read-only. |
| `VELVET_DATA_PATH` | Where Velvet keeps thumbnails, backups, plugin data and the bundled database, for example `/srv/velvet/data`. Keep this directory even with external PostgreSQL. |
| `PUID` and `PGID` | The user and group ID Velvet runs as. That user must be able to read your media. `id -u` and `id -g` print yours. |
| `VELVET_PUBLIC_URL` | Keep `http://127.0.0.1:13000` for local use. For remote access enter the public HTTPS address, for example `https://velvet.example.com`, without a path or trailing slash. |

Use absolute paths (starting with `/`), and keep the media and data folders apart: neither may be
inside the other. See [the full settings template](../deploy/compose/.env.example) for optional settings.

### 4. Set up sign-in

In `.env`, enter your administrator password between the single quotes in
`VELVET_ADMIN_PASSWORD=''`. Use 12–1024 printable bytes. Keep the quotes so Compose treats
characters like `$` and `#` literally. You can change `VELVET_ADMIN_USERNAME` from `admin`.
For OIDC only, leave **both** administrator fields empty and configure the three OIDC settings below.

This account has full access to the server. There is no local registration or password reset service.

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

### 5. Choose how to reach Web

**On this machine**, keep the loopback settings from step 2 and leave
`VELVET_WEB_BEHIND_PROXY` blank. After startup, open `http://127.0.0.1:13000` in a browser
on the server or forward that port over SSH. This keeps Web off the public network.

**For other devices**, change `VELVET_PUBLIC_URL` to your HTTPS address and update
the existing `COMPOSE_FILE` line in `.env`. Choose one proxy setup below.

| Your proxy runs... | Settings in `.env` | Point the proxy at |
| --- | --- | --- |
| in Docker (for example a Traefik or Caddy container) | `COMPOSE_FILE=compose.yaml:compose.proxy.yaml` and `VELVET_PROXY_NETWORK=<the proxy's Docker network>` | `velvet-web:3000` |
| directly on the server (for example nginx) | `COMPOSE_FILE=compose.yaml:compose.loopback.yaml` | `http://127.0.0.1:13000` |

For either proxy setup also set `VELVET_WEB_BEHIND_PROXY=true`, so Velvet trusts the client addresses and
HTTPS information your proxy passes on. The proxy handles HTTPS; between the proxy and Velvet the
traffic is plain HTTP. `docker network ls` lists the network names.

**With nginx**, also put `large_client_header_buffers 4 32k;` in the `server` block. Without it, scene
lists and search fail for anyone who hides more than about 150 items (210 over HTTP/2), blocked and
watched ones together. When several sites share an address, nginx may take this value from the default
server instead: put the line in the `http` block, which covers them all.

With the Docker option, keep only the proxy on that network: anything on it can reach the web app
directly.
[Reverse proxies and client addresses](../deploy/compose/README.md#client-addresses-behind-a-proxy-or-cdn)
has ready-made Traefik and nginx settings, and covers CDNs and shared networks.

#### Plain HTTP on your own network

HTTPS is recommended. Without it, browsers on a network you trust can still use Velvet 0.6 or newer.
Reserve a fixed address for the server in your router: if it changes, Web cannot start. With
`192.168.1.20` as that address, set:

```sh
COMPOSE_FILE=compose.yaml:compose.lan.yaml
VELVET_WEB_LAN_ADDRESS=192.168.1.20
VELVET_PUBLIC_URL=http://192.168.1.20:13000
```

Leave `VELVET_WEB_BEHIND_PROXY` and `VELVET_WEB_TRUSTED_PROXIES` blank, then open `http://192.168.1.20:13000` on the other
device and on the server itself; `127.0.0.1` no longer works.

**Passwords, sessions and video travel unencrypted**, and anyone on that network can read them. Never
do this for a server that can be reached from the internet. Docker opens the port even when a host
firewall such as `ufw` blocks it.

- **The Android and Apple apps need HTTPS.** Plain HTTP from another device works in browsers only.
- An identity provider must itself use HTTPS and accept an `http://` redirect address. Some refuse it.
- Browsers keep some features for HTTPS: pasting a cover image from the clipboard, installing
  Velvet as an app, and VR in the browser.
- If you later open the same host name over HTTPS, browsers remember it and may refuse plain HTTP for
  that name for a year. Names below it and IP addresses are not affected.

### Optional external PostgreSQL

Velvet starts PostgreSQL by default. For an external database, use PostgreSQL 15 or newer.
If it runs in a container, give it 1 GiB of shared memory to support concurrent searches.
See [external PostgreSQL](../apps/server/docs/deployment.md#using-an-external-postgresql)
for the container setting and certificate checks.

To use an external database with this checkout,
append `:compose.external-postgres.yaml` to `COMPOSE_FILE` in `.env`. Set
`VELVET_DATABASE_DSN` and replace the generated `VELVET_POSTGRES_PASSWORD` with the
database role’s password. Use the [full Compose stack and matching overlay](../deploy/compose/README.md#external-postgresql).
The compact website example has different volumes and services.

For a private certificate authority, install its public certificate as described in
the linked guide. With Python 3 on the Docker host, check the certificate before cutover.

```sh
./preflight.sh --check-postgres-tls
docker compose config --services
```

Confirm that the certificate matches and `postgres` is absent from the service list.
For an existing installation, stop writes, transfer the database separately and keep the
old database offline until library counts and playback match.

### 6. Start Velvet

```sh
./preflight.sh && docker compose up -d --wait
```

Preflight checks the settings. Compose fetches missing images and waits for healthy services.
Keep the same `.env` on restarts and upgrades.

**Store a separate protected copy of `.env`.** It contains the administrator password in
plain text and the keys to encrypted backups, provider credentials and personal sync data.
Never post it in support requests. If credentials are missing on an existing installation,
restore the original file. Generating replacement keys cannot recover encrypted data.

`docker compose ps` shows the containers; `docker compose logs velvet-server velvet-web` shows
their logs. Run every `docker compose` command from `deploy/compose`.

### 7. Open Velvet and add your media

1. Open the address you set as `VELVET_PUBLIC_URL`, by default `http://127.0.0.1:13000` on the server,
   and sign in as an administrator.
2. Velvet offers its **first-run plugin setup**: the recommended plugins (including the metadata
   providers) are preselected, and nothing is installed until you confirm. You can also choose
   **Later** and install them from **Administration → Plugins**.
3. Open **Administration** from the **Quick Settings** menu. A new server has one library,
   **Main Library**. Each media folder you add becomes a location in it.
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

**Scenes** and **Films** are separate views of your library. Each page shows only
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
(step 7). **Films** works without TMDB. Configure the TMDB plugin in your library
and confirm its terms. Scene lookups require a title classified as a film.

With TMDB plugin 0.1.7 or later and outbound access enabled, **Full refresh** searches
TMDB once by name for each newly added performer without a TMDB link. An explicit
library metadata refresh with TMDB selected also searches unlinked performers, including
under **On interest**. To look up just one person, search by name or person ID in the
performer editor. Name matches always go to Match Review, even a single exact match.
If the installed plugin supports only films, queued performer searches wait for
the plugin upgrade. Film lookups can continue during the wait.

Under **Full refresh**, linked performers refresh by ID on a recurring schedule,
including performers identified later through film credits. A cast name or alias
cannot add a different TMDB person ID or restore a match you rejected.
If a performer already has multiple active IDs on the same TMDB connection,
automatic lookups pause until exactly one is approved in Match Review.
Approving an existing ID keeps the other links and film credits intact.
Opening a performer page or playing a scene never triggers a TMDB performer lookup.
Reconnecting credentials alone does not start a library search.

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

The User Data plugin supports browser-only use. The OpenSSL block creates a separate Core key for
optional cross-device sync on versions that support encrypted storage. An administrator must
select server storage and accept the hosting warning in **Administration → Plugins → User Data → Data storage**.
Each person can then choose **Settings → Privacy → Sync across devices → Enable sync**.
Signing in with the same account on another browser is enough. Each person can stop sync
everywhere and can separately erase their plugin data. Existing backups and local copies may remain.

On versions with encrypted personal sync, `VELVET_USER_DATA_KEY` protects synced records.
Older releases need an upgrade to encrypt stored records. A person who controls the running
host can still read them.
See [personal sync and recovery](../apps/server/docs/user-data-privacy.md) before upgrading or rotating keys.

## Bundled PostgreSQL upgrade from Alpine to Debian

Fresh installations and external PostgreSQL deployments can skip the database migration.
Check the helper pin even when PostgreSQL runs externally. Old `VELVET_INIT_IMAGE` and
`VELVET_POSTGRES_IMAGE` overrides can keep pulling Alpine. Use the new release defaults,
or regenerate the matching offline bundle and its image settings.

Both images run PostgreSQL 17. Alpine and Debian can sort text differently even with the same
locale name. Reusing a physical data directory can leave indexes in the wrong order. The new
entrypoint checks for the old Alpine owner's UID 70 before changing ownership. Custom ownership
can hide that signal. If you used the Alpine image, migrate even if the check stays silent.
[PostgreSQL explains the collation risk](https://www.postgresql.org/docs/17/sql-altercollation.html).

For the default bundled database, follow the steps below. Test them on an isolated copy first if
you can. You need free space for a second copy of the database and an export.

Run everything from `deploy/compose` in one terminal, one block at a time. Stop if a block ends
with an error. If you changed the database user or name, use yours. If your installation has
extra database roles, create them again before the import in step 7.

Set two folders first: your own `VELVET_DATA_PATH`, and a new folder for your way back. Keep the
new one outside your media and data folders, but on the same disk as your data folder if you can:

```sh
data="/srv/velvet/data"
old="/srv/velvet/before-0.7"
```

1. Stop the web app and server, and anything else that writes to the database. The database keeps
   running:

   ```sh
   docker compose stop velvet-web velvet-server
   ```

2. **Only for small libraries:** take an encrypted backup. Skip this step if you have more than about
   5,000 scenes, a large number of images, or less than 6 GB of free memory: the backup holds the whole
   database in memory. The copies from the next steps are your way back, with or without it. It needs
   `VELVET_BACKUP_ENCRYPTION_KEY` in `.env`:

   ```sh
   docker compose run --rm velvet-server backup create 00000000-0000-4000-8000-000000000001 --encrypt
   ```

   If this backup fails, leave it out and go on with step 3. Your installation has not changed.

3. Copy your settings and plugin data. They belong to different users, so this needs `sudo`:

   ```sh
   : "${data:?set data and old first}" "${old:?set data and old first}" &&
     sudo mkdir -m 700 "$old" &&
     sudo chown "$(id -u):$(id -g)" "$old" &&
     cp -p .env "$old/env" &&
     sudo cp -a "$data/extensions" "$old/extensions"
   ```

4. Export the database and count its rows. Go on only if you see `Export is fine`:

   ```sh
   : "${old:?set data and old first}" && test ! -e "$old/postgres" &&
     printf '%s\n' "SELECT format('SELECT %L, count(*) FROM %I.%I', tablename, schemaname, tablename) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema') ORDER BY 1 \gexec" > "$old/count.sql" &&
     docker compose exec -T postgres pg_dump -U velvet -d velvet -Fc > "$old/velvet.dump" &&
     docker compose exec -T postgres pg_restore --list < "$old/velvet.dump" > /dev/null &&
     docker compose exec -T postgres psql -U velvet -d velvet -At < "$old/count.sql" > "$old/rows-before.txt" &&
     echo "Export is fine"
   ```

5. Stop the database, move its folder aside and make an empty one. Go on only if you see
   `Database moved`:

   ```sh
   : "${data:?set data and old first}" "${old:?set data and old first}" &&
     test ! -e "$old/postgres" &&
     docker compose stop postgres &&
     sudo mv "$data/postgres" "$old/postgres" &&
     sudo mkdir "$data/postgres" &&
     echo "Database moved"
   ```

6. Fetch the release tag and switch to its Compose files. Save any local changes first.

   ```sh
   git fetch origin tag v0.7.0-beta.1 &&
     git checkout --detach v0.7.0-beta.1
   ```

   Check image overrides in `.env` and Compose overrides before starting any services.
   Update the server, web app and any [remote workers](../apps/server/docs/remote-transcoding.md)
   to the same release. Workers need protocol 4 to receive jobs.

   Then set the version and add the new key for sync. Keep a copy of the key with your other keys:

   ```sh
   sed -i 's/^VELVET_VERSION=.*/VELVET_VERSION=v0.7.0-beta.1/' .env &&
     { grep -q '^VELVET_USER_DATA_KEY=.' .env ||
       printf '\nVELVET_USER_DATA_KEY=%s\n' "$(openssl rand -base64 32)" >> .env; } &&
     grep -E '^VELVET_(VERSION|USER_DATA_KEY)=.' .env | cut -d= -f1
   ```

   You should see one line for each. If one is missing, add it by hand before you go on.

7. Start the new, empty database:

   ```sh
   docker compose up -d --wait postgres
   ```

   Then import and compare the rows. Go on only if you see `Import is complete`:

   ```sh
   docker compose exec -T postgres pg_restore -U velvet -d velvet --single-transaction --exit-on-error < "$old/velvet.dump" &&
     docker compose exec -T postgres psql -U velvet -d velvet -v ON_ERROR_STOP=1 -c 'ANALYZE' &&
     docker compose exec -T postgres psql -U velvet -d velvet -At < "$old/count.sql" > "$old/rows-after.txt" &&
     diff "$old/rows-before.txt" "$old/rows-after.txt" &&
     echo "Import is complete"
   ```

8. Check that the right disk is mounted and that `data` still matches
   `VELVET_DATA_PATH` in `.env`. For **bundled PostgreSQL only**, confirm that
   `sudo cat "$data/postgres/PG_VERSION"` prints `17`. If the file is missing or the
   version differs, stop here and check the disk and path before running preflight.

   Start Velvet, then check your library, search and playback. If the library opens
   empty, [stop and check the data disk](#if-the-library-opens-empty).

   ```sh
   ./preflight.sh && docker compose pull && docker compose up -d --wait
   ```

**If a step fails:**

If you see `set data and old first`, set the two folders and run the block again. Otherwise:

- **Before you see `Database moved` or `Database copied`,** run `sudo ls "$data/postgres/PG_VERSION"`.
  If it shows the file, your database is still in its place and your installation has not changed.
  Run `docker compose up -d --wait` to go on with the old version. Before you try again, choose a
  new folder for `old` with enough space. If it does not show the file, run the remaining commands
  of step 5. If the old version does not start because files are missing, or the `mkdir` in
  step 5 says `File exists`, [go back](release-0.7.0.md#before-you-update): the complete database
  is in `old`.
- **After that,** fix the cause, then run the failed command and the ones after it, not the whole
  block. If the import in step 7 failed, you can run its block again. If you cannot fix it,
  [go back](release-0.7.0.md#before-you-update).

With an external database, nothing has changed until step 6.

Keep the `before-0.7` folder until you are sure you will not go back. It holds your old keys and
an unencrypted copy of the database. Then delete it.
To go back, see the [release notes](release-0.7.0.md#before-you-update).

For a source installation, select a fresh named volume for the `postgres` service instead of
step 5, and keep the old volume and the other services' data.

For an isolated demo, use a fresh demo project, data path and database volume with the synthetic
corpus. Never load a customer dump into the demo.

## Later updates

If your bundled database runs Alpine, follow the [PostgreSQL migration](#bundled-postgresql-upgrade-from-alpine-to-debian)
instead. It includes the whole update.

These steps are for an installation you already use. First-time setup and Stash imports do not
use the Velvet restore workflow.

1. Back up (next section) and read the new release's notes. Before the first encrypted sync upgrade,
   also take a protected offline snapshot of the extension root and database. Older servers cannot
   open the migrated storage. Keep the matching keys separately. To roll back, restore
   the pre-upgrade database and extension root together, including hidden files, with the
   original version and its settings. Test this on an isolated copy first.
2. From the directory containing your `velvet` checkout, run the following commands.
   Replace `v0.7.0-beta.1` with the release tag you want, including the leading `v`.

   ```sh
   cd velvet &&
     version=v0.7.0-beta.1 &&
     git fetch origin tag "$version" &&
     git checkout --detach "$version"
   ```

   Stop if any command fails. Set `VELVET_VERSION` in `deploy/compose/.env` to the
   same tag on the server and all workers. Check any image overrides too.
3. Preserve all existing keys. If the release requires a new key, check the release notes first.
   `scripts/generate-secrets.sh` explicitly fills **all** empty secret settings, including optional
   ones. Only use it after confirming none of your existing keys are missing.
4. Check that the correct disk is mounted and that `VELVET_DATA_PATH` in
   `deploy/compose/.env` points to your existing data. For **bundled PostgreSQL only**,
   replace the example path below with that value. Stop if the file is missing or the
   version differs from your installed PostgreSQL major version.

   ```sh
   data="/srv/velvet/data"
   sudo cat "$data/postgres/PG_VERSION"
   ```

5. From the `velvet` checkout, start the new version and check your library.

   ```sh
   cd deploy/compose &&
     ./preflight.sh &&
     docker compose pull &&
     docker compose up -d --wait
   ```

### If the library opens empty

After an update or restart, **stop the stack** with
`docker compose stop` from `deploy/compose`. Check the mount and `VELVET_DATA_PATH`
before you scan, import or restore anything. A missing disk or a typo can cause
Compose to create fresh folders and PostgreSQL to initialize an empty database.
For an external database, also verify that the connection points to the right database.

## Backups and restore

Create your first Velvet backup after setting up or importing your library. It protects the
Velvet information you have built; it is not a prerequisite for getting started or an import
format for Stash.

A backup holds the database, the catalog, and eligible installed plugins with their data.
Core requires `--encrypt` when an installed User Data plugin holds files, even when disabled.
Save the matching `VELVET_USER_DATA_KEY` separately for recovery. The backup does not
hold your media, Velvet-managed originals (add `--include-managed-media`), the thumbnails and
previews (Velvet makes them again), problem reports, or sensitive plugin data such as People
Identification's, which has its own protected export.

**This backup is for small libraries.** It holds the whole database in memory: in our tests with
generated libraries about 1 GB for every 1,000 to 2,500 scenes. It also stops with `database changed while the backup snapshot was
created` if the server changes anything meanwhile, so stop the web app and server first, and start
them again afterward. Check that it really finishes, above all if you run it on a schedule: the newest
entry of `backup list` with the same long ID must say `completed`. Expect a restore to need at least as
much memory.

From `deploy/compose`:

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

**For a larger library,** set the two folders and follow steps 1, 3 and 4 of the
[update from Alpine](#bundled-postgresql-upgrade-from-alpine-to-debian), with a new folder for `old`
each time. Then copy the originals that Velvet cannot make again, and start Velvet:

```sh
: "${data:?set data and old first}" "${old:?set data and old first}" &&
  { ! sudo test -d "$data/velvet" || sudo cp -a "$data/velvet" "$old/velvet"; } &&
  docker compose up -d --wait
```

The new folder holds your keys and an unencrypted export of the database, so protect it. With an
external database, make the export with your own tools instead of step 4. Do not copy the `postgres`
folder while the database is running: that copy can be unusable. This guide does not describe yet how
to bring such a copy back. Try it on a separate installation before you rely on it.

## Other ways to install

Both cover Velvet Server only (not the web app):

- [Offline bundle](../apps/server/docs/deployment.md#offline-installation-and-upgrade): every image
  in one archive, for a server without internet access.
- [Direct Linux install](../apps/server/deploy/systemd/README.md): the server binary under systemd,
  without containers.
