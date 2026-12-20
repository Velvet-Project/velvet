# Velvet Web

The Web client and its Node gateway. Velvet Server is the authoritative catalog, policy, media and
playback service; Web talks to its REST API through the generated SDK. Stash access remains only
behind the optional [migration bridge](docs/stash-migration-bridge.md).

Install the full stack from the [install guide](../../docs/install.md). For a proxy on a
shared network, see "Authenticate the proxy hop" in
[`deploy/compose/README.md`](../../deploy/compose/README.md).

## Development

```bash
cd apps/web
npm install
npm run dev
```

Create a `.env` from `.env.example` (every setting is commented there) and set at minimum:

```
VELVET_SERVER_URL=http://127.0.0.1:8080
VITE_DISABLE_AUTH=true
```

With authentication enabled, also set `USER_DATA_ENCRYPTION_KEY` (base64, 32 bytes) and
`SESSION_SECRET` (at least 32 characters, for example `openssl rand -hex 32`); the server refuses
to start without them. Authenticated sessions need Valkey (`REDIS_URL`).

Build: `npm run build`, then `npm run preview`. The gateway serves `/healthz`; `/sfw` is the
workplace-friendly interface.

## Sign-in

Configure the OIDC client with the redirect URI `PUBLIC_URL` + `/auth/callback`, the post-logout
redirect `PUBLIC_URL`, the authorization code grant, scopes `openid profile email` (plus `groups`
and `offline_access` where supported), and `admin` or `user` in a `roles` claim in both the access
token and UserInfo. Per-provider guides: [`docs/oidc-providers.md`](docs/oidc-providers.md).

## User data and plugins

History, favorites, progress and recommendations stay local until an administrator approves
server storage and the signed-in person enables sync in Settings → Privacy. Choosing to stop sync
keeps the encrypted server copy. Erasing the server copy is a separate, confirmed action.
[Personal sync and recovery](../server/docs/user-data-privacy.md) covers upgrades and key handling.

The gateway uses `USER_DATA_ENCRYPTION_KEY` (Compose `VELVET_WEB_ENCRYPTION_KEY`) to encrypt
Valkey sessions. All gateway replicas need the same key. The first upgrade and a key change each
require signing in again. Allow the previous session namespace to expire.

Mounted JS plugins load server-side from `VELVET_PLUGINS_DIR` when `VELVET_ENABLE_PLUGINS=true`;
missing or failed plugins fall back to built-in modules, and the browser sees only the sanitized
`/api/plugins` manifest. See [`src/plugins/README.md`](src/plugins/README.md). The app-local
Compose files are for migration and compatibility development only; run them from `apps/web`:

```bash
docker compose -f docker-compose.yml -f docker-compose.plugins.example.yml up
```

Restart Web after changing the mount.

Existing Stash deployments can opt into the migration bridge with
`VELVET_STASH_MIGRATION_BRIDGE_ENABLED=true` plus a dedicated, scoped `VELVET_STASH_BRIDGE_TOKEN`.
It maps its pinned GraphQL subset to Velvet and never contacts a Stash runtime.

## CI

The root workflows test and build Web; see [`docs/ci.md`](../../docs/ci.md).

## License

`AGPL-3.0-only`; see [`LICENSE`](LICENSE) and [`../../LICENSING.md`](../../LICENSING.md).
