<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/velvet-wordmark-dark.svg">
    <img src="docs/assets/velvet-wordmark-light.svg" alt="Velvet" width="460">
  </picture>
</p>

<p align="center"><strong>A plush home for the media you already own.</strong></p>

<p align="center">
  <a href="docs/install.md">Install</a> ·
  <a href="#make-yourself-at-home">Features</a> ·
  <a href="#help-and-feedback">Help</a> ·
  <a href="LICENSING.md">License</a>
</p>

---

Velvet brings your video library together. Browse your collection with artwork and details,
find something to watch, and pick up where you left off.

There's no Velvet account and no Velvet cloud. Your library stays on your disks, and the standard
install mounts it read-only.

**Velvet is in beta as we prepare for 1.0.0.** Read the [0.7.0-beta.1 upgrade notes](docs/release-0.7.0.md) before updating an existing installation.
Downloads are on the [releases page](https://github.com/Velvet-Project/velvet/releases).

> **Built with AI tools.** We use them on purpose, and so can you. A maintainer approves every
> change; you're responsible for every line you submit. We may decline any pull request. See
> [AI tools](CONTRIBUTING.md#ai-tools).

## Make yourself at home

- Browse videos, people, studios, tags and galleries in one place.
- Fill in missing artwork and details with the providers you choose.
- Save searches, build playlists, mark favorites and continue watching across devices.
- Play in your browser, with video conversion when your device needs it.
- Bring your existing collection over from Stash without changing its files or installation.
- Add plugins and optional VR playback as you need them.

## Get started

Velvet runs on your own Linux server with Docker. You can sign in with one administrator account.
For more people, add a sign-in provider; for access from outside your network, an HTTPS address. The
[install guide](docs/install.md) walks through the setup.

1. [Install Velvet](docs/install.md) and sign in.
2. Add the folders that hold your videos.
3. Scan your collection, or [bring it over from Stash](apps/server/docs/stash-import.md).

You start with a new Velvet library. No previous Velvet installation or backup is needed.
Once your library is set up, you can [back it up](docs/install.md#backups-and-restore).

## Help and feedback

- **Bugs, questions and ideas:** [open an issue](https://github.com/Velvet-Project/velvet/issues/new/choose)
  and pick the **Bug report**, **Question** or **Feature request** form. Leave out file names,
  paths, addresses and credentials.
- **Security problems:** report them privately, never in a public issue. See
  [SECURITY.md](SECURITY.md).
- **Contributing:** [Who can open a pull request and how to sign on GitHub](CONTRIBUTING.md).

## License

Velvet Server and the web app are licensed `AGPL-3.0-only`. The API specification and the SDKs are
`Apache-2.0`, so you can build your own clients and plugins under any license. The documentation
is `CC-BY-4.0`, and bundled third-party parts, such as FFmpeg, keep their own licenses.
[LICENSING.md](LICENSING.md) has the details.

## For developers

This repository holds [Velvet Server](apps/server), the [web app](apps/web) and the
[Docker setup](deploy/compose/README.md). Native apps, first-party plugins and the
[media runtime](https://github.com/Velvet-Project/velvet-base) have their own repositories.
See [CONTRIBUTING.md](CONTRIBUTING.md) for building and testing.

---

<p align="center"><sub>Velvet is a media player. It does not provide, host or distribute any
content. You're responsible for having the rights to what you add.</sub></p>
