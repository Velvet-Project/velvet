// @vitest-environment node
import http from 'node:http';
import { once } from 'node:events';

import express from 'express';
import { afterEach, describe, expect, it } from 'vitest';

import { createJellyfinRootDispatcher, shouldDispatchToJellyfin } from '../jellyfin-root-routing.js';

const request = (path, headers = {}) => ({ path, headers });
const INFUSE = { 'user-agent': 'Infuse-Direct/8.0 (Apple TV)' };
const EMBY_AUTH = { 'x-emby-authorization': 'MediaBrowser Client="Swiftfin", Token="u:c"' };

describe('shouldDispatchToJellyfin', () => {
  it('routes the Jellyfin API surface even without client headers', () => {
    for (const path of [
      '/System/Info/Public',
      '/Users/AuthenticateByName',
      '/Items/abc',
      '/Videos/abc/stream.m3u8',
      '/Search/Hints',
      '/Studios/abc',
      '/UserViews',
    ]) {
      expect(shouldDispatchToJellyfin(request(path))).toBe(true);
    }
  });

  it('never shadows Web API, auth, protocol adapters, assets or SPA routes', () => {
    for (const headers of [{}, INFUSE, EMBY_AUTH]) {
      for (const path of [
        '/api/device-tokens',
        '/api/v1/libraries',
        '/api/unknown',
        '/auth/login',
        '/auth/callback',
        '/deovr/video/1',
        '/heresphere/v/1',
        '/assets/index.js',
        '/velvet-entry.js',
        '/jellyfin-login',
        '/tv/scene/1',
        '/scenes',
        '/scene/1',
        '/settings',
        '/performers',
        '/login',
        '/_stats',
      ]) {
        expect(shouldDispatchToJellyfin(request(path, headers))).toBe(false);
      }
    }
  });

  it('keeps SPA pages that share a Jellyfin root for browsers, but not for protocol clients', () => {
    expect(shouldDispatchToJellyfin(request('/search'))).toBe(false);
    expect(shouldDispatchToJellyfin(request('/studios'))).toBe(false);
    expect(shouldDispatchToJellyfin(request('/search', INFUSE))).toBe(true);
    expect(shouldDispatchToJellyfin(request('/studios', EMBY_AUTH))).toBe(true);
  });

  it('treats the bare origin as Jellyfin discovery only for identified clients', () => {
    expect(shouldDispatchToJellyfin(request('/'))).toBe(false);
    expect(shouldDispatchToJellyfin(request('/', { 'user-agent': 'Mozilla/5.0' }))).toBe(false);
    expect(shouldDispatchToJellyfin(request('/', INFUSE))).toBe(true);
    expect(shouldDispatchToJellyfin(request('/', { authorization: 'MediaBrowser Token="x"' }))).toBe(
      true
    );
  });
});

describe('createJellyfinRootDispatcher', () => {
  const servers = [];
  afterEach(async () => {
    await Promise.all(
      servers.splice(0).map(
        (server) =>
          new Promise((resolve) => {
            server.closeAllConnections();
            server.close(resolve);
          })
      )
    );
  });

  const start = async (enabled) => {
    const jellyfin = express.Router();
    jellyfin.all('/{*splat}', (_req, res) => res.status(501).json({ handler: 'jellyfin' }));
    const app = express();
    app.get('/api/config', (_req, res) => res.json({ handler: 'api' }));
    app.use(createJellyfinRootDispatcher({ enabled, router: jellyfin }));
    app.get('/{*splat}', (_req, res) => res.json({ handler: 'spa' }));
    const server = http.createServer(app);
    servers.push(server);
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    const origin = `http://127.0.0.1:${server.address().port}`;
    return async (path, headers = {}) =>
      (await (await fetch(`${origin}${path}`, { headers })).json()).handler;
  };

  it('is inert when the Jellyfin plugin is disabled', async () => {
    const get = await start(false);
    expect(await get('/System/Info/Public', INFUSE)).toBe('spa');
    expect(await get('/', INFUSE)).toBe('spa');
  });

  it('dispatches only the Jellyfin surface when enabled', async () => {
    const get = await start(true);
    expect(await get('/System/Info/Public')).toBe('jellyfin');
    expect(await get('/', INFUSE)).toBe('jellyfin');
    expect(await get('/search')).toBe('spa');
    expect(await get('/scene/1', INFUSE)).toBe('spa');
    expect(await get('/api/config', EMBY_AUTH)).toBe('api');
    expect(await get('/api/not-a-route', EMBY_AUTH)).toBe('spa');
  });
});
