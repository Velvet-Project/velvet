# OIDC providers and browser session lifetime

Velvet Web signs browsers in with the OIDC authorization-code flow and then keeps its own
session cookie. This page covers the scopes Web requests, how long a browser session stays
valid, and the settings each supported identity provider needs.

## Requested scopes

Web always requests `openid profile email`. Two more scopes are optional:

| Setting                      | Default | Adds             | Why                                                                                                                                                                    |
| ---------------------------- | ------- | ---------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `VELVET_OIDC_GROUPS_SCOPE`   | `true`  | `groups`         | Authelia, Pocket ID, Kanidm and Tinyauth release group membership only when `groups` is requested. Provider-side group rules (who may sign in to Velvet) depend on it. |
| `VELVET_OIDC_OFFLINE_ACCESS` | `true`  | `offline_access` | Asks for a refresh token, which enables the provider re-check below.                                                                                                   |

The default request is `openid profile email groups offline_access`. Both settings accept only
`true` or `false`. Web refuses to start on any other value. Keycloak, Pocket ID and Tinyauth
support both scopes; see the provider table for the client setup each needs.

Velvet does not authorize users from `groups`. Groups are for the provider's own access rules.
Velvet Server (Core) reads the `admin` and `user` roles from the verified access token's `roles`
claim (or Keycloak's `realm_access.roles`). Web's local administrator checks and frontend gates
read the authenticated UserInfo profile stored in the browser session. Both accept only the
case-sensitive string `admin`, with surrounding whitespace trimmed, in a `roles` or
`realm_access.roles` array. Web never decodes an unverified access token to grant administrator
access.

Configure the provider to emit the same canonical role arrays in **both the access token and
UserInfo**. For example, use `{"roles":["admin"]}` for an administrator and `{"roles":["user"]}`
for an ordinary account. With Keycloak, ensure the realm-role mapper includes
`realm_access.roles` in both outputs. A role present in only one output can make Web and Core
disagree about administrator access.

**Upgrade guidance:** Web no longer accepts aliases such as `admins`, `administrator`,
`administrators`, `velvet-admin`, or `velvet_admin`; case variants such as `Admin`; path suffixes
such as `tenant/admin`; singular `role`; boolean `isAdmin` / `admin`; scalar `roles`; or nested
role arrays. Provider groups and another client's `resource_access` roles also grant no Velvet
administrator authority. Replace any such mapping with the canonical array in both outputs
before upgrading, then sign in again to replace the stored profile. An explicitly
authentication-disabled local installation retains its owner-administrator access.

Web separately stores an allowlisted token-permission snapshot containing only `media:download`.
At sign-in and after every successful refresh grant, it derives that snapshot from the new
response's `scope` and the new ID/access tokens' `scope`, `scp`, `permissions`, and `authorities`
claims. It replaces the previous snapshot even if UserInfo fails or mismatches. Previous scopes,
ID tokens, and permissions are not carried forward: an opaque new access token with no permission
metadata yields an empty snapshot. This does not renew profile freshness or grant administrator
access. Providers that grant downloads must include that authority in each token response.

## Session lifetime

What happens after sign-in depends on whether the provider issued a refresh token.

**Provider re-check (refresh token issued).** Every `VELVET_OIDC_RECHECK_MINUTES` (default `30`,
range 5–720), the next request from the browser triggers a refresh-token grant at the provider.
Concurrent requests within a gateway share one renewal, including refreshes after a Velvet Server `401`.

While someone browses, a successful authenticated `GET /api/v1/…` can start a renewal **after**
the response finishes if the access token or profile check is due in 15–60 seconds. A shared
Valkey claim limits early attempts to one per minute per session across gateways. Token-only
renewals leave the profile deadline unchanged. There is no idle polling. If no request falls
in that window or the early attempt fails, the usual foreground deadlines still apply.
A rejected early grant removes the stored session. An already completed response cannot
carry the expiry header, so the browser sees the sign-out on its next protected request.

- **Success:** the new access token is stored, along with the new refresh token when the provider rotates it. A subject-matching UserInfo response replaces the stored profile and renews its authorization freshness, including the canonical administrator roles described above.
- **`invalid_grant`:** the refresh token was revoked or expired, or the account was disabled or deleted. The session ends at once. The response carries `X-Velvet-Session-Expired: true`, and the browser guard starts its logout flow, as it does for an unrecoverable `401`.
- **Provider or network failure:** the session continues, and Web retries a minute later. If the last successful check is older than two intervals (60 minutes by default), the session ends. Web fails closed.
- **UserInfo failure, missing profile, or subject mismatch after a successful grant:** Web keeps the new tokens, including any rotated refresh token, but retains the previous profile and its last successful check time. Web retries a minute later. The same two-interval grace applies to the **whole browser session**: repeated successful grants alone cannot extend administrator authority or keep the session alive. Matching UserInfo that removes `admin` removes local administrator authority immediately.

Browser sessions require the shared Valkey session adapter; there is no in-process MemoryStore
fallback. Every loaded-session save and TTL touch compares its persisted generation atomically
at the store, so a delayed request cannot recreate a session deleted by logout on another
replica. Adapters without atomic session comparison fail writes closed. New sign-ins and
regenerated IDs can still create records; an existing legacy record receives a generation on
its first successful update.
Deploy this version to every gateway replica before relying on the fence; older gateway
binaries still make unconditional session writes.

**Absolute age (no refresh token).** Some providers ignore `offline_access`, and an operator can
turn it off. In that case the session ends `VELVET_SESSION_MAX_AGE_HOURS` (default `12`, range
1–24) after the sign-in time stored in the session. Browser activity does not extend it. The
session cookie and its store entry never outlive 24 hours.

Each sign-in logs its mode (`provider-recheck` or `absolute-age`) at `info`, without tokens or
user identifiers. The default `LOG_LEVEL=error` hides it; set `LOG_LEVEL=info` while checking a
provider setup. Two misconfigurations are reported as errors, once per process:

- `offline_access` was requested, but the provider issued no refresh token.
- The provider returned a `refresh_expires_in` that is shorter than the re-check interval plus one hour.

Sessions created before this behavior existed are re-checked on their first request. Without a
refresh token, their absolute age counts from that request.

### Refresh-token lifetime requirement

The provider must keep a refresh token valid for at least **the re-check interval plus about an
hour**, which is 90 minutes with the default 30-minute interval. Otherwise a browser that sits
idle for a while finds an expired refresh token, and its session ends. Treat 90 minutes as a
floor, not a target. Allow a day or more. For rotating refresh tokens, the lifetime applies to
each newly issued token.

## Providers

| Provider      | `groups` scope                                                                                                                                                        | `offline_access` / refresh tokens                                                                                                                                                                                                                               | Refresh-token lifetime                                                                                                                                                                                                                                                      | `roles` claim                                                                                                         |
| ------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------- |
| **authentik** | Not needed. The default `profile` mapping already sends `groups`. Leave the default on, or set `VELVET_OIDC_GROUPS_SCOPE=false`.                                      | Required since 2024.2. The client must request `offline_access`, and the provider must include the **`offline_access` scope mapping**.                                                                                                                          | Provider setting **Refresh Token validity** (default 30 days).                                                                                                                                                                                                              | Add a scope mapping that returns `roles` (for example, from group membership).                                        |
| **Keycloak**  | Supported. Create a `groups` client scope with a **Group Membership** mapper (token claim name `groups`) and add it to the Velvet client as an optional client scope. | Supported. Keep the built-in `offline_access` optional client scope assigned to the client; users get the `offline_access` role through the default roles. Web receives an offline token.                                                                       | Realm **Offline Session Idle** (default 30 days). `refresh_expires_in` is `0` for offline tokens unless **Offline Session Max Limited** is on. Without `offline_access`, refresh tokens follow **SSO Session Idle** (default 30 minutes), which is too short.               | Realm roles `admin` / `user` arrive in `realm_access.roles`, which Velvet Server reads.                               |
| **Authelia**  | Needed. List `groups` in the client's `scopes`.                                                                                                                       | List `offline_access` in the client's `scopes` and `refresh_token` in its `grant_types`. Authelia rejects scopes the client is not allowed to request.                                                                                                          | **The default `identity_providers.oidc.lifespans.refresh_token` of `90m` is too short.** Raise it, for example `refresh_token: '1d'`, globally or through a custom lifespan assigned to the Velvet client (`lifespans.custom.<name>` plus the client's `lifespan: <name>`). | Define a custom claim `roles` through a claims policy and scope.                                                      |
| **Pocket ID** | Supported. Pocket ID sends `groups` for the `groups` scope; no client setup is needed.                                                                                | Supported. Pocket ID issues a refresh token for `offline_access`; no client setup is needed.                                                                                                                                                                    | Per client **Refresh token duration** (default 30 days).                                                                                                                                                                                                                    | Add a custom claim `roles` to the users or groups that need it.                                                       |
| **Kanidm**    | Needed. The `groups` scope must be in the client's **scope map** while `VELVET_OIDC_GROUPS_SCOPE=true`. Otherwise set it to `false`.                                  | **Set `VELVET_OIDC_OFFLINE_ACCESS=false`.** Kanidm refuses any requested scope that is missing from the scope map. If Kanidm issues a refresh token, Web re-checks the session. If not, the absolute age applies. The sign-in log reports which mode is active. | Governed by Kanidm's session expiry.                                                                                                                                                                                                                                        | Map `roles` with a claim map, for example `kanidm system oauth2 update-claim-map <client> roles <group> admin`.       |
| **Tinyauth**  | Supported. Tinyauth adds `groups` for the `groups` scope; no client setup is needed.                                                                                  | Supported. Tinyauth issues a refresh token and rotates it on every refresh; no client setup is needed.                                                                                                                                                          | Twice Tinyauth's session expiry.                                                                                                                                                                                                                                            | Tinyauth passes through the groups it receives. Velvet administrators need `roles` from the upstream identity source. |

Example Kanidm scope map with group rules and offline access disabled:

```sh
kanidm system oauth2 update-scope-map velvet velvet_users openid profile email groups
# Web: VELVET_OIDC_OFFLINE_ACCESS=false
```

Example Authelia client:

```yaml
identity_providers:
  oidc:
    lifespans:
      custom:
        velvet:
          refresh_token: '1d'
    clients:
      - client_id: velvet
        lifespan: velvet
        scopes: [openid, profile, email, groups, offline_access]
        grant_types: [authorization_code, refresh_token]
        response_types: [code]
        redirect_uris: ['https://velvet.example.com/auth/callback']
```

## Related settings

- `USE_BACKCHANNEL_LOGOUT` and `/auth/backchannel-logout` end sessions immediately when the provider logs a user out. Re-checks still catch accounts that were disabled or revoked without a logout event.
- Re-checks and refresh tokens never leave the Web server. The browser only ever holds the session cookie.

## TV sign-in at /activate

The TV uses the configured identity provider's OAuth device authorization grant
([RFC 8628](https://www.rfc-editor.org/rfc/rfc8628.html)). The provider issues the TV a device
code and a separate user code. The TV keeps its device code, displays the user code and QR,
and polls the provider's token endpoint. The provider authenticates the viewer and asks them
to approve the TV. Velvet Core validates the resulting token against the configured clients.
Browser login and TV login are separate. A provider with browser OIDC alone needs device
authorization enabled for the native client before this flow can work.

The optional public shortcut at `https://your-velvet-host/activate` is available without a
Velvet browser session. Configure the web gateway with the exact, stable HTTPS
`verification_uri` returned for the TV client. It must share the origin of
`VITE_OIDC_AUTHORITY` (the primary issuer in the bundled deployment). Do not use the token
endpoint, device authorization endpoint, a personalized `verification_uri_complete`, or secrets.
This value is public in `/api/config`.

```dotenv
VELVET_DEVICE_VERIFICATION_URI=https://id.example.org/device
VELVET_DEVICE_CODE_PARAMETER=
```

Leave the second setting empty to enter the code on the provider's page. If the provider
documents a query parameter for prefilling the user code, set it to `user_code`, `userCode`
or `code` as appropriate. The browser will then offer code entry on Velvet and send it directly
to the configured page when the viewer continues. The code can appear in the provider's
URL and logs. Ignore unsolicited activation requests and verify the TV code before approving.
Velvet never takes a password on this page or automatically submits a code from a link.

Both TV clients show the shortcut only when the actual verification URI exactly matches the
gateway setting. Other issuers, older gateways and providers using a different verification
origin retain the provider's own URL and QR. Phone remote pairing uses a separate encrypted
local connection and requires comparing the pairing code and approving the phone on TV.
