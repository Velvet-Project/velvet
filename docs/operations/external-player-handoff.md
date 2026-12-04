# Optional external-player handoff

Velvet Core provides a generic, authenticated external-player handoff. Protocol-specific
capabilities and descriptors belong to independently installed plugins. The first adapter is
`app.velvetproject.protocol.deovr` in the separate `velvet-plugins` repository.

## Enablement

1. Deploy compatible Server and Web builds together. Keep Server internal; do not publish 8080.
2. Set `VELVET_EXTERNAL_PLAYBACK_PUBLIC_ORIGIN` on Server to the exact public HTTPS Velvet
   origin, for example `https://velvet.example.org`. Blank disables discovery. Neither request
   Host nor forwarded headers can override it.
3. Select the optional plugin's source and exact version through `POST /api/v1/plugins/install`.
   Server verifies the index SHA-256, package envelope digest, manifest and compatibility before
   staging it for review. For an unlisted build, upload through `POST /api/v1/extensions` with
   `acknowledgeUnlistedSource: true`. Explicitly activate the reviewed digest with `tasks:run`;
   installation alone does not permit execution. See the Server extension documentation for
   source management and download limits.
4. Allow external playback and the requested theater/immersive mode for the viewer and the
   `protocol` device class. Browser policy also controls whether Web offers the action.
5. Disable caching for `/api/v1/playback-grants/*` and `/api/v1/timed-action-links/*`. Exclude
   request URIs, query strings, response bodies, and Referer headers from proxy, CDN, and APM logs.
   Web proxies GET/HEAD before logging, stripping cookies and authorization. Core logs route templates.
6. From a compatible scene, choose **Play in DeoVR**, then **Open DeoVR**. The second click is
   intentional: a real user-initiated scheme link is more reliable than navigating after an
   asynchronous request.

Regular Web playback remains available. No provider key, OIDC token, cookie, filesystem path,
or general catalog capability is handed to the external player.

## Lifetime and stop behavior

A random 256-bit capability grants repeatable descriptor reads and GET/HEAD byte-range access
to exactly one selected scene rendition. Core rechecks plugin revision, policy, source
availability and catalog blob identity on requests; media delivery also checks the opened
file's size and modification time against inventory. Links are private/no-store.

Grants last the movie duration plus 30 minutes, with a one-hour minimum and six-hour maximum.
They are memory-only and bounded to four per viewer and 1,024 per process. They are **not**
browser HLS sessions: browser unmount/navigation must not cancel native playback. Explicit
**Stop external playback** revokes the viewer's active grant; when there are several, **Stop all
external playback** revokes all of their active grants. Non-secret owner-only handles are
rediscovered after navigation or reload, so Stop does not depend on storing capability URLs.
Creation, handle discovery and revocation require an OIDC viewer; a device token cannot manage
viewer grants even when its subject has the same text. Server restart, plugin disable,
re-enable/update or policy restriction invalidates links; launch again from the scene page.
Web logout does not terminate an already issued native lease. An already open HTTP response
may finish after revocation; subsequent requests fail closed. Multi-replica deployments need
sticky routing or a future shared grant store; currently a grant belongs to one Server process.

Do not share or persist launch URLs: anyone holding the capability can read that rendition
until it expires or is revoked. Copying it does not authorize another scene or API endpoint.

## Compatibility and release acceptance

Initial support is direct MP4, H.264/HEVC, AAC/MP3, flat rectilinear or equirectangular 180/360,
mono or left-first SBS/TB. Custom rendering/transforms and conversion-required files are
rejected with Web playback as fallback. No HLS packaging or native watch-progress callbacks
are implied. User-data remains a separate opt-in plugin.
Flat stereo also requires the protocol's immersive/stereo capability policy; it still uses a
flat screen in DeoVR. Nonstandard equirectangular angular bounds are rejected, not guessed.

Official launch format and descriptor documentation: <https://deovr.com/documentation>.
The device profile is a conservative integration declaration, not a measured hardware limit.

Before release, verify with the actual Quest-store DeoVR version:

- Installing the plugin alone shows no action; activation exposes the scene action.
- Sign in normally; launch a known flat scene and verify native theater, audio, duration,
  seeking and reopening. Validate VR180 SBS and VR360 TB geometry separately.
- Confirm unsupported files still work through normal Web playback.
- Revoke, disable/re-enable and restart: old descriptor/media links must return 404.
- Inspect sanitized outer-proxy logs for credential redaction without exporting live URLs.

Local HTTP and browser tests do not prove that a particular headset intercepts the custom
scheme or decodes the chosen file. Installing the plugin does not activate it.
