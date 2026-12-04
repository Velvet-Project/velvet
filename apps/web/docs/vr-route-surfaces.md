# VR route surfaces

Velvet Web serves headsets through two protocol routes and one client app route.

## Current routes

| Route           | Status           | Purpose                                                                                                                             |
| --------------- | ---------------- | ----------------------------------------------------------------------------------------------------------------------------------- |
| `/deovr`        | Protocol surface | DeoVR-compatible API, the browser handoff to the DeoVR app, and the grant-sealed media both apps play.                              |
| `/heresphere`   | Protocol surface | HereSphere JSON API version 1: lists, video data, favorite write-back and playback events; its media links are `/deovr/m/...` URLs. |
| `/apps/<slug>/` | Client app       | The VR Hub, a first-party client plugin, when installed and enabled; reads `/api/headset/v1`.                                       |

VR playback goes through the DeoVR or HereSphere app; Web serves both routes only with
`VR_ENABLED=true` and `VELVET_SERVER_CATALOG_TOKEN`. The VR Hub runs in the headset browser
only as an enabled client plugin at `/apps/<slug>/` (see [client apps](client-apps.md)).
It needs `VELVET_DEVICE_TOKEN_SECRET` in production, like the player routes, and
`VELVET_PROTOCOL_SERVICE_TOKEN`; without it an enabled plugin answers `plugin_disabled`. The
Hub's JSON API is described in [headset API v1](headset-api-v1.md).

To check either route from the command line, see [the headset client](agents/headset-client.md).

## Removed addresses

These addresses, and anything below them, open Home:

- the Big Screen TV browser surface: `/bigscreen`, `/bigscreen/scene/:id`, `/bigscreen-landing`
  and `/tv`. TVs use the native Android TV and Apple TV apps;
- the headset entry pages: `/vr`, `/vr-landing` (headset landing page)
  and `/vr/scene/:id` (headset scene player);
- the in-browser VR hub: `/hub`.

Do not add new routes under these addresses.

## Feature placement

- Downloads for headset users belong on the standard scene page (`/scene/:id`), as for every browser.
- DeoVR protocol behavior belongs under `/deovr` and its handoff helpers.
- HereSphere protocol behavior belongs under `/heresphere`.
- What both apps show (lists, frames, availability, media) belongs in the neutral headset modules
  (`headset-library.js`, `headset-presentation.js`, `headset-media.js`).
