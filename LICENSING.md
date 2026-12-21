# Velvet licensing

Copyright 2026 Velvet Project contributors.

Velvet uses a path-based licensing model. A more specific entry in this table overrides the
repository default. An SPDX identifier names the controlling license; the complete legal texts
are in [`LICENSE`](LICENSE) and [`apps/server/LICENSES/`](apps/server/LICENSES/).

| Material | License |
| --- | --- |
| Everything not listed below, including the server (`apps/server`) and the Web app and gateway (`apps/web`) | `AGPL-3.0-only` ([`LICENSE`](LICENSE)) |
| `apps/server/api/**` (the OpenAPI specification and its shared fixtures) | `Apache-2.0` |
| `apps/server/sdk/**` (the TypeScript, Swift and Kotlin SDKs, their generators and fixtures) | `Apache-2.0` |
| `apps/server/examples/**` | `Apache-2.0` |
| `docs/**`, `apps/server/docs/**`, `apps/web/docs/**` (project-written documentation) | `CC-BY-4.0` |
| `apps/server/demo/corpus/**` (project-made fixtures and captions) | `CC0-1.0` |
| `apps/server/demo/corpus/media/flat/Big_Buck_Bunny_720p_30s.mp4` (Blender Foundation, see the corpus `LICENSE.md`) | `CC-BY-3.0` |
| Third-party components (see below) | their own licenses |

[`apps/server/LICENSING.md`](apps/server/LICENSING.md) states the same model for paths inside
`apps/server`.

For CC BY documentation, a suitable attribution is: "Velvet documentation, copyright Velvet
Project contributors," with a link to the source repository and an indication of changes.

## What the AGPL covers

The AGPL applies to the server and the Web app and to modifications of them, including when a
modified version is used to provide a service over a network. It does not change the license of a
separate work that talks to Velvet only through the documented API or the extension protocol. The
Apache-licensed specification, SDKs and examples exist so that independent clients and extensions
can be built without inheriting the application's license.

First-party plugins are licensed `AGPL-3.0-only` in their own repository. Installing a plugin
does not change the license of Velvet or of another plugin.

## Third-party components

Third-party and generated dependencies, vendored material, toolchains, container base images and
the packaged FFmpeg build stay under their own licenses and notices; including them does not
relicense them. In particular:

- **FFmpeg, the libraries it links and the GPU runtimes**: the server image's base,
  [velvet-base](https://github.com/Velvet-Project/velvet-base), records them in its `media/NOTICE.md`
  and the texts under `media/licenses/`. The server image carries them under
  `/usr/share/licenses/velvet-server/`.
- **npm and Go dependencies**: their own license files, as listed by `apps/web/package-lock.json`,
  `apps/server/go.sum` and the SBOMs each release attaches.
- **Site icons** under `apps/web/public/site-icons/`
  ([`SOURCES.md`](apps/web/public/site-icons/SOURCES.md)) belong to their respective owners.

## Contributions

Contributors submit their work under the terms for each path above and keep their copyright.
The [Contributor License Agreement](CLA.md) also lets Velvet Project LLC distribute
covered contributions under other terms, including commercial ones. Third-party materials
keep their own licenses. See [how to sign on GitHub](CONTRIBUTING.md#licensing-of-contributions).

This policy describes the project's licensing intent; it is not legal advice.
