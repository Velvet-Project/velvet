# HTTP/3 rollout and the 1.0.0 release gate

Velvet 1.0.0 should support HTTP/3 at the public HTTPS endpoint. Operators can
keep HTTP/2. Every installation must continue to work over TCP when UDP is
blocked, the client lacks QUIC, or an operator disables HTTP/3.

## Release sequence

- **0.5.0** keeps the current Web gateway, Express version, sign-in paths and
  private Server. Prioritize playback, session isolation and catalog integrity.
  The example below is optional and requires no application or database change.
- **1.0.0** requires a tested HTTP/3 deployment, TCP fallback, authenticated
  playback checks and a high-bitrate VR comparison. Exercise browser and native
  clients. Record the actual protocol separately for API and media traffic.
  Keep the same frontend build usable with local and remote transcode workers.
- **Subsequent releases** move session ownership and browser authentication
  into Go, then retire the remaining Express routes incrementally. Validate
  identity, authorization, expiry, revocation and rollback at each step.
  An independently hosted frontend, including Cloudflare Workers, can follow
  once those boundaries are proven. Workers is outside the 0.5.0 and 1.0.0 gates.

## Deployment boundaries

| Model | Public path | Private path |
| --- | --- | --- |
| All-in-one | Client → TLS proxy → Web | Web → Server → local encoder |
| Distributed | Same origin and frontend build | Server schedules remote workers and authorizes media delivery |
| Independent frontend, future | Frontend serves the UI. Clients connect directly to a separately hosted Server for authorized media. | Server controls access to the library and workers |

Enable HTTP/3 separately at each public origin that actually serves bytes.
An HTTP/3 frontend connection proves nothing about a separate media origin
or the worker transport. Keep the frontend independent of machine addresses.
Use runtime configuration and authenticated discovery for endpoint selection.
Before splitting origins, test allowed origins, range requests, seek and resume,
credential scope and logout at both endpoints. Keep account credentials out
of URLs. Keep private media out of shared caches and frontend relays.

## Optional nginx example

Start on a disposable host. [The example](../../deploy/compose/nginx-http3.conf.example)
assumes one public hostname, IPv4, host nginx as the first proxy and
[Web on loopback](../../deploy/compose/compose.loopback.yaml). It changes neither
the default Compose stack nor the private Server listener. If your existing
proxy already terminates HTTP/3, configure and test that endpoint instead.

1. Check `nginx -V` for the [HTTP/3 module](https://nginx.org/en/docs/http/ngx_http_v3_module.html)
   and HTTP/2 support. Use a build supporting the `http2 on` directive.
   Set the Velvet public URL to the external HTTPS origin.
2. Configure [proxy trust](../../deploy/compose/README.md#client-addresses-behind-a-proxy-or-cdn).
   Use `VELVET_WEB_BEHIND_PROXY=true` only when all peers reaching Web are
   trusted. On a shared host, follow the authenticated hop instructions and
   replace the empty secret header directive with the private include.
   Preserve existing access controls, security headers and upload limits.
3. Load the example in the nginx `http` context, replacing the hostname,
   certificate paths and upstream address. Merge into existing listeners
   carefully. Set `reuseport` only once per UDP socket. Mirror the TCP and UDP
   listeners for IPv6 if publishing AAAA records. Keep early data disabled.
4. Allow TCP and UDP on 443 through every public hop, including NAT and firewalls.
   Run `nginx -t`. Test with the advertisement commented out first. Enable the
   short-lived `Alt-Svc` header once a forced HTTP/3 request succeeds from
   outside the network. [RFC 9114 §3](https://www.rfc-editor.org/rfc/rfc9114.html#section-3)
   describes discovery and fallback.
5. To roll back, replace the advertisement with `add_header Alt-Svc clear always;`,
   validate and reload. Keep TCP working. After the previous advertisement
   expires, remove the QUIC listener and HTTP/3 directive, validate and reload
   again. No Velvet restart or data migration is needed.

## Read-only transport check

Use Node and a [curl build](https://curl.se/docs/manpage.html#--http3-only)
with HTTP2 and HTTP3 in `curl -V`. Run from the client network, against a
trusted origin, without a forward proxy. From the repository root run

```sh
export SMOKE_BASE_URL=https://velvet.example.com
node deploy/compose/http3-smoke.mjs
```

The check requires a ready response over both HTTP/2 and forced HTTP/3.
For a media check, also provide `SMOKE_SCENE_ID`, `SMOKE_RENDITION_ID` and
`SMOKE_AUTH_COOKIE` through a private environment. Use a dedicated account
with download permission and a synthetic or rights-cleared original at least
8 MiB long. The check reads the second 4 MiB over each protocol and compares
the bytes and Content-Range. It never creates a playback session. Output
contains only phase names, protocol versions, timings and byte counts.
Unset the cookie after testing.

## Playback sign-off

- Verify sign-in, account switching, authorization failures, logout and
  revocation. Confirm native requests preserve `Velvet-API-Version: v1` and
  Authorization. Check browser session cookies, live progress and WebSockets.
- Exercise direct originals, HLS playlists, initialization and media segments,
  seeks, resume, subtitles, cancellation and concurrent transcodes. Repeat
  with a remote worker. Check for missing or repeated bytes and stalled jobs.
- Compare HTTP/2 and HTTP/3 on the same high-bitrate VR title, rendition,
  device, network and encoder load. Alternate protocol order. Separate cold
  and warm runs and confirm the negotiated protocol on the media requests.
  Record sample counts, p50/p95 [first frame](../performance.md), seek latency,
  sustained throughput, rebuffer count and duration, and dropped frames.
  Review regressions before recommending HTTP/3 as the default.
- With UDP blocked on a test client, repeat sign-in, play and seek. Confirm
  the client negotiated HTTP/2 and playback continued. Repeat with the
  advertisement removed. Keep the forced-protocol probe separate from this
  fallback test. Transport timings alone cannot establish headset performance.
