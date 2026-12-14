import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { describe, expect, it } from 'vitest';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const serverSource = fs.readFileSync(path.resolve(__dirname, '../server.js'), 'utf8');
const jellyfinSource = fs.readFileSync(
  path.resolve(__dirname, '../../modules/jellyfin/server/jellyfin-routes.js'),
  'utf8'
);

describe('server user-data boundary', () => {
  it('boots user-data plugins through the unified runtime and exposes availability', () => {
    expect(serverSource).toContain("from './plugin-runtime.js'");
    expect(serverSource).toContain('const pluginRuntime = await loadPluginRuntime()');
    expect(serverSource).toContain('registerUserDataPluginRoutes(pluginRuntime');
    expect(serverSource).toContain("app.get('/api/plugins'");
    expect(serverSource).toContain('res.json(pluginRuntime.availability)');
    expect(serverSource).toContain("app.get('/api/plugins/:pluginId/client.js'");
    expect(serverSource).toContain('getPluginClientEntryPath(pluginRuntime, req.params.pluginId)');
    expect(serverSource).not.toContain('USER_DATA_PLUGIN_MODULE');
    expect(serverSource).not.toContain('loadUserDataPluginPersistence');
  });

  it('does not keep a core user-data persistence fallback', () => {
    expect(serverSource).not.toContain('USER_DATA_PERSISTENCE_ENABLED');
    expect(serverSource).not.toContain('createUserDataPersistence');
    expect(serverSource).not.toContain('createUserDataProviderFromPlugin');
    expect(serverSource).not.toContain('user-data-persistence.js');
    expect(serverSource).toContain('dbPath: path.join(');
    expect(serverSource).not.toContain("import sqliteStore from './db.js'");
  });

  it('does not retain plugin-owned persistence route contracts', () => {
    expect(serverSource).not.toContain("app.get('/api/playlists'");
    expect(serverSource).not.toContain("app.post('/api/playback/:sceneId'");
    expect(serverSource).not.toContain("app.get('/api/user/:dataType'");
  });

  it('injects optional user-data capability into Jellyfin without a core persistence import', () => {
    expect(serverSource).toContain('../plugins/bundled/jellyfin/server.js');
    expect(serverSource).toContain('configureJellyfinUserData?.(userDataPersistence)');
    expect(jellyfinSource).toContain('export const configureJellyfinUserData');
    expect(jellyfinSource).not.toContain('user-data-persistence.js');
    expect(serverSource).toContain('configureJellyfinOperationalStore?.(redisClient)');
    expect(jellyfinSource).toContain('export const configureJellyfinOperationalStore');
    // Jellyfin/Emby uses the gateway's resolved auth mode (production refusal included) and
    // its shared Device Identity, never its own reading of VITE_DISABLE_AUTH.
    expect(jellyfinSource).not.toContain('VITE_DISABLE_AUTH');
    // The gateway's identity and its trusted proxy list.
    expect(serverSource).toMatch(
      /configureJellyfinIdentity\?\.\(\{\s*authMode,\s*deviceTokenStore,\s*identity: deviceIdentity,\s*trustedProxies: WEB_TRUST,\s*\}\)/
    );
  });

  it('keeps canonical Jellyfin available when the Stash migration bridge is disabled', () => {
    expect(serverSource).toContain('if (JELLYFIN_ENABLED) {');
    expect(serverSource).not.toContain('LEGACY_JELLYFIN_ENABLED');
    expect(serverSource).not.toContain('STASH_DEOVR_MIGRATION_ENABLED');
    expect(serverSource).not.toContain("import('./modules/webxr/server/deovr-routes.js')");
  });

  it('uses only the bounded Velvet-backed Stash migration API contract', () => {
    expect(serverSource).toContain("from './stash-migration-api-bridge.js'");
    expect(serverSource).toContain('createStashMigrationApiBridge');
    expect(serverSource).not.toContain("import('./stash-graphql-gateway.js')");
    expect(serverSource).not.toContain('createStashGraphQLGateway');
    expect(serverSource).toContain("'Velvet-API-Version': 'v1'");
    expect(serverSource).toContain("'apikey' in req.query");
  });

  it('retires normal-runtime Stash data and media seams', () => {
    expect(serverSource).not.toContain('STASH_API_URL');
    expect(serverSource).not.toContain('STASH_API_KEY');
    expect(serverSource).not.toContain('createStashMediaDelivery');
    expect(serverSource).not.toContain("app.post('/api/search'");
    expect(serverSource).not.toContain("app.post('/api/playback-intents'");
    expect(serverSource).not.toContain("app.use('/deovr'");
    expect(serverSource).toContain('mountRetiredMediaGateway(app);');
  });

  it('verifies media player credentials through Velvet Server and keeps no gateway store', () => {
    // Core stores and verifies the credentials; the retired routes only answer 410.
    expect(serverSource).toContain('createCoreDeviceCredentials({');
    expect(serverSource).toContain('serviceToken: VELVET_PROTOCOL_SERVICE_TOKEN');
    expect(serverSource).toContain('app.use(createDeviceTokenRouter());');
    expect(serverSource).not.toContain('device-token-store.js');
    expect(serverSource).not.toContain('createRedisDeviceTokenBackend');
    expect(serverSource).toContain('configureServerStorage({ keyValueStore: redisClient })');
  });

  it('only requires gateway-owned storage and leaves playback cleanup to Core', () => {
    expect(serverSource).toContain('!serverStorage.hasPersistentStore');
    expect(serverSource).not.toContain('serverStorage.unavailableRoles');
    expect(serverSource).not.toContain('cleanupOldPlaybackProgress');
    expect(serverSource).toContain('if (deviceTokenStore.unavailableReason)');
  });

  it('budgets players by the same client address rule as the PIN limiter', () => {
    // Players and the PIN limiter share one client address rule (client-address.js).
    expect(serverSource).toContain('clientAddress: (req) => clientAddressKey(req, WEB_TRUST)');
  });
});
