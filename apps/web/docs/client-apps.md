# Client apps

Web serves enabled, official client plugins from Core at `/apps/<slug>/`. The list is at
`/api/client-apps`.

- Only a signed-in browser session can open them. Device tokens are never accepted.
- `/apps/*` responses use their own Content Security Policy, which also allows WebAssembly
  compilation. The rest of Web keeps its policy.
- Turning a plugin off takes effect within 2 seconds, and its cached files stop being served.
- Every file is checked against its SHA-256 from Core before it is served.
- A `webxr-player-v1` app is served only when `VR_ENABLED=true` and the headset catalog is set up.
- A reverse proxy must not send a `Permissions-Policy` that blocks `xr-spatial-tracking`.
