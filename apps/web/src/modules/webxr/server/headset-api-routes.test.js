// @vitest-environment node
import fs from 'node:fs';
import { once } from 'node:events';

import express from 'express';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { ClientPluginUnavailableError } from '../../../server/client-plugins/client-plugin-host.js';
import {
  HEADSET_LOCALES,
  createHeadsetApiBodyParser,
  headsetLocale,
} from './headset-api-routes.js';
import {
  HeadsetRenewalUnavailableError,
  HeadsetSignedOutError,
  SESSION_OWNER,
} from './headset-session-core.js';
import { fixtureItem, fixtureSeekTimeline, fixtureUuid } from './headset-catalog.fixture.js';
import {
  HEADSET_API_STUDIO,
  HEADSET_FIXTURE_IDS,
  createHeadsetFixture,
  headsetApiCatalog,
  sceneOf,
  sessionOwnerRequest,
  startHeadsetApiServer,
  summaryOf,
} from './headset-routes.fixture.js';

const DEOVR_TOKEN_HEADER = 'x-deovr-token';

describe('/api/headset/v1 sign-in, plugin gate and errors', () => {
  let api;
  const start = async (options) => {
    api = await startHeadsetApiServer(createHeadsetFixture(), options);
    return api;
  };
  const get = (path, headers = {}) => fetch(`${api.origin}/api/headset/v1${path}`, { headers });
  afterEach(async () => {
    await api?.close();
    api = null;
  });

  it('answers 401 signed_out without a session, never cached', async () => {
    await start();
    const response = await get('/session');
    expect(response.status).toBe(401);
    expect(await response.json()).toEqual({ error: 'signed_out' });
    expect(response.headers.get('cache-control')).toBe('private, no-store');
    expect(response.headers.get('referrer-policy')).toBe('no-referrer');
  });

  it('never signs in with a Bearer or DeoVR token header', async () => {
    await start();
    for (const headers of [{ Authorization: 'Bearer x' }, { [DEOVR_TOKEN_HEADER]: 'x' }]) {
      const response = await get('/session', headers);
      expect(response.status).toBe(401);
      expect(await response.json()).toEqual({ error: 'signed_out' });
    }
    expect(api.sessionCore.forRequest).not.toHaveBeenCalled();
  });

  it('answers 409 plugin_disabled when no Hub plugin is enabled', async () => {
    await start({ plugins: [] });
    const response = await get('/session', { Cookie: await api.login() });
    expect(response.status).toBe(409);
    expect(await response.json()).toEqual({ error: 'plugin_disabled' });
    expect(api.sessionCore.forRequest).not.toHaveBeenCalled();
  });

  it('answers 409 plugin_disabled for a Hub plugin at an unsupported API version', async () => {
    await start({ plugins: [{ contract: 'webxr-player-v1', apiVersion: 'v2' }] });
    const response = await get('/session', { Cookie: await api.login() });
    expect(response.status).toBe(409);
    expect(await response.json()).toEqual({ error: 'plugin_disabled' });
  });

  it('answers 503 unavailable when the plugin listing cannot be read', async () => {
    await start({
      plugins: () => Promise.reject(new ClientPluginUnavailableError('Client plugin list failed')),
    });
    const response = await get('/session', { Cookie: await api.login() });
    expect(response.status).toBe(503);
    expect(response.headers.get('retry-after')).toBe('5');
    expect(await response.json()).toEqual({ error: 'unavailable' });
  });

  it('answers GET /session for a signed-in session with the Hub plugin on, without tokens', async () => {
    await start();
    const response = await get('/session', {
      Cookie: await api.login(),
      'Accept-Language': 'fr-CA,fr;q=0.9,en;q=0.5',
    });
    expect(response.status).toBe(200);
    expect(response.headers.get('cache-control')).toBe('private, no-store');
    const text = await response.text();
    expect(text).not.toContain('session-token');
    expect(text).not.toContain('refresh-token');
    expect(JSON.parse(text)).toEqual({
      apiVersion: 'v1',
      user: { name: 'Viewer' },
      locale: 'fr',
      locales: HEADSET_LOCALES,
      personalization: true,
      expiresAt: null,
    });
  });

  it('reports personalization off when owner reads fail', async () => {
    const failing = {
      forRequest: vi.fn(async () => ({
        catalog: {},
        owner: { json: vi.fn(async () => Promise.reject(new Error('down'))) },
        ownerRequest: vi.fn(),
        accountId: 'acct-1',
      })),
    };
    await start({ sessionCore: failing });
    const response = await get('/session', { Cookie: await api.login() });
    expect(response.status).toBe(200);
    expect((await response.json()).personalization).toBe(false);
  });

  it('answers as the development user with authentication off', async () => {
    await start({ authDisabled: true });
    const response = await get('/session');
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({
      user: { name: 'Development' },
      personalization: false,
      expiresAt: null,
    });
  });

  it('answers 401 signed_out when the session cannot be renewed', async () => {
    await start({
      sessionCore: {
        forRequest: vi.fn(async () => {
          throw new HeadsetSignedOutError('signed out');
        }),
      },
    });
    const response = await get('/session', { Cookie: await api.login() });
    expect(response.status).toBe(401);
    expect(response.headers.get('x-velvet-session-expired')).toBe('true');
    expect(await response.json()).toEqual({ error: 'signed_out' });
  });

  it('answers 503 session_renewal_unavailable while renewal is down', async () => {
    await start({
      sessionCore: {
        forRequest: vi.fn(async () => {
          throw new HeadsetRenewalUnavailableError('down');
        }),
      },
    });
    const response = await get('/session', { Cookie: await api.login() });
    expect(response.status).toBe(503);
    expect(response.headers.get('retry-after')).toBe('5');
    expect(await response.json()).toEqual({ error: 'session_renewal_unavailable' });
  });

  it('answers a JSON 404 for an unknown path', async () => {
    await start();
    const response = await get('/nope', { Cookie: await api.login() });
    expect(response.status).toBe(404);
    expect(response.headers.get('content-type')).toMatch(/^application\/json/);
    expect(await response.json()).toEqual({ error: 'not_found' });
  });

  it('answers 400 for a malformed body and 413 for one over 16 KiB, through the own parser', async () => {
    await start();
    const cookie = await api.login();
    const post = (body) =>
      fetch(`${api.origin}/api/headset/v1/session`, {
        method: 'POST',
        headers: { Cookie: cookie, 'Content-Type': 'application/json' },
        body,
      });
    const malformed = await post('{"broken"');
    expect(malformed.status).toBe(400);
    expect(malformed.headers.get('cache-control')).toBe('private, no-store');
    expect(await malformed.json()).toEqual({ error: 'invalid_request' });
    const oversized = await post(JSON.stringify({ pad: 'x'.repeat(17 * 1024) }));
    expect(oversized.status).toBe(413);
    expect(oversized.headers.get('cache-control')).toBe('private, no-store');
    expect(await oversized.json()).toEqual({ error: 'payload_too_large' });
  });

  it('refuses a cross-site POST with the session cookie', async () => {
    await start();
    const cookie = await api.login();
    const post = (headers) =>
      fetch(`${api.origin}/api/headset/v1/anything`, {
        method: 'POST',
        headers: { Cookie: cookie, ...headers },
      });
    const crossSite = await post({ Origin: 'https://evil.example' });
    expect(crossSite.status).toBe(403);
    expect((await crossSite.json()).code).toBe('cross_site_request_rejected');
    // The same request from this origin reaches the router.
    const sameOrigin = await post({ Origin: api.origin });
    expect(sameOrigin.status).toBe(404);
  });
});

describe('createHeadsetApiBodyParser', () => {
  it('passes an error that is not a body error on to the next handler', async () => {
    const app = express();
    const failure = new Error('session store down');
    const seen = vi.fn();
    app.use((_req, _res, next) => next(failure));
    app.use('/api/headset/v1', ...createHeadsetApiBodyParser());
    app.use((error, _req, res, _next) => {
      seen(error);
      res.status(500).json({ error: 'handled_later' });
    });
    const server = app.listen(0, '127.0.0.1');
    await once(server, 'listening');
    try {
      const response = await fetch(
        `http://127.0.0.1:${server.address().port}/api/headset/v1/session`
      );
      expect(response.status).toBe(500);
      expect(await response.json()).toEqual({ error: 'handled_later' });
      expect(seen).toHaveBeenCalledWith(failure);
    } finally {
      server.close();
    }
  });
});

describe('the API fixture keeps the session owner apart', () => {
  it('lets only SESSION_OWNER through the session ownerRequest', async () => {
    const fixture = createHeadsetFixture();
    const ownerRequest = sessionOwnerRequest(fixture.owner);
    await expect(
      ownerRequest({ Authorization: 'Bearer device' }, '/api/v1/history')
    ).rejects.toThrow('SESSION_OWNER');
    expect((await ownerRequest(SESSION_OWNER, '/api/v1/history')).status).toBe(200);
  });

  it('refuses SESSION_OWNER on playback.ownerRequest and ownerJson', async () => {
    const { playback } = createHeadsetFixture();
    await expect(playback.ownerRequest(SESSION_OWNER, '/api/v1/history')).rejects.toThrow(
      'SESSION_OWNER'
    );
    await expect(playback.ownerJson(SESSION_OWNER, '/api/v1/history')).rejects.toThrow(
      'SESSION_OWNER'
    );
  });
});

describe('headsetLocale', () => {
  it.each([
    ['', 'en'],
    ['de-AT,de;q=0.9', 'de'],
    ['en-GB,en;q=0.8', 'en-GB'],
    ['xx, pt-BR;q=0.7', 'pt'],
    ['zz', 'en'],
  ])('reads %j as %s', (header, locale) => {
    expect(headsetLocale(header)).toBe(locale);
  });

  it("lists lingui.config.ts's locales", () => {
    const config = fs.readFileSync(
      new URL('../../../../lingui.config.ts', import.meta.url),
      'utf8'
    );
    const listed = config.match(/locales:\s*\[([^\]]*)\]/)[1].match(/'[^']+'/g);
    expect(HEADSET_LOCALES).toEqual(listed.map((locale) => locale.slice(1, -1)));
  });
});

describe('/api/headset/v1 browse', () => {
  let api;
  let fixture;
  let cookie;
  const start = async (options = {}, fixtureOptions = {}) => {
    fixture = createHeadsetFixture(fixtureOptions);
    api = await startHeadsetApiServer(fixture, options);
    cookie = await api.login();
    return api;
  };
  const get = (path) =>
    fetch(`${api.origin}/api/headset/v1${path}`, { headers: { Cookie: cookie } });
  const getJson = async (path) => {
    const response = await get(path);
    return { status: response.status, body: await response.json() };
  };
  const ids = (cards) => cards.map((card) => card.id);
  const projectionOf = (id) => fixtureItem(Number(id.slice(-12))).presentationFormats[0].projection;
  // Writes as the session would, at the fake's current clear generation.
  const ownerWrite = (path, method = 'PUT') =>
    fixture.owner.request(SESSION_OWNER, `${path}?clearGeneration=0`, {
      method,
      body: { positionMs: 15_000, durationMs: 60_000 },
    });
  afterEach(async () => {
    await api?.close();
    api = null;
  });

  it('lists related scenes in 24-row pages, with the list filters', async () => {
    await start();
    const { sceneId } = HEADSET_FIXTURE_IDS;
    const first = await getJson(`/scenes/${sceneId}/related`);
    expect(first.status).toBe(200);
    expect(first.body).toMatchObject({ key: 'related', pageSize: 24 });
    expect(ids(first.body.items)).toEqual(Array.from({ length: 24 }, (_, i) => fixtureUuid(i + 1)));
    expect(api.catalog.listRelatedScenePage).toHaveBeenCalledWith(sceneId, {
      video: '',
      cursor: '',
      limit: 100,
    });
    const next = await getJson(`/scenes/${sceneId}/related?cursor=${first.body.nextCursor}`);
    expect(ids(next.body.items)).toEqual([25, 26, 27, 28, 29, 30].map((i) => fixtureUuid(i)));
    expect(next.body.nextCursor).toBeNull();
    const dome = await getJson(`/scenes/${sceneId}/related?projection=180`);
    expect(api.catalog.listRelatedScenePage).toHaveBeenLastCalledWith(sceneId, {
      video: 'vr',
      cursor: '',
      limit: 100,
    });
    expect(dome.body.items.length).toBeGreaterThan(0);
    expect(
      dome.body.items.every((card) =>
        ['equirectangular_180', 'fisheye_200'].includes(projectionOf(card.id))
      )
    ).toBe(true);
  });

  it('applies blocked content and recommendation feedback as Web does, never the category', async () => {
    await start();
    const { sceneId } = HEADSET_FIXTURE_IDS;
    const row = (action, index) => ({
      action,
      kind: 'scene',
      id: fixtureUuid(index),
      libraryId: 'lib',
      updatedAt: '2026-12-04T00:00:00Z',
    });
    fixture.owner.state.feedback = [row('dismiss', 1), row('less', 2)];
    fixture.owner.state.visual = {
      contentCategory: 'gay',
      excludedEntities: { performers: [{ id: fixtureUuid(800), name: 'Performer 0' }] },
    };
    // Scene n has performer 800 + n % 3, so multiples of 3 are blocked.
    const kept = Array.from({ length: 30 }, (_, i) => i + 1).filter((i) => i % 3 !== 0 && i > 2);
    expect(ids((await getJson(`/scenes/${sceneId}/related`)).body.items)).toEqual(
      [...kept, 2].map((i) => fixtureUuid(i))
    );
    // Personalization off: feedback no longer applies; blocked content still does.
    fixture.owner.state.mode = 'off';
    expect(ids((await getJson(`/scenes/${sceneId}/related`)).body.items).slice(0, 3)).toEqual(
      [1, 2, 4].map((i) => fixtureUuid(i))
    );
  });

  it('answers 400 for a scene id that is not a UUID, and 404 when Core has no such scene', async () => {
    await start();
    expect(await getJson('/scenes/nope/related')).toEqual({
      status: 400,
      body: { error: 'invalid_request' },
    });
    api.catalog.listRelatedScenePage.mockRejectedValueOnce(
      Object.assign(new Error('gone'), { status: 404 })
    );
    expect(await getJson(`/scenes/${HEADSET_FIXTURE_IDS.missingId}/related`)).toEqual({
      status: 404,
      body: { error: 'not_found' },
    });
  });

  it('lists 24 VR 360 cards newest first, and its cursor reads on to the end', async () => {
    await start();
    const first = await getJson('/lists/new?projection=360&video=vr');
    expect(first.status).toBe(200);
    expect(first.body).toMatchObject({ key: 'new', pageSize: 24 });
    expect(first.body.items).toHaveLength(24);
    expect(first.body.items.every((card) => projectionOf(card.id) === 'equirectangular_360')).toBe(
      true
    );
    expect(first.body.items[0]).toMatchObject({ vr: expect.any(Boolean), favorite: false });
    expect(api.catalog.listScenePage).toHaveBeenCalledWith(
      expect.objectContaining({ sort: 'created_at', video: 'vr', limit: 100, cursor: '' })
    );
    const next = await getJson(
      `/lists/new?projection=360&video=vr&cursor=${first.body.nextCursor}`
    );
    expect(next.body.items).toHaveLength(6);
    expect(next.body.nextCursor).toBeNull();
    expect(new Set([...ids(first.body.items), ...ids(next.body.items)]).size).toBe(30);
  });

  it('passes the account content category and tag to Core, and sorts released and all', async () => {
    await start();
    fixture.owner.state.visual = { contentCategory: 'gay' };
    const tagId = fixtureUuid(870);
    await getJson(`/lists/released?tagId=${tagId}`);
    expect(api.catalog.listScenePage).toHaveBeenLastCalledWith(
      expect.objectContaining({ sort: 'release_date', category: 'gay', tagId })
    );
    await getJson('/lists/all');
    expect(api.catalog.listScenePage).toHaveBeenLastCalledWith(
      expect.objectContaining({ sort: 'title', direction: 'asc', category: 'gay' })
    );
    fixture.owner.state.visual = { contentCategory: 'all' };
    await getJson('/lists/new');
    expect(api.catalog.listScenePage.mock.lastCall[0].category).toBeUndefined();
  });

  it('accepts a version 7 tag id in a list', async () => {
    await start();
    const v7TagId = '0195f3a2-1111-7000-8000-000000000002';
    expect((await getJson(`/lists/new?tagId=${v7TagId}`)).status).toBe(200);
    expect(api.catalog.listScenePage).toHaveBeenLastCalledWith(
      expect.objectContaining({ tagId: v7TagId })
    );
  });

  it.each([
    '/lists/new?video=both',
    '/lists/new?projection=270',
    '/lists/new?tagId=not-a-uuid',
    '/lists/new?cursor=%25%25%25',
    '/lists/new?video=flat&projection=180',
    '/search?q=',
  ])('answers 400 invalid_request for %s', async (path) => {
    await start();
    expect(await getJson(path)).toEqual({ status: 400, body: { error: 'invalid_request' } });
  });

  it('answers 404 for an unknown list or directory kind', async () => {
    await start();
    expect((await getJson('/lists/nope')).status).toBe(404);
    expect((await getJson('/directories/group')).status).toBe(404);
    expect((await getJson('/directories/studio/not-a-uuid/scenes')).status).toBe(404);
  });

  it('lists the collection as Core orders it, newest first, all favorites', async () => {
    await start({}, { favorites: [fixtureUuid(9), HEADSET_FIXTURE_IDS.sceneId] });
    await ownerWrite(`/api/v1/libraries/lib/scenes/${fixtureUuid(4)}/favorite`);
    const { status, body } = await getJson('/lists/collection');
    expect(status).toBe(200);
    expect(body.key).toBe('collection');
    expect(ids(body.items)).toEqual([fixtureUuid(4), fixtureUuid(9), HEADSET_FIXTURE_IDS.sceneId]);
    expect(body.items.every((card) => card.favorite === true)).toBe(true);
    expect(body.nextCursor).toBeNull();
  });

  it('lists nothing for continue and history with personalization off', async () => {
    await start();
    fixture.owner.state.mode = 'off';
    await ownerWrite(`/api/v1/libraries/lib/scenes/${fixtureUuid(4)}/resume`);
    fixture.owner.state.history = [{ sceneId: fixtureUuid(4), viewedAt: '2026-12-01T00:00:00Z' }];
    for (const key of ['continue', 'history']) {
      expect((await getJson(`/lists/${key}`)).body).toEqual({
        key,
        pageSize: 24,
        items: [],
        nextCursor: null,
      });
    }
  });

  it('lists continue with progress, and history newest first in 24-row pages', async () => {
    await start();
    await ownerWrite(`/api/v1/libraries/lib/scenes/${fixtureUuid(4)}/resume`);
    const continuing = await getJson('/lists/continue');
    expect(continuing.body.items).toEqual([
      expect.objectContaining({ id: fixtureUuid(4), progress: 0.25 }),
    ]);
    fixture.owner.state.history = Array.from({ length: 30 }, (_, index) => ({
      sceneId: fixtureUuid(index + 1),
      viewedAt: new Date(Date.UTC(2026, 0, 1 + index)).toISOString(),
    }));
    const first = await getJson('/lists/history');
    expect(first.body.items).toHaveLength(24);
    expect(first.body.items[0].id).toBe(fixtureUuid(30));
    const next = await getJson(`/lists/history?cursor=${first.body.nextCursor}`);
    expect(ids(next.body.items)).toEqual([6, 5, 4, 3, 2, 1].map((index) => fixtureUuid(index)));
    // Scene 4 has a resume point, so its card shows progress on any list.
    expect(next.body.items[2].progress).toBe(0.25);
    expect(next.body.nextCursor).toBeNull();
  });

  it('shows progress on every continue card, past the rail’s first 100', async () => {
    await start();
    for (let index = 1; index <= 110; index += 1) {
      fixture.owner.state.resume.set(fixtureUuid(index), {
        positionMs: 30_000,
        durationMs: 60_000,
      });
    }
    let page = await getJson('/lists/continue');
    const cards = [...page.body.items];
    while (page.body.nextCursor) {
      page = await getJson(`/lists/continue?cursor=${page.body.nextCursor}`);
      cards.push(...page.body.items);
    }
    expect(cards).toHaveLength(110);
    expect(cards.every((card) => card.progress === 0.5)).toBe(true);
  });

  it('shows card progress for the 200 most recent unfinished scenes, as Web’s cards do', async () => {
    await start();
    const page = (await getJson('/lists/new')).body.items;
    // The page's own resume points, then 150 newer ones: past a 100-row window.
    for (const card of page) {
      fixture.owner.state.resume.set(card.id, { positionMs: 30_000, durationMs: 60_000 });
    }
    for (let index = 0; index < 150; index += 1) {
      fixture.owner.state.resume.set(fixtureUuid(5000 + index), {
        positionMs: 1000,
        durationMs: 60_000,
      });
    }
    const again = (await getJson('/lists/new')).body.items;
    expect(again.every((card) => card.progress === 0.5)).toBe(true);
    expect(fixture.owner.request).toHaveBeenCalledWith(
      SESSION_OWNER,
      '/api/v1/libraries/lib/continue?limit=200'
    );
  });

  it('shows no card progress with personalization off, as Web’s cards', async () => {
    await start();
    fixture.owner.state.resume.set(fixtureUuid(1), { positionMs: 30_000, durationMs: 60_000 });
    fixture.owner.state.mode = 'off';
    const cards = (await getJson('/lists/new')).body.items;
    expect(cards.find((card) => card.id === fixtureUuid(1)).progress).toBeNull();
  });

  it('lists Following: scenes of followed studios newest first, empty without follows', async () => {
    await start();
    expect(await getJson('/lists/following')).toEqual({
      status: 200,
      body: { key: 'following', pageSize: 24, items: [], nextCursor: null },
    });
    expect(api.catalog.listScenePage).not.toHaveBeenCalled();
    const followed = fixtureUuid(850);
    fixture.owner.state.entityFavorites.studios.set(followed, { name: 'Studio 0' });
    fixture.owner.state.visual = { contentCategory: 'straight' };
    const first = await getJson('/lists/following');
    expect(api.catalog.listScenePage).toHaveBeenCalledWith(
      expect.objectContaining({
        sort: 'created_at',
        anyStudioId: [followed],
        category: 'straight',
        limit: 100,
        cursor: '',
      })
    );
    expect(first.body.items).toHaveLength(24);
    expect(first.body.items.every((card) => card.studio?.id === followed)).toBe(true);
    expect(first.body.nextCursor).not.toBeNull();
  });

  it('asks Core for at most the 50 most recently followed studios', async () => {
    await start();
    for (let index = 0; index < 55; index += 1) {
      fixture.owner.state.entityFavorites.studios.set(fixtureUuid(700 + index), {
        name: `Studio ${index}`,
      });
    }
    await getJson('/lists/following');
    const [query] = api.catalog.listScenePage.mock.calls.at(-1);
    expect(query.anyStudioId).toEqual(Array.from({ length: 50 }, (_, i) => fixtureUuid(700 + i)));
  });

  it('answers 503 personal_data_unavailable for personal lists without user data', async () => {
    const down = Object.assign(new Error('down'), { status: 503 });
    await start({
      sessionCore: {
        forRequest: vi.fn(async () => ({
          catalog: headsetApiCatalog(fixture),
          owner: { json: vi.fn(async () => Promise.reject(down)) },
          ownerRequest: vi.fn(),
          accountId: 'acct-1',
        })),
      },
    });
    for (const key of ['collection', 'continue', 'history', 'following']) {
      expect(await getJson(`/lists/${key}`)).toEqual({
        status: 503,
        body: { error: 'personal_data_unavailable' },
      });
    }
    // Catalog lists still answer, without favorite or progress.
    const list = await getJson('/lists/new');
    expect(list.status).toBe(200);
    expect(list.body.items[0]).toMatchObject({ favorite: null, progress: null });
  });

  it('answers 503 personal_data_unavailable for personal lists with authentication off', async () => {
    await start({ authDisabled: true });
    expect(await getJson('/lists/collection')).toEqual({
      status: 503,
      body: { error: 'personal_data_unavailable' },
    });
    expect((await getJson('/lists/new')).body.items[0].favorite).toBeNull();
  });

  it('answers /home with Core reads, cards on every scene', async () => {
    await start({}, { favorites: [fixtureUuid(9)] });
    fixture.owner.state.visual = { contentCategory: 'straight' };
    fixture.owner.state.entityFavorites.performers.set(fixtureUuid(800), { name: 'Performer 0' });
    fixture.owner.state.history = [
      { sceneId: fixtureUuid(2), viewedAt: '2026-11-01T00:00:00Z' },
      { sceneId: fixtureUuid(3), viewedAt: '2026-12-01T00:00:00Z' },
    ];
    await ownerWrite(`/api/v1/libraries/lib/scenes/${fixtureUuid(9)}/resume`);
    const { status, body } = await getJson('/home?video=vr');
    expect(status).toBe(200);
    expect(Object.keys(body).sort()).toEqual(
      [
        'libraryId',
        'catalog',
        'candidates',
        'extra',
        'history',
        'directory',
        'favorites',
        'feedback',
        'continueWatching',
        'settings',
      ].sort()
    );
    expect(body.libraryId).toBe('lib');
    expect(body.catalog).toHaveLength(40);
    expect(body.catalog[0].card).toMatchObject({ id: body.catalog[0].id });
    expect(api.catalog.listScenePage).toHaveBeenCalledWith(
      expect.objectContaining({ sort: 'created_at', limit: 40, video: 'vr', category: 'straight' })
    );
    expect(api.catalog.listRecommendationPage).toHaveBeenCalledWith(
      expect.objectContaining({
        personal: true,
        seed: 'home-v1',
        limit: 100,
        video: 'vr',
        category: 'straight',
      })
    );
    expect(body.candidates[0]).toMatchObject({
      sources: ['exploration'],
      reasons: [{ code: 'discovery', entities: [] }],
      scene: { card: { id: fixtureUuid(1) } },
    });
    expect(body.extra).toEqual([]);
    expect(body.history.map((entry) => entry.sceneId)).toEqual([fixtureUuid(3), fixtureUuid(2)]);
    expect(api.catalog.listEntityDirectoryPage).toHaveBeenCalledWith('performer', {
      sort: 'created_at',
      limit: 100,
      video: 'vr',
      category: 'straight',
    });
    expect(body.directory).toHaveLength(30);
    expect(body.favorites.performers).toEqual([
      expect.objectContaining({ id: fixtureUuid(800), name: 'Performer 0' }),
    ]);
    expect(body.favorites.scenes[0].scene.card).toMatchObject({
      id: fixtureUuid(9),
      favorite: true,
    });
    expect(body.feedback).toEqual([]);
    expect(body.continueWatching[0]).toMatchObject({
      positionMs: 15_000,
      scene: { card: { id: fixtureUuid(9), progress: 0.25 } },
    });
    expect(body.settings).toEqual({
      preferences: { recommendationMode: 'account' },
      visual: { contentCategory: 'straight' },
    });
  });

  it('answers /home when every owner read fails: catalog filled, personal keys null', async () => {
    await start({
      sessionCore: {
        forRequest: vi.fn(async () => ({
          catalog: headsetApiCatalog(fixture),
          owner: { json: vi.fn(async () => Promise.reject(new Error('down'))) },
          ownerRequest: vi.fn(),
          accountId: 'acct-1',
        })),
      },
    });
    const { status, body } = await getJson('/home');
    expect(status).toBe(200);
    expect(body.catalog).toHaveLength(40);
    expect(body.catalog[0].card).toMatchObject({ favorite: null, progress: null });
    for (const key of ['history', 'favorites', 'feedback', 'continueWatching', 'settings']) {
      expect(body[key]).toBeNull();
    }
    // Without preferences the library's recommendations stand in.
    expect(api.catalog.listRecommendationPage.mock.lastCall[0].personal).toBe(false);
  });

  it('answers 401 signed_out when the session ends during an owner read', async () => {
    await start({
      sessionCore: {
        forRequest: vi.fn(async () => ({
          catalog: headsetApiCatalog(fixture),
          owner: {
            json: vi.fn(async () => Promise.reject(new HeadsetSignedOutError('signed out'))),
          },
          ownerRequest: vi.fn(),
          accountId: 'acct-1',
        })),
      },
    });
    for (const path of ['/home', '/lists/new', '/lists/collection']) {
      const response = await get(path);
      expect(response.status).toBe(401);
      expect(response.headers.get('x-velvet-session-expired')).toBe('true');
    }
  });

  it('pages a directory, passing its cursor and the category through', async () => {
    await start();
    fixture.owner.state.visual = { contentCategory: 'trans' };
    const first = await getJson('/directories/performer?video=vr&sort=recent');
    expect(first.status).toBe(200);
    expect(first.body.items).toHaveLength(24);
    expect(first.body.total).toBe(30);
    expect(first.body.items[1]).toEqual({
      id: fixtureUuid(901),
      name: 'performer 1',
      image: '/api/v1/entities/1/art',
      sceneCount: 1,
    });
    expect(first.body.items[0].image).toBeNull();
    expect(api.catalog.listEntityDirectoryPage).toHaveBeenLastCalledWith('performer', {
      video: 'vr',
      cursor: '',
      limit: 24,
      sort: 'created_at',
      category: 'trans',
    });
    const tags = await getJson(`/directories/tag?cursor=${first.body.nextCursor}`);
    expect(api.catalog.listEntityDirectoryPage).toHaveBeenLastCalledWith('tag', {
      cursor: 'core-c24',
      limit: 24,
      sort: 'name',
    });
    expect(tags.body.items).toHaveLength(6);
    expect(tags.body.nextCursor).toBeNull();
    expect(tags.body.total).toBe(30);
  });

  it('leaves blocked studios, performers and tags out of their directories', async () => {
    await start();
    // Fixture rows are fixtureUuid(900) and up. Core takes 50 of a kind; the rest go after the read.
    const blocks = (first) =>
      Array.from({ length: 51 }, (_, index) => ({
        id: fixtureUuid(first + index),
        name: 'Blocked',
      }));
    fixture.owner.state.visual = {
      excludedEntities: {
        performers: [{ id: fixtureUuid(901), name: 'performer 1' }],
        studios: blocks(855),
        scenes: [{ id: fixtureUuid(902), name: 'Scene' }],
      },
    };
    const rows = async (kind) => ids((await getJson(`/directories/${kind}`)).body.items);
    const sent = () => api.catalog.listEntityDirectoryPage.mock.lastCall[1].excludeEntityId;
    const performers = await rows('performer');
    expect(sent()).toEqual([fixtureUuid(901)]);
    expect(performers).toHaveLength(23);
    expect(performers).not.toContain(fixtureUuid(901));
    // Only its own kind counts.
    expect(performers).toContain(fixtureUuid(902));
    const studios = await rows('studio');
    expect(sent()).toEqual(
      blocks(855)
        .slice(0, 50)
        .map(({ id }) => id)
    );
    expect(studios).not.toContain(fixtureUuid(905));
    expect(studios).toContain(fixtureUuid(906));
    await rows('tag');
    expect(sent()).toBeUndefined();
    // Settings that cannot be read block nothing, as in the other lists.
    fixture.owner.state.unreadable = '/api/v1/user-settings/visual';
    expect(await rows('performer')).toHaveLength(24);
  });

  it('answers total null when Core gives no finite total', async () => {
    await start();
    const real = api.catalog.listEntityDirectoryPage;
    api.catalog.listEntityDirectoryPage = async (...args) => ({
      ...(await real(...args)),
      total: undefined,
    });
    const response = await getJson('/directories/performer');
    expect(response.status).toBe(200);
    expect(response.body.total).toBeNull();
  });

  it('answers 409 cursor_expired and maps a Core 403 to 404', async () => {
    await start();
    const failing = (status) =>
      vi.fn(async () => {
        throw Object.assign(new Error('core'), { status });
      });
    api.catalog.listEntityDirectoryPage = failing(409);
    expect(await getJson('/directories/studio')).toEqual({
      status: 409,
      body: { error: 'cursor_expired' },
    });
    api.catalog.listEntityDirectoryPage = failing(403);
    expect(await getJson('/directories/studio')).toEqual({
      status: 404,
      body: { error: 'not_found' },
    });
    api.catalog.listScenePage = failing(409);
    expect(await getJson('/lists/new')).toEqual({
      status: 409,
      body: { error: 'cursor_expired' },
    });
    // Only list and directory reads restart: another Core 409 is no cursor of ours.
    api.catalog.searchDiscovery = failing(409);
    expect(await getJson('/suggest?q=st')).toEqual({
      status: 400,
      body: { error: 'invalid_request' },
    });
  });

  it('answers 409 cursor_expired when Core refuses a cursor bound to another category', async () => {
    await start();
    const first = await getJson('/directories/studio');
    const cursor = first.body.nextCursor;
    const failing = (status) =>
      vi.fn(async () => {
        throw Object.assign(new Error('core'), { status });
      });
    api.catalog.listEntityDirectoryPage = failing(400);
    expect(await getJson(`/directories/studio?cursor=${cursor}`)).toEqual({
      status: 409,
      body: { error: 'cursor_expired' },
    });
    // With no cursor sent, a Core 400 stays a bad request.
    expect(await getJson('/directories/studio')).toEqual({
      status: 400,
      body: { error: 'invalid_request' },
    });
    const page = await getJson('/lists/new?projection=360&video=vr');
    expect(page.body.nextCursor).toEqual(expect.any(String));
    api.catalog.listScenePage = failing(400);
    expect(await getJson('/lists/new')).toEqual({
      status: 400,
      body: { error: 'invalid_request' },
    });
    expect(
      await getJson(`/lists/new?projection=360&video=vr&cursor=${page.body.nextCursor}`)
    ).toEqual({ status: 409, body: { error: 'cursor_expired' } });
  });

  it('falls back to the library’s recommendations when the account’s cannot be read', async () => {
    await start();
    const read = api.catalog.listRecommendationPage.getMockImplementation();
    api.catalog.listRecommendationPage.mockImplementation(async (options) => {
      if (options.personal) throw Object.assign(new Error('down'), { status: 503 });
      return read(options);
    });
    const { status, body } = await getJson('/home');
    expect(status).toBe(200);
    expect(body.candidates).toHaveLength(3);
    expect(
      api.catalog.listRecommendationPage.mock.calls.map(([options]) => options.personal)
    ).toEqual([true, false]);
  });

  it('reads the account’s recommendations only in account mode, as Web’s Home does', async () => {
    await start();
    for (const [mode, personal] of [
      ['account', true],
      ['local', false],
      ['off', false],
    ]) {
      fixture.owner.state.mode = mode;
      expect((await getJson('/home')).status).toBe(200);
      expect(api.catalog.listRecommendationPage.mock.lastCall[0].personal, mode).toBe(personal);
    }
  });

  it('leaves hidden-category scenes out of continue and history, but not the collection', async () => {
    const plain = fixtureUuid(5);
    const gay = fixtureUuid(6);
    await start({}, { favorites: [gay, plain] });
    const read = api.catalog.listScenesByIds;
    api.catalog.listScenesByIds = vi.fn(async (ids) =>
      (await read(ids)).map((item) =>
        item.id === gay ? { ...item, tags: [{ id: fixtureUuid(880), name: 'Gay' }] } : item
      )
    );
    fixture.owner.state.visual = { contentCategory: 'straight' };
    for (const id of [plain, gay]) {
      await ownerWrite(`/api/v1/libraries/lib/scenes/${id}/resume`);
    }
    fixture.owner.state.history = [
      { sceneId: gay, viewedAt: '2026-12-02T00:00:00Z' },
      { sceneId: plain, viewedAt: '2026-12-01T00:00:00Z' },
    ];
    expect(ids((await getJson('/lists/continue')).body.items)).toEqual([plain]);
    expect(ids((await getJson('/lists/history')).body.items)).toEqual([plain]);
    expect(ids((await getJson('/lists/collection')).body.items)).toEqual([gay, plain]);
    fixture.owner.state.visual = { contentCategory: 'gay' };
    expect(ids((await getJson('/lists/history')).body.items)).toEqual([gay]);
  });

  it('applies blocked content as Web does: Core lists and history, not the collection', async () => {
    const blockedPerformer = fixtureUuid(800);
    // Fixture scene n has performer 800 + n % 3: scenes 3 and 6 carry the blocked one.
    await start({}, { favorites: [fixtureUuid(3)] });
    fixture.owner.state.visual = {
      excludedEntities: {
        performers: [{ id: blockedPerformer, name: 'Performer 0' }],
        scenes: [{ id: fixtureUuid(4), name: 'Scene 4' }],
      },
    };
    const list = await getJson('/lists/new');
    expect(api.catalog.listScenePage).toHaveBeenLastCalledWith(
      expect.objectContaining({
        excludePerformerId: [blockedPerformer],
        excludeSceneId: [fixtureUuid(4)],
      })
    );
    // The fixture catalog ignores exclusions; the walk still drops what Core would have.
    expect(list.body.items).toHaveLength(24);
    expect(
      list.body.items.some((card) => card.performers.some((p) => p.id === blockedPerformer))
    ).toBe(false);
    expect(ids(list.body.items)).not.toContain(fixtureUuid(4));
    fixture.owner.state.history = [3, 4, 5].map((index) => ({
      sceneId: fixtureUuid(index),
      viewedAt: `2026-12-0${index}T00:00:00Z`,
    }));
    expect(ids((await getJson('/lists/history')).body.items)).toEqual([fixtureUuid(5)]);
    expect(ids((await getJson('/lists/collection')).body.items)).toEqual([fixtureUuid(3)]);
  });

  it('lists an entity’s scenes and searches scenes by title', async () => {
    await start();
    const studioId = fixtureUuid(850);
    const studio = await getJson(`/directories/studio/${studioId}/scenes?video=flat`);
    expect(studio.body).toMatchObject({ key: 'studio', pageSize: 24 });
    expect(studio.body.items).toHaveLength(24);
    expect(api.catalog.listScenePage).toHaveBeenLastCalledWith(
      expect.objectContaining({ studioId, video: 'flat', limit: 100 })
    );
    const tagId = fixtureUuid(870);
    await getJson(`/directories/tag/${tagId}/scenes?tagId=${fixtureUuid(871)}`);
    expect(api.catalog.listScenePage.mock.lastCall[0].tagId).toEqual([tagId, fixtureUuid(871)]);
    const found = await getJson('/search?q=Scene');
    expect(found.body).toMatchObject({ key: 'search', pageSize: 24 });
    expect(api.catalog.listScenePage).toHaveBeenLastCalledWith(
      expect.objectContaining({ query: 'Scene' })
    );
  });

  it('suggests at most 8 per group, each opening its target', async () => {
    await start();
    const { status, body } = await getJson('/suggest?q=st');
    expect(status).toBe(200);
    expect(body.query).toBe('st');
    expect(api.catalog.searchDiscovery).toHaveBeenCalledWith('st', {
      kinds: ['scene', 'performer', 'studio', 'tag'],
      limit: 50,
    });
    const { performers, studios, tags, scenes } = body.groups;
    expect([performers, studios, tags, scenes].map((group) => group.length)).toEqual([8, 8, 3, 8]);
    for (const [kind, group] of Object.entries({
      performer: performers,
      studio: studios,
      tag: tags,
      scene: scenes,
    })) {
      for (const entry of group) expect(entry.open).toEqual({ kind, id: entry.id });
    }
    expect(performers[0]).toEqual({
      id: fixtureUuid(600),
      name: 'Star 0',
      image: '/api/v1/performers/0/art',
      open: { kind: 'performer', id: fixtureUuid(600) },
    });
    expect(performers[1].image).toBeNull();
    // Scene images come from one read of the scenes: scene 7's artwork is still waiting.
    expect(api.catalog.listScenesByIds).toHaveBeenCalledTimes(1);
    expect(scenes.find((entry) => entry.id === fixtureUuid(7)).image).toBeNull();
    expect(scenes[0].image).toBe(fixtureItem(1).artworkUrl);
    for (const q of ['s', 'x'.repeat(201)]) {
      expect((await getJson(`/suggest?q=${q}`)).body).toEqual({ query: q, groups: {} });
    }
  });

  it('applies the content category and leaves blocked content out of the suggestions', async () => {
    await start();
    fixture.owner.state.visual = {
      contentCategory: 'gay',
      excludedEntities: {
        performers: [
          { id: fixtureUuid(600), name: 'Star 0' },
          // Scenes 3 and 6 of the suggested ones carry it.
          { id: fixtureUuid(800), name: 'Performer 0' },
        ],
        studios: [{ id: fixtureUuid(701), name: 'Studio 1' }],
        tags: [{ id: fixtureUuid(752), name: 'Style 2' }],
        scenes: [{ id: fixtureUuid(1), name: 'Scene 1' }],
      },
    };
    const { groups } = (await getJson('/suggest?q=st')).body;
    expect(api.catalog.searchDiscovery).toHaveBeenLastCalledWith('st', {
      kinds: ['scene', 'performer', 'studio', 'tag'],
      limit: 50,
      category: 'gay',
      excludePerformerId: [fixtureUuid(600), fixtureUuid(800)],
      excludeStudioId: [fixtureUuid(701)],
      excludeTagId: [fixtureUuid(752)],
      excludeSceneId: [fixtureUuid(1)],
    });
    // The fixture's search ignores them; what Core would have left out is dropped all the same.
    expect(ids(groups.performers)).toEqual(
      Array.from({ length: 8 }, (_, index) => fixtureUuid(601 + index))
    );
    expect(ids(groups.studios)).not.toContain(fixtureUuid(701));
    expect(groups.studios).toHaveLength(8);
    expect(ids(groups.tags)).toEqual([fixtureUuid(750), fixtureUuid(751)]);
    expect(ids(groups.scenes)).toEqual([2, 4, 5, 7, 8].map((index) => fixtureUuid(index)));
    fixture.owner.state.unreadable = '/api/v1/user-settings/visual';
    expect((await getJson('/suggest?q=st')).body.groups.performers[0].id).toBe(fixtureUuid(600));
  });

  it('never sends the session tokens in a browse answer', async () => {
    await start({}, { favorites: [fixtureUuid(9)] });
    for (const path of [
      '/home',
      '/lists/new',
      '/lists/released',
      '/lists/all',
      '/lists/collection',
      '/lists/continue',
      '/lists/history',
      '/directories/studio',
      `/directories/studio/${fixtureUuid(850)}/scenes`,
      '/search?q=Scene',
      '/suggest?q=st',
    ]) {
      const response = await get(path);
      expect(response.status, path).toBe(200);
      const text = await response.text();
      expect(text).not.toContain('session-token');
      expect(text).not.toContain('refresh-token');
    }
  });
});

describe('/api/headset/v1 scenes, playback and personal writes', () => {
  const { sceneId, offlineId, missingId } = HEADSET_FIXTURE_IDS;
  const QUEST3_LIMITS = {
    maxWidth: 8192,
    maxHeight: 8192,
    videoCodecs: ['h264', 'hevc', 'vp9', 'av1'],
    maxHevcLevel: 61,
  };
  let api;
  let fixture;
  let cookie;
  let logger;
  // `sessionCore(fixture)` replaces the fixture's session core.
  const start = async (options = {}, fixtureOptions = {}, sessionCore) => {
    logger = { error: vi.fn(), warn: vi.fn(), info: vi.fn(), debug: vi.fn(), notice: vi.fn() };
    fixture = createHeadsetFixture({ logger, ...fixtureOptions });
    api = await startHeadsetApiServer(fixture, {
      ...options,
      ...(sessionCore ? { sessionCore: sessionCore(fixture) } : {}),
    });
    cookie = await api.login();
  };
  const call = async (method, path, body, who = cookie) => {
    const response = await fetch(`${api.origin}/api/headset/v1${path}`, {
      method,
      headers: {
        ...(who ? { Cookie: who } : {}),
        ...(body === undefined ? {} : { 'Content-Type': 'application/json' }),
      },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    });
    const text = await response.text();
    return { status: response.status, body: text ? JSON.parse(text) : null, text };
  };
  // An events path from a play answer, relative to the API mount.
  const eventsOf = (play) => play.events.slice('/api/headset/v1'.length);
  const resumeAt = (id, positionMs) =>
    fixture.owner.state.resume.set(id, { positionMs, durationMs: 60_000 });
  const ids = (cards) => cards.map((card) => card.id);
  // The session core over the fixture with another account id.
  const sessionWithAccount = (accountId) => (current) => ({
    forRequest: vi.fn(async () => ({
      catalog: headsetApiCatalog(current),
      owner: { json: (path) => current.owner.json(SESSION_OWNER, path) },
      ownerRequest: sessionOwnerRequest(current.owner),
      accountId,
    })),
  });
  afterEach(async () => {
    await api?.close();
    api = null;
  });

  const TIMELINE = '/api/v1/libraries/lib/generated-assets/vtt-1/content';
  // The fixture scene with a ready generated timeline and two markers.
  const withTimeline = () => {
    const scene = sceneOf(sceneId);
    scene.editions[0].presentations[0].renditions[0].seekAssets = [
      { type: 'vtt', status: 'ready', url: TIMELINE },
    ];
    api.catalog.getSceneDetails.mockImplementation(async () => ({
      scene,
      summary: { ...summaryOf(sceneId), studios: [{ ...HEADSET_API_STUDIO }] },
      markers: [
        { id: 'm2', title: 'Second', startMs: 30_000, endMs: null, editionTimings: [] },
        {
          id: 'm1',
          title: 'Intro',
          startMs: 0,
          endMs: 5000,
          editionTimings: [{ editionId: 'edition-1', startMs: 1000, endMs: 6000 }],
        },
      ],
    }));
  };

  it('names the chapters and the seek preview sheet on the panel', async () => {
    await start();
    withTimeline();
    api.catalog.fetchResource = vi.fn(async () => new Response(fixtureSeekTimeline(6, 4)));
    const { status, body, text } = await call('GET', `/scenes/${sceneId}`);
    expect(status).toBe(200);
    expect(api.catalog.fetchResource).toHaveBeenCalledWith(TIMELINE, {
      signal: expect.any(AbortSignal),
    });
    expect(body.chapters).toEqual([
      { startMs: 1000, endMs: 6000, title: 'Intro' },
      { startMs: 30_000, endMs: null, title: 'Second' },
    ]);
    expect(body.seek).toEqual({
      url: '/api/v1/libraries/lib/generated-assets/sprite-1/content',
      intervalMs: 10_000,
      columns: 4,
      rows: 2,
      tileWidth: 160,
      tileHeight: 90,
    });
    // The timeline itself never reaches the Hub.
    expect(text).not.toContain('vtt-1');
  });

  it('answers the panel with seek null when the timeline cannot be read', async () => {
    await start();
    withTimeline();
    for (const read of [
      async () => new Response('gone', { status: 404 }),
      async () => new Response('WEBVTT\n\n'),
      async () =>
        new Response(fixtureSeekTimeline(6, 4), { headers: { 'content-length': '2000000' } }),
      // A body past the cap with no content length.
      async () => new Response('x'.repeat(1_000_001)),
      // A timeout aborts the read.
      async () => {
        throw new DOMException('timed out', 'TimeoutError');
      },
      async () => {
        throw new Error('down');
      },
    ]) {
      api.catalog.fetchResource = vi.fn(read);
      const { status, body } = await call('GET', `/scenes/${sceneId}`);
      expect(status).toBe(200);
      expect(body.seek).toBeNull();
      expect(body.chapters).toHaveLength(2);
    }
  });

  it('answers 401 when the session ends during the timeline read', async () => {
    await start();
    withTimeline();
    api.catalog.fetchResource = vi.fn(async () => {
      throw new HeadsetSignedOutError('signed out');
    });
    const response = await fetch(`${api.origin}/api/headset/v1/scenes/${sceneId}`, {
      headers: { Cookie: cookie },
    });
    expect(response.status).toBe(401);
    expect(response.headers.get('x-velvet-session-expired')).toBe('true');
  });

  it('reads no timeline for a scene without one', async () => {
    await start();
    const { body } = await call('GET', `/scenes/${sceneId}`);
    expect(body.seek).toBeNull();
    expect(body.chapters).toEqual([{ startMs: 0, endMs: 5000, title: 'Intro' }]);
    expect(api.catalog.fetchResource).not.toHaveBeenCalled();
  });

  it('answers the panel of an available scene with qualities, resume and personal fields', async () => {
    await start();
    resumeAt(sceneId, 15_000);
    const { status, body } = await call('GET', `/scenes/${sceneId}`);
    expect(status).toBe(200);
    expect(body).toMatchObject({
      playable: true,
      reason: null,
      resumeMs: 15_000,
      favorite: false,
      studioFollowed: false,
      personalization: true,
    });
    expect(body.qualities.length).toBeGreaterThanOrEqual(1);
    expect(body.scene.studio).toEqual(HEADSET_API_STUDIO);
    expect(api.catalog.getSceneDetails).toHaveBeenCalledWith(sceneId, { actingAccount: 'acct-1' });
    expect(fixture.playback.ownerRequest).not.toHaveBeenCalled();
  });

  it('answers the panel of an offline scene with a reason and no media', async () => {
    await start();
    const { status, body, text } = await call('GET', `/scenes/${offlineId}`);
    expect(status).toBe(200);
    expect(body).toMatchObject({ playable: false, reason: 'no_file', qualities: [] });
    expect(text).not.toContain('/deovr/m/');
  });

  it('answers 400 for a scene id that is not a UUID, and 404 for a missing or refused scene', async () => {
    await start();
    expect(await call('GET', '/scenes/not-a-uuid')).toMatchObject({
      status: 400,
      body: { error: 'invalid_request' },
    });
    expect(await call('GET', `/scenes/${missingId}`)).toMatchObject({
      status: 404,
      body: { error: 'not_found' },
    });
    api.catalog.getSceneDetails.mockRejectedValueOnce(
      Object.assign(new Error('core'), { status: 403 })
    );
    expect((await call('GET', `/scenes/${sceneId}`)).status).toBe(404);
  });

  it('accepts a version 7 scene id', async () => {
    await start();
    api.catalog.getSceneDetails.mockClear();
    const v7Id = '0195f3a2-1111-7000-8000-000000000001';
    expect((await call('GET', `/scenes/${v7Id}`)).status).not.toBe(400);
    expect(api.catalog.getSceneDetails).toHaveBeenCalledWith(v7Id, expect.anything());
  });

  it('answers the panel with null personal fields when owner reads fail', async () => {
    await start({}, {}, (current) => ({
      forRequest: vi.fn(async () => ({
        catalog: headsetApiCatalog(current),
        owner: { json: vi.fn(async () => Promise.reject(new Error('down'))) },
        ownerRequest: vi.fn(),
        accountId: 'acct-1',
      })),
    }));
    const { status, body } = await call('GET', `/scenes/${sceneId}`);
    expect(status).toBe(200);
    expect(body).toMatchObject({
      playable: true,
      favorite: null,
      studioFollowed: null,
      resumeMs: null,
    });
  });

  it('plays with Quest 3 limits: same-origin grant URLs, a ranged original and an events URL', async () => {
    await start({}, { mediaBytes: true });
    resumeAt(sceneId, 15_000);
    const { status, body } = await call('POST', `/scenes/${sceneId}/play`, {
      limits: QUEST3_LIMITS,
    });
    expect(status).toBe(200);
    expect(body.resumeMs).toBe(15_000);
    expect(body.sources.length).toBeGreaterThan(1);
    expect(body.sources.every((source) => source.url.startsWith('/deovr/m/'))).toBe(true);
    expect(body.sources.some((source) => source.kind === 'hls')).toBe(true);
    expect(body.sources.find((source) => source.kind === 'hls').url).toContain('/quest3/');
    expect(body.events.startsWith('/api/headset/v1/events/')).toBe(true);
    const original = body.sources.find((source) => source.kind === 'original');
    const media = await fetch(`${api.origin}${original.url}`, { headers: { Range: 'bytes=0-1' } });
    expect(media.status).toBe(206);
    expect(media.headers.get('content-range')).toBe('bytes 0-1/4096');
  });

  it('honors a declared HEVC level below the built-in profiles', async () => {
    await start();
    const { status, body } = await call('POST', `/scenes/${sceneId}/play`, {
      limits: { ...QUEST3_LIMITS, maxHevcLevel: 40 },
    });
    expect(status).toBe(200);
    expect(body.sources.map((source) => source.kind)).not.toContain('original');
    const stream = await fetch(`${api.origin}${body.sources[0].url}?maxHevcLevel=61`);
    expect(stream.status).toBe(200);
    expect(fixture.playback.streamScene.mock.lastCall[3].maxHevcLevel).toBe(40);
  });

  it.each([
    ['an unknown codec', { limits: { ...QUEST3_LIMITS, videoCodecs: ['divx'] } }],
    ['no limits', {}],
    ['a zero width', { limits: { ...QUEST3_LIMITS, maxWidth: 0 } }],
    ['a width past 16384', { limits: { ...QUEST3_LIMITS, maxWidth: 16_385 } }],
    ['a fractional height', { limits: { ...QUEST3_LIMITS, maxHeight: 1080.5 } }],
    ['codecs that are not a list', { limits: { ...QUEST3_LIMITS, videoCodecs: 'hevc' } }],
    ['an HEVC level past 63', { limits: { ...QUEST3_LIMITS, maxHevcLevel: 64 } }],
    ['a quality that is not a UUID', { quality: 'best', limits: QUEST3_LIMITS }],
  ])('answers 400 for a play body with %s', async (_name, body) => {
    await start();
    expect(await call('POST', `/scenes/${sceneId}/play`, body)).toMatchObject({
      status: 400,
      body: { error: 'invalid_request' },
    });
  });

  it('answers 422 not_playable for an offline scene, building no media URL', async () => {
    await start();
    const issued = vi.spyOn(api.grants, 'issue');
    expect(await call('POST', `/scenes/${offlineId}/play`, { limits: QUEST3_LIMITS })).toEqual({
      status: 422,
      body: { error: 'not_playable', reason: 'no_file' },
      text: expect.any(String),
    });
    expect(issued).not.toHaveBeenCalled();
  });

  it('saves one counted play and the resume point from start, progress and end events', async () => {
    await start();
    const play = (await call('POST', `/scenes/${sceneId}/play`, { limits: QUEST3_LIMITS })).body;
    for (const [type, positionMs] of [
      ['start', 0],
      ['progress', 12_000],
      ['end', 20_000],
    ]) {
      expect((await call('POST', eventsOf(play), { type, positionMs })).status).toBe(204);
    }
    const { history, resume } = fixture.owner.state;
    expect(history.reduce((sum, entry) => sum + entry.plays, 0)).toBe(1);
    expect(history[0]).toMatchObject({ sceneId, plays: 1, title: 'Dome scene' });
    expect(resume.get(sceneId)).toEqual({ positionMs: 20_000, durationMs: 60_000 });
    expect(fixture.playback.ownerRequest).not.toHaveBeenCalled();
  });

  it('saves a pause at once, and nothing with personalization off', async () => {
    let clock = 1_000_000;
    await start({ now: () => clock });
    const play = (await call('POST', `/scenes/${sceneId}/play`, { limits: QUEST3_LIMITS })).body;
    await call('POST', eventsOf(play), { type: 'start', positionMs: 0 });
    clock += 5_000;
    await call('POST', eventsOf(play), { type: 'seek', positionMs: 30_000 });
    expect(fixture.owner.state.resume.get(sceneId)?.positionMs).toBe(30_000);
    fixture.owner.state.mode = 'off';
    clock += 5_000;
    expect((await call('POST', eventsOf(play), { type: 'pause', positionMs: 40_000 })).status).toBe(
      204
    );
    expect(fixture.owner.state.resume.get(sceneId)?.positionMs).toBe(30_000);
  });

  describe('a viewing that was private', () => {
    let clock;
    const send = async (play, type, positionMs) => {
      clock += 40_000;
      expect((await call('POST', eventsOf(play), { type, positionMs })).status).toBe(204);
    };
    const open = async (id = sceneId, more = {}) =>
      (await call('POST', `/scenes/${id}/play`, { limits: QUEST3_LIMITS, ...more })).body;
    // Off at the start, on again before the rest.
    const startPrivate = async () => {
      fixture.owner.state.mode = 'off';
      const play = await open();
      await send(play, 'start', 0);
      fixture.owner.state.mode = 'account';
      return play;
    };
    beforeEach(async () => {
      clock = Date.now();
      await start({ now: () => clock });
    });

    it('stays unrecorded after personalization is turned on, also in another quality', async () => {
      const play = await startPrivate();
      await send(play, 'progress', 20_000);
      await send(play, 'seek', 30_000);
      const again = await open(sceneId, { viewing: play.events });
      expect(again.events).toBe(play.events);
      await send(again, 'start', 30_000);
      await send(again, 'pause', 40_000);
      await send(again, 'end', 50_000);
      expect(fixture.owner.writes()).toEqual([]);
    });

    it('stays unrecorded when personalization is turned on for the first time during it', async () => {
      fixture.owner.state.mode = null;
      const play = await open();
      await send(play, 'start', 0);
      fixture.owner.state.mode = 'account';
      await send(play, 'end', 40_000);
      expect(fixture.owner.writes()).toEqual([]);
    });

    it('is followed by a recorded viewing when the scene is opened again', async () => {
      await send(await startPrivate(), 'end', 20_000);
      const play = await open();
      await send(play, 'start', 0);
      await send(play, 'end', 25_000);
      expect(fixture.owner.state.history.map((entry) => entry.plays)).toEqual([1, 0]);
      expect(fixture.owner.state.resume.get(sceneId).positionMs).toBe(25_000);
    });
  });

  it('answers 400 for an event body it cannot read', async () => {
    await start();
    const play = (await call('POST', `/scenes/${sceneId}/play`, { limits: QUEST3_LIMITS })).body;
    for (const body of [
      { type: 'buffer', positionMs: 0 },
      { type: 'start', positionMs: -1 },
      { type: 'start', positionMs: '5' },
      { type: 'start' },
    ]) {
      expect((await call('POST', eventsOf(play), body)).status).toBe(400);
    }
  });

  it('refuses events from another session, another user, or with a media grant', async () => {
    await start({}, { mediaBytes: true });
    const play = (await call('POST', `/scenes/${sceneId}/play`, { limits: QUEST3_LIMITS })).body;
    const event = { type: 'start', positionMs: 0 };
    // The same user signed in again: another session.
    const again = await api.login();
    expect(await call('POST', eventsOf(play), event, again)).toMatchObject({
      status: 404,
      body: { error: 'not_found' },
    });
    const other = await api.login({ id: 'user-2', name: 'Other' });
    expect((await call('POST', eventsOf(play), event, other)).status).toBe(404);
    const grant = play.sources[0].url.split('/')[3];
    expect((await call('POST', `/events/${grant}`, event)).status).toBe(404);
    expect((await call('POST', '/events/not-a-grant', event)).status).toBe(404);
    expect(fixture.owner.writes()).toEqual([]);
  });

  // The session id inside express-session's signed cookie (`s:<id>.<signature>`).
  const sessionIdOf = (who) =>
    decodeURIComponent(who.slice(who.indexOf('=') + 1))
      .slice(2)
      .split('.')[0];
  const expiresIn = (grant) =>
    JSON.parse(Buffer.from(grant.split('.')[0], 'base64url').toString('utf8')).e * 1000 -
    Date.now();

  it('refuses an events grant issued for another account, writing nothing', async () => {
    await start();
    const grant = api.grants.issue({
      userId: 'user-1',
      session: sessionIdOf(cookie),
      accountId: 'acct-other',
      sceneId,
      delivery: { kind: 'events', durationMs: 60_000 },
    });
    expect(await call('POST', `/events/${grant}`, { type: 'start', positionMs: 0 })).toMatchObject({
      status: 404,
      body: { error: 'not_found' },
    });
    expect(fixture.owner.writes()).toEqual([]);
  });

  it('names the quality it plays, and keeps one events grant for the whole viewing', async () => {
    let clock = Date.parse('2026-12-04T12:00:00Z');
    await start({ now: () => clock });
    const panel = (await call('GET', `/scenes/${sceneId}`)).body;
    const first = (await call('POST', `/scenes/${sceneId}/play`, { limits: QUEST3_LIMITS })).body;
    expect(first.quality).toEqual(panel.qualities[0]);
    expect((await call('POST', eventsOf(first), { type: 'start', positionMs: 0 })).status).toBe(
      204
    );
    clock += 60_000;
    const again = (
      await call('POST', `/scenes/${sceneId}/play`, {
        limits: QUEST3_LIMITS,
        quality: panel.qualities.at(-1).id,
        viewing: first.events,
      })
    ).body;
    expect(again.quality).toEqual(panel.qualities.at(-1));
    expect(again.events).toBe(first.events);
    expect(
      (await call('POST', eventsOf(again), { type: 'start', positionMs: 30_000 })).status
    ).toBe(204);
    expect(fixture.owner.state.history.reduce((sum, entry) => sum + entry.plays, 0)).toBe(1);
  });

  it('issues a fresh events grant unless the viewing is this session’s own for this scene', async () => {
    await start({}, { mediaBytes: true });
    const first = (await call('POST', `/scenes/${sceneId}/play`, { limits: QUEST3_LIMITS })).body;
    const eventsWith = async (viewing, who = cookie) =>
      (await call('POST', `/scenes/${sceneId}/play`, { limits: QUEST3_LIMITS, viewing }, who)).body
        .events;
    const otherScene = `/api/headset/v1/events/${api.grants.issue({
      userId: 'user-1',
      session: sessionIdOf(cookie),
      accountId: 'acct-1',
      sceneId: missingId,
      delivery: { kind: 'events', durationMs: 60_000 },
    })}`;
    const grantFor = (overrides) =>
      `/api/headset/v1/events/${api.grants.issue({
        userId: 'user-1',
        session: sessionIdOf(cookie),
        accountId: 'acct-1',
        sceneId,
        delivery: { kind: 'events', durationMs: 60_000 },
        ...overrides,
      })}`;
    // Built the same way as the refused ones, so only the scene or account differs.
    const sameScene = grantFor({});
    const otherAccount = grantFor({ accountId: 'acct-other' });
    expect(await eventsWith(sameScene)).toBe(sameScene);
    const media = `/api/headset/v1/events/${first.sources[0].url.split('/')[3]}`;
    for (const viewing of [
      otherAccount,
      otherScene,
      media,
      'not-an-events-url',
      '/api/headset/v1/events/nope',
    ]) {
      const events = await eventsWith(viewing);
      expect(events).not.toBe(viewing);
      expect(events.startsWith('/api/headset/v1/events/')).toBe(true);
    }
    // The same user signed in again is another session.
    expect(await eventsWith(first.events, await api.login())).not.toBe(first.events);
    expect(
      await call('POST', `/scenes/${sceneId}/play`, { limits: QUEST3_LIMITS, viewing: 42 })
    ).toMatchObject({ status: 400, body: { error: 'invalid_request' } });
  });

  it('falls back to the largest rendition for an unknown quality id, and names it', async () => {
    await start();
    const panel = (await call('GET', `/scenes/${sceneId}`)).body;
    const play = (
      await call('POST', `/scenes/${sceneId}/play`, {
        limits: QUEST3_LIMITS,
        quality: fixtureUuid(999),
      })
    ).body;
    expect(panel.qualities.some((quality) => quality.id === fixtureUuid(999))).toBe(false);
    expect(play.quality).toEqual(panel.qualities[0]);
  });

  it('keeps a viewing’s events grant for 6 hours, past its media grants', async () => {
    await start();
    const play = (await call('POST', `/scenes/${sceneId}/play`, { limits: QUEST3_LIMITS })).body;
    expect(expiresIn(play.events.split('/').at(-1))).toBeGreaterThan(6 * 60 * 60 * 1000 - 60_000);
    expect(expiresIn(play.sources[0].url.split('/')[3])).toBeLessThan(2 * 60 * 60 * 1000);
  });

  it('adds and removes a favorite, and names why one was not saved', async () => {
    await start();
    expect(await call('PUT', `/scenes/${sceneId}/favorite`)).toMatchObject({
      status: 200,
      body: { favorite: true },
    });
    expect((await call('GET', `/scenes/${sceneId}`)).body.favorite).toBe(true);
    expect((await call('DELETE', `/scenes/${sceneId}/favorite`)).body).toEqual({ favorite: false });
    fixture.owner.state.refuseWrites = 503;
    expect(await call('PUT', `/scenes/${sceneId}/favorite`)).toMatchObject({
      status: 503,
      body: { error: 'personal_data_unavailable' },
    });
    fixture.owner.state.refuseWrites = 500;
    expect(await call('PUT', `/scenes/${sceneId}/favorite`)).toMatchObject({
      status: 502,
      body: { error: 'not_saved' },
    });
    expect(fixture.playback.ownerRequest).not.toHaveBeenCalled();
  });

  it('follows and unfollows the panel’s studio by name', async () => {
    await start();
    const path = `/studios/${HEADSET_API_STUDIO.id}/follow`;
    expect(await call('PUT', path, { name: HEADSET_API_STUDIO.name })).toMatchObject({
      status: 200,
      body: { followed: true },
    });
    expect(fixture.owner.state.entityFavorites.studios.get(HEADSET_API_STUDIO.id)).toEqual({
      name: HEADSET_API_STUDIO.name,
    });
    expect((await call('GET', `/scenes/${sceneId}`)).body.studioFollowed).toBe(true);
    expect((await call('DELETE', path)).body).toEqual({ followed: false });
    expect((await call('GET', `/scenes/${sceneId}`)).body.studioFollowed).toBe(false);
    for (const body of [undefined, {}, { name: '' }, { name: 'x'.repeat(121) }, { name: 7 }]) {
      expect((await call('PUT', path, body)).status).toBe(400);
    }
    expect((await call('PUT', '/studios/not-a-uuid/follow', { name: 'S' })).status).toBe(400);
  });

  it('hides a scene from continue and keeps its resume point', async () => {
    await start();
    resumeAt(sceneId, 15_000);
    expect(ids((await call('GET', '/lists/continue')).body.items)).toEqual([sceneId]);
    expect((await call('DELETE', `/lists/continue/${sceneId}`)).status).toBe(204);
    expect((await call('GET', '/lists/continue')).body.items).toEqual([]);
    expect(fixture.owner.state.resume.get(sceneId)).toEqual({
      positionMs: 15_000,
      durationMs: 60_000,
    });
    expect((await call('GET', `/scenes/${sceneId}`)).body.resumeMs).toBe(15_000);
  });

  it('clears the history for the session’s account', async () => {
    await start();
    fixture.owner.state.history = [{ sceneId, viewedAt: '2026-12-01T00:00:00Z' }];
    expect(ids((await call('GET', '/lists/history')).body.items)).toEqual([sceneId]);
    expect((await call('DELETE', '/history')).status).toBe(204);
    expect((await call('GET', '/lists/history')).body.items).toEqual([]);
    expect(fixture.owner.writes().map(([, path, options]) => `${options.method} ${path}`)).toEqual([
      'DELETE /api/v1/history?expectedAccount=acct-1',
    ]);
  });

  it('hands a scene off to an external player without logging its launch URL', async () => {
    await start();
    expect(await call('GET', '/handoff/targets')).toMatchObject({
      status: 200,
      body: { items: [{ id: 'deovr', name: 'DeoVR' }] },
    });
    const created = await call('POST', `/scenes/${sceneId}/handoff`, { targetId: 'deovr' });
    expect(created.status).toBe(201);
    expect(created.body).toEqual({
      id: expect.stringMatching(/^[a-f0-9]{32}$/),
      launchUrl: expect.stringContaining('/playback-grants/'),
      expiresAt: '2026-12-04T18:00:00Z',
    });
    const sent = fixture.owner.writes().find(([, path]) => path.endsWith('/external-playback'));
    expect(sent[1]).toBe(`/api/v1/scenes/${sceneId}/external-playback`);
    expect(sent[2].body).toEqual({ targetId: 'deovr', xrMode: 'immersive' });
    expect((await call('GET', '/handoffs')).body).toEqual({
      items: [
        {
          id: created.body.id,
          targetId: 'deovr',
          sceneId,
          expiresAt: '2026-12-04T18:00:00Z',
        },
      ],
    });
    expect((await call('DELETE', `/handoffs/${created.body.id}`)).status).toBe(204);
    expect((await call('GET', '/handoffs')).body.items).toEqual([]);
    expect((await call('DELETE', `/handoffs/${created.body.id}`)).status).toBe(404);
    expect((await call('DELETE', '/handoffs/not-a-grant')).status).toBe(404);
    const logged = Object.values(logger)
      .flatMap((spy) => spy.mock.calls)
      .map((args) => JSON.stringify(args));
    expect(logged.some((line) => line.includes('playback-grants'))).toBe(false);
    expect(fixture.playback.ownerRequest).not.toHaveBeenCalled();
  });

  it('passes Core’s handoff refusals through, and refuses a body without a target', async () => {
    await start();
    for (let index = 0; index < 4; index += 1) {
      await call('POST', `/scenes/${sceneId}/handoff`, { targetId: 'deovr' });
    }
    expect(await call('POST', `/scenes/${sceneId}/handoff`, { targetId: 'deovr' })).toMatchObject({
      status: 429,
      body: { error: 'external_playback_limit' },
    });
    for (const body of [{}, { targetId: '' }, { targetId: 'deovr', renditionId: 'r1' }]) {
      expect((await call('POST', `/scenes/${sceneId}/handoff`, body)).status).toBe(400);
    }
  });

  it('turns writes off with authentication off, and still plays without events', async () => {
    await start({ authDisabled: true });
    const event = { type: 'start', positionMs: 0 };
    for (const [method, path, body] of [
      ['PUT', `/scenes/${sceneId}/favorite`],
      ['PUT', `/studios/${HEADSET_API_STUDIO.id}/follow`, { name: 'Dome Studio' }],
      ['DELETE', `/lists/continue/${sceneId}`],
      ['DELETE', '/history'],
      ['POST', '/events/any-grant', event],
      ['POST', `/scenes/${sceneId}/handoff`, { targetId: 'deovr' }],
      ['GET', '/handoff/targets'],
    ]) {
      expect(await call(method, path, body), `${method} ${path}`).toMatchObject({
        status: 503,
        body: { error: 'personal_data_unavailable' },
      });
    }
    const play = await call('POST', `/scenes/${sceneId}/play`, { limits: QUEST3_LIMITS });
    expect(play.status).toBe(200);
    expect(play.body.events).toBeNull();
    expect((await call('GET', `/scenes/${sceneId}`)).body).toMatchObject({
      favorite: null,
      studioFollowed: null,
      resumeMs: null,
      personalization: false,
    });
  });

  it('refuses play and handoff without the session’s account, and clears without it', async () => {
    await start({}, {}, sessionWithAccount(''));
    for (const [path, body] of [
      [`/scenes/${sceneId}/play`, { limits: QUEST3_LIMITS }],
      [`/scenes/${sceneId}/handoff`, { targetId: 'deovr' }],
    ]) {
      expect(await call('POST', path, body)).toMatchObject({
        status: 503,
        body: { error: 'unavailable' },
      });
    }
    expect((await call('DELETE', '/history')).status).toBe(204);
    expect(fixture.owner.writes().map(([, path]) => path)).toEqual(['/api/v1/history']);
  });

  it('answers 401 signed_out when the session ends during a write', async () => {
    await start({}, {}, (current) => ({
      forRequest: vi.fn(async () => ({
        catalog: headsetApiCatalog(current),
        owner: { json: (path) => current.owner.json(SESSION_OWNER, path) },
        ownerRequest: vi.fn(async () => {
          throw new HeadsetSignedOutError('signed out');
        }),
        accountId: 'acct-1',
      })),
    }));
    const response = await call('PUT', `/scenes/${sceneId}/favorite`);
    expect(response).toMatchObject({ status: 401, body: { error: 'signed_out' } });
  });
});

describe('/api/headset/v1 home feed', () => {
  const T = Date.parse('2026-12-04T12:00:00Z');
  const CARD_KEYS = [
    'durationMs',
    'favorite',
    'id',
    'image',
    'performers',
    'problem',
    'progress',
    'quality',
    'releaseDate',
    'studio',
    'title',
    'vr',
  ];
  let api;
  let fixture;
  let cookie;
  // Core list items name their library; the shared fixture items do not.
  const inLibrary = (scene) => (scene ? { ...scene, libraryId: 'lib' } : scene);
  const libraryCatalog = (catalog) => ({
    ...catalog,
    listScenePage: async (params) => {
      const page = await catalog.listScenePage(params);
      return { ...page, items: page.items.map(inLibrary) };
    },
    listRecommendationPage: async (params) => {
      const page = await catalog.listRecommendationPage(params);
      return { ...page, items: page.items.map((row) => ({ ...row, scene: inLibrary(row.scene) })) };
    },
    listScenesByIds: async (ids) => (await catalog.listScenesByIds(ids)).map(inLibrary),
  });
  const start = async ({ authDisabled = false } = {}) => {
    fixture = createHeadsetFixture();
    api = await startHeadsetApiServer(fixture, {
      authDisabled,
      now: () => T,
      sessionCore: {
        forRequest: vi.fn(async () => ({
          catalog: libraryCatalog(headsetApiCatalog(fixture)),
          owner: authDisabled ? null : { json: (path) => fixture.owner.json(SESSION_OWNER, path) },
          ownerRequest: authDisabled ? null : sessionOwnerRequest(fixture.owner),
          accountId: authDisabled ? '' : 'acct-1',
        })),
      },
    });
    cookie = await api.login();
  };
  const feed = async (body = {}, query = '') => {
    const response = await fetch(`${api.origin}/api/headset/v1/home/feed${query}`, {
      method: 'POST',
      headers: { Cookie: cookie, 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    });
    const text = await response.text();
    return { status: response.status, body: text ? JSON.parse(text) : null, text };
  };
  const resumeAt = (id) =>
    fixture.owner.request(
      SESSION_OWNER,
      `/api/v1/libraries/lib/scenes/${id}/resume?clearGeneration=0`,
      { method: 'PUT', body: { positionMs: 15_000, durationMs: 60_000 } }
    );
  const feedIds = (body) =>
    body.rails
      .filter((rail) => rail.key.startsWith('feed:'))
      .flatMap((rail) => rail.items.map((card) => card.id));
  afterEach(async () => {
    await api?.close();
    api = null;
  });

  it('composes Home as Web does: Continue, the featured performer, then the feed', async () => {
    await start();
    await resumeAt(fixtureUuid(9));
    fixture.owner.state.entityFavorites.performers.set(fixtureUuid(800), { name: 'Performer 0' });
    const { status, body, text } = await feed();
    expect(status).toBe(200);
    expect(text).not.toContain('session-token');
    const [continuing, performer, ...sections] = body.rails;
    expect(continuing).toMatchObject({
      key: 'continue',
      kind: 'continue',
      title: 'Continue Watching',
      name: null,
    });
    expect(continuing.items).toEqual([
      expect.objectContaining({ id: fixtureUuid(9), progress: 0.25 }),
    ]);
    expect(performer).toMatchObject({
      key: 'performer',
      kind: 'favorite_performer',
      title: 'Because you liked Performer 0',
      name: 'Performer 0',
    });
    expect(performer.items).toHaveLength(8);
    expect(performer.items.every((card) => card.performers[0].id === fixtureUuid(800))).toBe(true);
    expect(sections.length).toBeGreaterThan(0);
    expect(sections.every((rail) => rail.key.startsWith('feed:') && rail.title)).toBe(true);
    expect(new Set(body.rails.map((rail) => rail.key)).size).toBe(body.rails.length);
    for (const rail of body.rails) {
      for (const card of rail.items) expect(Object.keys(card).sort()).toEqual(CARD_KEYS);
    }
    const shown = new Set(feedIds(body));
    expect(performer.items.some((card) => shown.has(card.id))).toBe(false);
    expect(body.performers).toHaveLength(30);
    expect(body.performers[1]).toEqual({
      id: fixtureUuid(901),
      name: 'performer 1',
      image: '/api/v1/entities/1/art',
    });
  });

  it.each([
    ['a list', []],
    ['an exposure key that is not a scene id', { exposure: { nope: 1 } }],
    [
      'too many delivered cards',
      { delivered: Array.from({ length: 151 }, (_, i) => fixtureUuid(i)) },
    ],
    ['an unknown session mode', { sessionMode: 'incognito' }],
    ['a clock that is not a time', { now: 'soon' }],
  ])('answers 400 for a body with %s', async (_name, body) => {
    await start();
    expect(await feed(body)).toMatchObject({ status: 400, body: { error: 'invalid_request' } });
  });

  it('answers 400 for an unknown video choice', async () => {
    await start();
    expect(await feed({}, '?video=3d')).toMatchObject({ status: 400 });
    expect(await feed({}, '?video=toString')).toMatchObject({
      status: 400,
      body: { error: 'invalid_request' },
    });
  });

  it('shows no Continue, no featured performer and no repeat control with personalization off', async () => {
    await start();
    fixture.owner.state.mode = 'off';
    await resumeAt(fixtureUuid(9));
    fixture.owner.state.entityFavorites.performers.set(fixtureUuid(800), { name: 'Performer 0' });
    const plain = (await feed()).body;
    expect(plain.rails.every((rail) => rail.key.startsWith('feed:'))).toBe(true);
    const first = feedIds(plain)[0];
    expect(feedIds((await feed({ now: T, exposure: { [first]: T - 1000 } })).body)).toEqual(
      feedIds(plain)
    );
  });

  it('hides watched scenes only while personalization is on, however old the history', async () => {
    await start();
    fixture.owner.state.visual = { watchedSceneVisibility: 'hide' };
    fixture.owner.state.mode = 'off';
    const watched = feedIds((await feed()).body)[0];
    fixture.owner.state.history = [
      { sceneId: watched, viewedAt: '2026-11-01T00:00:00Z', watchedSeconds: 600 },
    ];
    expect(feedIds((await feed({ sessionMode: 'local' })).body)).toContain(watched);
    fixture.owner.state.mode = 'local';
    const { body } = await feed({ sessionMode: 'local' });
    expect(body.rails.flatMap((rail) => rail.items).map((card) => card.id)).not.toContain(watched);
  });

  it('applies the account’s content category and blocked content to every rail', async () => {
    await start();
    fixture.owner.state.visual = {
      contentCategory: 'straight',
      excludedEntities: { studios: [{ id: fixtureUuid(850), name: 'Studio 0' }] },
    };
    await resumeAt(fixtureUuid(9));
    await resumeAt(fixtureUuid(10));
    const { status, body } = await feed();
    expect(status).toBe(200);
    expect(api.catalog.listScenePage).toHaveBeenLastCalledWith(
      expect.objectContaining({ category: 'straight' })
    );
    expect(body.rails[0].items.map((card) => card.id)).toEqual([fixtureUuid(9)]);
    expect(
      body.rails.flatMap((rail) => rail.items).some((card) => card.studio?.id === fixtureUuid(850))
    ).toBe(false);
  });

  it('leaves blocked performers out of the performer row', async () => {
    await start();
    const row = async () => (await feed()).body.performers.map(({ id }) => id);
    const all = await row();
    expect(all.length).toBeGreaterThan(2);
    fixture.owner.state.visual = {
      excludedEntities: { performers: [{ id: all[1], name: 'Blocked' }] },
    };
    expect(await row()).not.toContain(all[1]);
    expect(await row()).toContain(all[0]);
  });

  it('moves cards this headset has seen after unseen ones, on the server’s clock', async () => {
    await start();
    const first = feedIds((await feed({ now: T })).body)[0];
    const behind = T - 3 * 60 * 60 * 1000;
    const seen = feedIds((await feed({ now: behind, exposure: { [first]: behind - 1000 } })).body);
    expect(seen[0]).not.toBe(first);
    expect(seen).toContain(first);
    // Read on the server's clock, the same time is over two hours old and no longer counts.
    expect(feedIds((await feed({ exposure: { [first]: behind - 1000 } })).body)[0]).toBe(first);
  });

  it('keeps the cards a headset already showed in their places', async () => {
    await start();
    const kept = feedIds((await feed()).body).at(-1);
    expect(feedIds((await feed({ delivered: [kept] })).body)[0]).toBe(kept);
  });

  it('reads Core under the request’s video choice, else the account’s VR filter', async () => {
    await start();
    fixture.owner.state.visual = { vrFilter: 'vr-only' };
    await feed();
    expect(api.catalog.listScenePage).toHaveBeenLastCalledWith(
      expect.objectContaining({ video: 'vr' })
    );
    await feed({}, '?video=flat');
    expect(api.catalog.listScenePage).toHaveBeenLastCalledWith(
      expect.objectContaining({ video: 'flat' })
    );
  });

  it('answers Home from the catalog alone with authentication off', async () => {
    await start({ authDisabled: true });
    const { status, body } = await feed();
    expect(status).toBe(200);
    expect(body.rails.length).toBeGreaterThan(0);
    expect(body.rails.every((rail) => rail.key.startsWith('feed:'))).toBe(true);
  });
});
