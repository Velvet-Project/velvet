# Extension capability brokers

Core exposes privileged host behavior to sandboxed extensions only through versioned, bounded broker
continuations. `http-fetch:allowlist` is the outbound network broker described below. Other declared
capabilities use the same request/reinvoke envelope with a Core-owned extension identity, a reviewed
operation name, JSON payload and JSON result. Extensions never receive database handles, SQL, media
paths, server credentials, or host filesystem access.

The first implemented owned-storage capability is `vector-store:own`, stored in PostgreSQL with
pgvector. It searches compact
performer centroids first and reranks only those performers' reference vectors. Namespace creation is
lazy after successful extension activation; merely installing or reviewing a package creates no
vector data. Every model key includes model name, version, preprocessing recipe and dimension.

Capability requests are accepted only when the active package manifest declares the exact broker and
the installation has not changed since invocation began. The administrator's review lists every
declared broker, so approving it grants them. `face-inference:run` and `media-sample:read` also answer
only `app.velvetproject.people-identification` installed from the official source or the bundled directory,
and are refused for any other caller. Requests and results retain the existing
1 MiB/8 MiB envelope caps and the 16-continuation limit. Broker mutations are independently
idempotent; final extension success still controls publication of the extension's copy-on-write data.

`internal/extensionbroker` implements the Core side of `extension-broker-v1`. It is an internal host
contract for sandboxed extensions, not a public customer HTTP endpoint. The application composes it
even when no extensions are installed; the empty credential binding set and absence of an invocation
policy make that default state fail closed.

## Trust boundary

An extension invocation receives a reviewed `Policy` from the extension registry and may submit only a
bounded `Request`. The policy names exact ASCII HTTPS hosts and GET/POST methods. Wildcards, IP literals,
userinfo, fragments, non-443 ports, and non-HTTPS schemes are rejected. DNS answers are resolved at the
dial boundary; the whole answer set must contain only public unicast addresses. Loopback, private,
carrier-grade NAT, link-local, documentation, benchmark, multicast, unspecified, and reserved ranges are
denied. Redirects repeat URL validation, and a credentialed request cannot redirect to another host.

The broker does not honor environment proxy variables. Its transport caps idle and per-host connections,
TLS handshakes, response-header waits, redirect count, request/response bytes, and total invocation time.
Each `Invocation` has an atomic request budget, while the shared service applies global admission control.

## Credentials

`EnvironmentCredentialStore` accepts only explicit bindings created by Core:

- extension ID;
- opaque handle;
- `VELVET_PLUGIN_CREDENTIAL_*` environment reference;
- administrator-approved destination header and optional prefix.

The request carries only the opaque handle. The allowed request headers include `Accept`,
`Accept-Language`, `Content-Type`, `If-None-Match`, `If-Modified-Since`, and `User-Agent`.
Arbitrary environment-variable names, hop-by-hop headers,
cookies, host overrides, proxy credentials, newlines, oversized values, and missing secrets fail closed.
Errors returned across the broker boundary are classified and never wrap transport or credential errors
that could expose a secret or URL path.

Operators configure binding metadata through `VELVET_EXTENSION_CREDENTIAL_BINDINGS_JSON`. Each entry names
the extension, opaque handle, a `VELVET_PLUGIN_CREDENTIAL_*` environment reference, destination header, and
optional prefix. The JSON must never contain the credential value itself; Core resolves that value only at
request time from the separately managed environment variable.

## Metadata provider declarations

A metadata provider's manifest can declare four more `httpBroker` fields. Core reviews them with the rest
of the manifest; none names a provider in Core.

- `credentialPlacements`: for one of the plugin's own `credentialHandles`, where the broker sends the
  provider credential Core holds for the connection. Each entry has exactly one of `header` (with an
  optional `prefix`, at most 32 characters) or `query` (a lowercase parameter name). The reserved handles
  `provider-bearer`, `provider-api-key` and `provider-query-api-key` keep their fixed placements. A query
  credential is appended after the URL is built and redacted from the response, as for
  `provider-query-api-key`.
- `requestPacing`: a list of `{ "host", "minIntervalMs" }` (1 ms to 60 s). The broker spaces the
  extension's requests to each host across every invocation; a wait honors cancellation and does not hold
  a global admission slot.
- `administratorBaseUrl`: the provider endpoint is a base URL an administrator enters for a self-hosted
  service. It needs `providerEndpointHosts` and `maxRedirects: 0`. The URL must be HTTPS on the default
  port with a domain name and a plain path (no query, fragment, user information, escapes, or dot
  segments). Requests to its host must stay under that path, and the invocation follows no redirects.
  The address checks above still apply at every connection.
- `administratorBaseUrlLocalNetwork`: with `administratorBaseUrl`, a connection whose administrator
  confirms it may use a base URL on the local network (see below). Core records the confirmation with the
  connection.

The manifest's top-level `connectionOptions` lists up to 8 per-connection switches (`key`, `label`,
optional `description`), all off by default. Core sends the ones an administrator turned on as
`provider.options`.

A metadata provider may set `titleLanguage` to the BCP 47 tag (`en`, `pt-BR`) of the titles it
returns. Core stores it on the markers it imports; omit it when unknown.

A metadata provider's `httpBroker.maxResponseBytes` is its per-response HTTP budget, up to 16 MiB: the
body is buffered and handed to a module capped at 256 MiB of memory. The connection's result limit bounds
the plugin's answer separately.

### Local-network base URLs

A confirmed local-network base URL may use `http` or `https`, any port, and a domain, single-label or IP
host. Requests must keep its scheme, port and path. Every new connection resolves the name again and
rejects the entire DNS answer if any address is blocked. Core dials a validated address.

| Address | Allowed |
| --- | --- |
| Private (10/8, 172.16/12, 192.168/16), CGNAT (100.64/10), IPv6 ULA (fc00::/7), link-local (169.254/16, fe80::/10) | yes |
| Loopback (127/8, ::1) and this host's interface addresses | yes, except Core's own ports |
| Public, documentation, benchmark and every other range | no |
| Instance metadata (169.254.169.254, 169.254.169.253, 169.254.169.123, 169.254.170.2, 169.254.170.23, fd00:ec2::/64, fd20:ce::254, 100.100.100.200, 168.63.129.16, 192.0.0.192) | no |
| Unspecified (0.0.0.0/8, ::), multicast, 240.0.0.0/4, 255.255.255.255, this host's subnet broadcasts | no |

Core checks IPv4-mapped addresses as IPv4 and blocks its own ports everywhere if interface discovery
fails. `VELVET_HTTP_ADDR` requires a numeric port from 1 to 65535. Use HTTPS setup for public services.

Image hosts and every other host keep the public-address rules.

Setup connects such a plugin with provider `plugin` and its `pluginId`: the form asks for an API key only
when the manifest declares a credential handle, and for a base URL only when it declares
`administratorBaseUrl`. Entering the base URL approves its host for that connection.

## Audit and lifecycle

Every valid attempted request is durably recorded before network I/O through the existing authorization
audit table. A terminal outcome is recorded with a bounded cleanup context. The action includes only the
method, exact host, and status; the extension ID is SHA-256 pseudonymized. Paths, queries, headers, bodies,
and credential material are absent.

An enabled extension can start an invocation only from its reviewed manifest declaration and its granted
permissions; Core supplies credential bindings separately. No provider bindings are configured by default.

WASI modules use the versioned extension envelope rather than opening sockets. A module may return one
`brokerRequest`; Core executes it and reinvokes the same module against the same copy-on-write workspace
with one `brokerResult`. The original capability payload and request ID remain stable. Each broker request
ID is single-use, the manifest request budget caps continuations at 16, and only a final successful module
response commits owned-data changes. Provider failures cross the boundary only as fixed error codes;
credential values and raw transport errors never do. An HTTP `brokerRequest` may include up to
64 KiB of JSON `state`. Core echoes it in the corresponding `brokerResult` for the same invocation.
Core never forwards it upstream.

A `brokerResult` carries only the `Content-Type`, `ETag`, `Last-Modified`, and `Cache-Control` response
headers, plus `Retry-After` on a 429 or 503. Core reads that `Retry-After`, integer seconds or an
HTTP-date, against its own clock and passes it on as integer seconds from now, clamped to 365 days (a
past date is `0`); an unparseable value is dropped. An extension therefore never compares dates. For a
`metadata-provider` invocation Core also keeps what the broker saw and holds the provider for the
longest such delay, or a minute after a 429 without one, whatever the plugin reports; a plugin's own
`retryAfterSeconds` (0 to 31536000) can only lengthen that hold. The shipped `catalog-counter` fixture exercises this
continuation as the plugin-side conformance example.

## Fixed v1 limits

| Limit | Maximum |
| --- | ---: |
| exact hosts per policy | 16 |
| methods per policy | 4 (GET/POST only) |
| requests per invocation | 16 |
| request body | 1 MiB |
| decoded response body | 16 MiB |
| request headers | 32 / 16 KiB total |
| HTTP continuation state | 64 KiB |
| response headers | 64 KiB |
| redirects | 3 |
| paced hosts per policy / interval | 16 / 60 seconds |
| credential placements per manifest | 8 |
| connection options per manifest | 8 |
| invocation request timeout | 30 seconds |
| resolved addresses per dial | 16 |
| application-wide concurrent requests | 8 |

Provider-specific lower limits belong in the reviewed extension policy. Raising a Core maximum is a
contract and threat-model change requiring conformance review.
