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

## When TCP already has a TLS gateway

The [HAProxy example](../../deploy/compose/haproxy-http3.cfg.example) adds only
UDP. Keep the existing TCP route, hostname and authentication checks. Replace
`velvet.example.com` and `gateway:8443` with your public hostname and private
TLS gateway. The example expects Docker DNS, a QUIC-enabled HAProxy 3.2 build
and an upstream that accepts [PROXY protocol v2](https://docs.haproxy.org/3.2/configuration.html#5.2-send-proxy-v2).
Use a dedicated static proxy address and trust just that address at the gateway.
If the gateway sees the same address for every viewer, stop before advertising
the new listener. Verify client IP handling and normal access checks on both paths.

Mount just the hostname's PEM chain and key at `/etc/velvet-tls/velvet.pem`
read-only. Validate with `haproxy -c -f /usr/local/etc/haproxy/haproxy.cfg`
and arrange graceful reloads on renewal. Publish UDP 443 to container UDP 8443.
Run the transport check below over the public origin.

If the existing TLS gateway cannot set `Alt-Svc`, Web can advertise the listener.
Set `VELVET_PUBLIC_URL` to your HTTPS origin and configure
[proxy trust](../../deploy/compose/README.md#client-addresses-behind-a-proxy-or-cdn).
Set `VELVET_WEB_HTTP3=true` and recreate only Web. It advertises HTTP/3 on the
same host and public port for five minutes at a time. Check an HTTP/2 response
for the header and confirm that a client using the advertisement negotiates HTTP/3.
Leave the setting empty when the proxy already supplies the header.

To withdraw the advertisement, set `VELVET_WEB_HTTP3=clear` and recreate Web.
Keep UDP up for at least five minutes before retiring that listener. Remove
its trusted address before releasing the address for reuse. Unset the option
on the next Web update. Leave TCP available throughout.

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

## Optional tuning for a distant private proxy

HTTP/3 ends at the public listener. A reverse proxy that reaches Web through a
high-latency TCP tunnel can still spend several round trips increasing its
send window on the first video segment. Check the TCP round-trip time from
Web to its proxy and compare the first segment's transfer time with later
segments of similar size. Leave local networks and low-capacity links alone.

On a Linux Docker host with a dedicated Web network namespace, an operator
can test a 48-packet initial congestion window for one directly attached
IPv4 proxy peer. Use a trusted, fixed peer address with an active TCP
connection to Web on port 3000. Run the helper as root on the Docker host.
The Web container needs no extra capabilities.

```sh
scripts/perf/web-proxy-window.sh status "$WEB_CONTAINER" "$PROXY_IPV4"
scripts/perf/web-proxy-window.sh apply "$WEB_CONTAINER" "$PROXY_IPV4"
# Roll back the trial
scripts/perf/web-proxy-window.sh remove "$WEB_CONTAINER" "$PROXY_IPV4"
```

The helper adds a single host route inside Web using the same interface and
source address. It refuses a conflicting host route. It leaves the shared
gateway, host routes, UDP, authentication and media quality unchanged.
Compare matched signed-in starts, segment retries and TCP retransmissions.
A larger initial burst can increase loss on a constrained path. Remove the
route if loss or stalls increase, or before reassigning the peer address.
The setting lasts only for that network namespace. Recheck the peer and
reapply after replacing Web if benchmarks justify it.

## Optional native LAN playback

Leave `VELVET_MEDIA_LAN_IPV4` empty for ordinary routing. A single authenticated installation
can advertise one private IPv4 address to compatible native clients. The address will be
visible to authorized viewers. Use an address on a network you control. Do not advertise
a worker, a plaintext port or an unprotected origin behind an access gateway.

1. Configure a private HTTPS listener for the **same hostname and port** as the saved
   Velvet server URL. Serve the same certificate identity, request checks, access rules
   and media API there. Keep the usual proxy trust and client IP protections. Route the
   probe and authorized playback to the same Velvet Server process. A load balancer
   that sends them to different replicas will prevent confirmation.
2. Set `VELVET_MEDIA_LAN_IPV4` to the listener's RFC 1918 IPv4 literal in the Compose
   environment and apply the Server and Web configuration. Set it on both services in
   independent deployments if Web fronts the LAN route. Do not supply a scheme or port.
3. Start playback with **Always use server URL** off. Allow local network access on
   Apple devices. A compatible client makes an asynchronous, credential-free check on
   Wi-Fi or Ethernet. It starts through the saved URL immediately when no proof is
   ready. A later start may use the verified route. Opening a route never creates a
   second playback plan. The browser continues to use the Web origin.
4. Check playback details. A local connection can negotiate HTTP/2 or HTTP/1.1.
   HTTP/3 at the gateway says nothing about the native LAN leg. The LAN implementation
   uses TCP and leaves the normal gateway's transport negotiation alone.
5. Test a seek, a caption request, a network change and an unavailable LAN listener
   with a fixture account. Check that position and the selected tracks survive.
   Compare the first visible frame and sustained stalls separately. Test an expired
   credential and verify that ordinary authentication still applies.

To opt out on one device, enable **Always use server URL**. To stop new announcements
everywhere, clear the variable and reapply both services. A playing session may continue
using a working route. Keep the listener up until active sessions finish. The setting
has no effect on local or remote encoder scheduling.
