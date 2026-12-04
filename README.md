<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/velvet-wordmark-dark.svg">
    <img src="docs/assets/velvet-wordmark-light.svg" alt="Velvet" width="460">
  </picture>
</p>

<p align="center"><strong>A plush home for the media you already own.</strong></p>

<p align="center">
  <a href="docs/install.md">Install</a> ·
  <a href="#what-you-get">Features</a> ·
  <a href="#help-and-feedback">Help</a> ·
  <a href="LICENSING.md">License</a>
</p>

---

Velvet is a personal media app for your own video library. Run it on your server, point it at
your folders, and it turns a pile of files into a library you actually want to browse: artwork,
details, search that finds things, and playback in any modern browser.

There's no Velvet account and no Velvet cloud. Your library stays on your disks, and the standard
install mounts it read-only.

**Status: early pre-release (`v0.2.0-beta.1`).** Expect rough edges, and upgrades that sometimes need a
manual step. Testers are very welcome: see [Help and feedback](#help-and-feedback).

> **Built with AI tools.** We use them on purpose, and so can you. A maintainer approves every
> change; you're responsible for every line you submit. We may decline any pull request. See
> [AI tools](CONTRIBUTING.md#ai-tools).

## What you get

- **It knows your files.** Each video gets a fingerprint (pHash and OSHash, matching Stash's
  values; MD5 optional), so renaming or moving a file doesn't lose its details.
- **It does the homework.** Metadata plugins fill in titles, people, studios and tags from the
  providers you choose, using your own API keys.
- **It finds things.** Browse and search scenes, performers, studios, tags and galleries. Save
  searches, build playlists, pick favorites, get recommendations, and pick up where you left off.
- **It plays almost anything.** Video the device can handle plays without re-encoding. When it
  can't, Velvet converts on the fly, picks the best version you have, and steps down gracefully on
  a slow network.
- **It can put your GPU to work, carefully.** Optional hardware acceleration (NVIDIA, AMD, Intel,
  ARM or Apple), used only after Velvet has proved it works, with the CPU as the fallback.
- **It keeps the door locked.** People sign in through your own identity provider, as
  administrators or viewers. Velvet stores no passwords.
- **It plays well with others.** Import from Stash, add providers with plugins, and, if you turn
  it on, serve VR headsets through DeoVR.
- **It packs its own bags.** One command makes an encrypted backup of your database, catalog and
  plugins. See [backups](docs/install.md#backups-and-restore) for what to copy alongside it.

## How it fits together

The standard install runs four containers with Docker Compose. Docker downloads ready-built images
for amd64 and arm64, so there's nothing to compile.

| Container | What it does |
| --- | --- |
| `velvet-server` | The core: scans your media, keeps the catalog, fetches details and plays video. |
| `velvet-web` | The web app people open in a browser. It handles sign-in and is the only part your reverse proxy talks to. |
| `postgres` | PostgreSQL, which holds the catalog. |
| `valkey` | Valkey, a fast memory store for caches and sign-in sessions. |

A short-lived `data-init` container prepares the data folders on first start and exits. Only the
web app is reachable from outside; the rest stay on a private network.

## Quick start

You need a Linux server with Docker Compose, a folder of media, an OIDC sign-in provider (the install
guide covers six), and a reverse proxy with HTTPS.

```sh
git clone https://github.com/Velvet-Project/velvet.git
cd velvet
scripts/generate-secrets.sh    # creates deploy/compose/.env with fresh secrets
# edit deploy/compose/.env: media and data paths, public URL, sign-in, proxy
# (and create the sign-in client in your OIDC provider: install guide steps 3-5)
cd deploy/compose
./preflight.sh && docker compose pull && docker compose up -d --wait
```

Then open your address, sign in as an administrator, add a media folder and press **Scan**.

The [install guide](docs/install.md) walks through every step, plus GPUs, upgrades and backups.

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
| [`docs`](docs) | The install guide, plus CI, operations and performance notes. |
| [`scripts`](scripts) | Repository checks, the secrets helper and dependency tooling. |

The native apps, the first-party plugins and the server image's media and runtime base
([velvet-base](https://github.com/Velvet-Project/velvet-base): FFmpeg and the GPU runtimes, pinned
by digest in `apps/server/Dockerfile`) live in their own repositories.
[CONTRIBUTING.md](CONTRIBUTING.md) explains how to build and test.

---

<p align="center"><sub>Velvet is a media player. It does not provide, host or distribute any
content. You're responsible for having the rights to what you add.</sub></p>
