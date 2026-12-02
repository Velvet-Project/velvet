# Headset Hub and headset protocols

Status: approved design, not started. Date: 2026-12-01.

## Goal

Serve headset users through three clients from one server model:

| Client | Route | Status |
| --- | --- | --- |
| DeoVR app | `/deovr` (exists) | Required |
| HereSphere app | `/heresphere` (new) | Required |
| Velvet Headset Hub | `/apps/<slug>/` + `/api/headset/v1` (new) | Optional first-party client-plugin |

DeoVR and HereSphere are the primary headset clients until native apps ship in stores. Hub work must
never regress them.

## Non-goals

- No vendored third-party player code, assets, icons or text. The Hub is original code. A removed
  vendored player may be studied only to write a behavior inventory (see Build order); the Hub is
  built from that inventory, never from the vendored code.
- No routes under the removed `/vr`, `/vr-landing`, `/hub` or `/bigscreen` addresses. They keep
  redirecting to Home.
- No flat copy of the Hub. Web is the flat interface.
- No Vision Pro Safari target in v1.
- No `eval`, runtime external URLs, or WebAssembly from outside the signed package.

## Architecture

```
            headset library (format-neutral, Web)
  sections · browse · search · favorites · history · scene detail
  projection table · immersive playback (Core grants and policy)
         ┌──────────────────┼───────────────────┐
   DeoVR encoder     HereSphere encoder     Velvet encoder
      /deovr           /heresphere         /api/headset/v1
         │                  │                   │
     DeoVR app        HereSphere app      Hub client-plugin
```

- The neutral layer owns section definitions (moved out of `deovr-library-tabs.js`), browse and
  search (`protocol-browse-catalog.js`), and the presentation-to-render table (moved out of
  `deovr-transform.js`). Remove the duplicate helpers between `protocol-browse-catalog.js` and
  `protocol-browse-query.js` first.
- Encoders only format. They never call Core directly. A field one encoder needs is added to the
  neutral layer; other encoders ignore it.
- Content rules (discreet mode, category selection, frame covers, revoked players, policy limits)
  live in the neutral layer only. Clients display what they receive.
- Playback for every client goes through `immersive-playback.js`. DeoVR sends fixed device profiles;
  HereSphere and the Hub send measured limits.
- `/api/headset/v1` and `/heresphere` follow the same admin switch as `/deovr` (`VR_ENABLED`).

### HereSphere

- Write a HereSphere API reference (like `apps/web/docs/deovr-api-reference.md`) from HereSphere's
  published documentation before writing code.
- HereSphere can write ratings, favorites and tags. The encoder translates writes into user-data
  plugin calls under Core policy. It stores nothing.
- Interactive scripts connect to the existing `interactive` module.

## `webxr-player-v1` client-plugin contract

Package (`.vpkg`, `distribution: client-plugin`, `clientPluginContractRange: webxr-player-v1`):

- `client/` static files and `client-manifest.json`: per-file path, SHA-256 and content type; `slug`;
  required `/api/headset/v1` version.
- Signed through the existing plugin release flow.
- First-party only: Core refuses to enable the contract unless the package came from the official
  source and its Sigstore signature verified.
- Package lint (plugin CI) fails on inline scripts, `eval`, external URLs, any `.wasm` file or
  embedded WebAssembly module not listed in the manifest, or a `client/` total over 15 MB (set in
  the lint config).
- Fonts, any Draco/KTX2 decoders, and the WebXR input profiles for the target controllers (Quest
  Touch, Index, Vive, WMR, hands) are bundled. The full profile package (~100 MB) is not. A
  controller without a bundled profile gets a plain ray, never a CDN fetch.

Install and serving:

- Core verifies the signature, unpacks `client/`, checks every file against the manifest, and serves
  files read-only to Web while the plugin is enabled.
- Web adds one generic route, `/apps/:slug/*`: signed-in session required, files fetched from Core,
  cached by hash. Responses under `/apps/<slug>/` get Web's CSP plus `'wasm-unsafe-eval'` in
  `script-src`, needed by the UI toolkit's layout engine and font-atlas worker. Nothing else is
  relaxed, and the rest of Web keeps today's policy.
- Enable fails on a slug that clashes with an existing route (`api`, `deovr`, `heresphere`, `vr`, …)
  or an unsupported API version.
- Web lists enabled `webxr-player` plugins from Core: "Open VR Hub" when a headset is detected, and
  "Play in VR Hub" beside the DeoVR handoff on scene pages.
- Disable or uninstall: Core stops serving at once; `/apps/<slug>/` shows a turned-off page; an open
  session gets `plugin_disabled`, exits XR and shows the same message.

## Hub

Built on Meta's Immersive Web SDK 1.x at one pinned version; upgrades are separate tasks. Physics,
locomotion and grabbing off. A 1.1.0 starter built this way is 3.6 MB (~1.2 MB gzipped JS);
check whether a build-time font atlas removes the runtime font-atlas worker.

- Entry page: WebXR readiness (support, secure context, requested features) and **Enter VR**.
  IWSDK browser mode renders the same Hub on desktop for tests.
- Screens: Hub shell (sections, search, flat/180/360 filter, paged cards, dock); scene panel (poster
  or preview, title, cast, favorite, quality, related, Play, Open in DeoVR); player (play/pause,
  timeline with previews, skip, volume, quality, details, reset view, back). Panels are world-placed,
  never head-locked.
- Rendering: WebXR media layers for flat, SBS/TB, 180 and 360 equirect where supported; mesh
  fallback otherwise and for fisheye. Reversed eyes and unknown layouts are rejected.
- Device limits from `MediaCapabilities.decodingInfo` and display size.
- Input: IWSDK `InputComponent` over WebXR input profiles (Quest Touch, Index, Vive, WMR) and
  hand pinch rays.
- Progress and favorites through the user-data API. Lingui catalogs for Web's locales, US English;
  locale from `/api/headset/v1/session`. Velvet visual design only.

Targets: Quest Browser, other standalone headset browsers, PC VR through Chrome or Edge on Windows.

## Testing

- Before any refactor: golden tests of current `/deovr` responses per tab, scene type and device
  profile, from fixture data. The extraction keeps them byte-identical.
- HereSphere contract tests from its reference doc, including write-back and policy denials.
- One content-rule suite run against all three encoders.
- `headset-client` CLI with `deovr` and `heresphere` modes: sign in, walk the library, open scenes,
  issue byte-range requests, check projection fields. Runs in CI and as a post-deploy smoke test.
  Ships a short agent skill file.
- Loader tests: unsigned or third-party package, tampered file, slug clash, API mismatch, disable
  mid-session.
- Playwright loads the built Hub under Web's real `/apps/<slug>/` CSP and fails on any violation
  report. `server-security.test.js` keeps asserting that the rest of Web has no
  `'wasm-unsafe-eval'`.
- Hub: Playwright with the IWER emulator and software rendering in the Debian CI container. Enter
  XR, confirm the session, walk Hub → search → scene → play → back with screenshots and ECS
  snapshots. A separate job, triggered only by Hub or loader path changes.
- Release gates on hardware: DeoVR and HereSphere on a Quest against a deployed build (every
  release); Hub in Quest Browser with controllers and hands, and one Windows PC VR run. Other
  devices are recorded as tested or untested.

## Build order

1. DeoVR golden tests; extract the neutral layer.
2. HereSphere reference doc and encoder; `headset-client` CLI.
3. Behavior inventory from the old vendored player and our earlier Hub requirements (written by
   someone who does not then build the Hub from the vendored code).
4. `webxr-player-v1` contract, package lint, Core install path, Web loader, `/api/headset/v1`.
5. Hub.

Steps 1–2 ship value to headset users before the Hub exists.
