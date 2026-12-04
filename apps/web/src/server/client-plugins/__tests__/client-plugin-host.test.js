// @vitest-environment node
import { createHash } from 'node:crypto';
import { describe, expect, it, vi } from 'vitest';

import {
  ClientPluginIntegrityError,
  ClientPluginUnavailableError,
  createClientPluginHost,
} from '../client-plugin-host.js';

const sha = (text) => createHash('sha256').update(text).digest('hex');
const INDEX = '<!doctype html><title>Hub</title>';
const item = (overrides = {}) => ({
  id: 'app.velvetproject.webxr-hub',
  name: 'Velvet VR Hub',
  version: '0.1.0',
  digest: 'd'.repeat(64),
  contract: 'webxr-player-v1',
  slug: 'vr-hub',
  apiVersion: 'v1',
  entry: 'index.html',
  files: [
    {
      path: 'index.html',
      sha256: sha(INDEX),
      contentType: 'text/html; charset=utf-8',
      size: INDEX.length,
    },
  ],
  ...overrides,
});

const json = (body, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

function setup({ items = [item()], files = {}, ...options } = {}) {
  const calls = [];
  let clock = 1000;
  const logger = { warn: vi.fn(), error: vi.fn() };
  const state = { listStatus: 200, items };
  const fetchImpl = vi.fn(async (url, init) => {
    calls.push({ url: String(url), headers: init.headers });
    const { pathname } = new URL(url);
    if (pathname === '/api/v1/client-plugins') {
      return state.listStatus === 200 ? json({ items: state.items }) : json({}, state.listStatus);
    }
    const hash = pathname.split('/').pop();
    return new Response(files[hash] ?? INDEX);
  });
  const host = createClientPluginHost({
    baseUrl: 'https://core.test',
    token: 'catalog-token',
    fetchImpl,
    now: () => clock,
    contractEnabled: () => true,
    logger,
    ...options,
  });
  return { host, calls, logger, state, fetchImpl, advance: (ms) => (clock += ms) };
}

describe('client plugin host listing', () => {
  it('sends the catalog credential to the list endpoint', async () => {
    const { host, calls } = setup();
    await host.apps();
    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe('https://core.test/api/v1/client-plugins');
    expect(calls[0].headers).toMatchObject({
      Authorization: 'Bearer catalog-token',
      'Velvet-API-Version': 'v1',
      Accept: 'application/json',
    });
  });

  it('caches the listing for the TTL', async () => {
    const { host, calls, advance } = setup();
    await host.apps();
    advance(1999);
    await host.apps();
    expect(calls).toHaveLength(1);
    advance(2);
    await host.apps();
    expect(calls).toHaveLength(2);
  });

  it('counts the TTL from when the request started', async () => {
    let clock = 1000;
    const fetchImpl = vi.fn(async () => {
      clock += 1500; // Core answers slowly
      return json({ items: [item()] });
    });
    const host = createClientPluginHost({
      baseUrl: 'https://core.test',
      token: 'catalog-token',
      fetchImpl,
      now: () => clock,
      contractEnabled: () => true,
    });
    await host.apps();
    clock += 600; // 2100 ms after the request started, 600 ms after it was answered
    await host.apps();
    expect(fetchImpl).toHaveBeenCalledTimes(2);
  });

  it('shares one in-flight request between concurrent callers', async () => {
    const { host, calls } = setup();
    await Promise.all([host.apps(), host.apps(), host.findBySlug('vr-hub')]);
    expect(calls).toHaveLength(1);
  });

  it('returns apps with a file map and finds them by slug', async () => {
    const { host } = setup();
    const app = await host.findBySlug('vr-hub');
    expect(app.files.get('index.html').size).toBe(INDEX.length);
    expect(await host.findBySlug('nope')).toBeNull();
  });

  it('drops invalid, unsupported and duplicate items and logs their IDs', async () => {
    const good = item();
    const bad = (id, overrides) => item({ id, slug: id.slice(-6), ...overrides });
    const items = [
      good,
      bad('app.velvetproject.unknown', { contract: 'other-v1', slug: 'unknown' }),
      bad('app.velvetproject.apiv2', { apiVersion: 'v2', slug: 'apiv2' }),
      bad('app.velvetproject.badslug', { slug: 'Bad Slug' }),
      bad('app.velvetproject.noentry', { slug: 'noentry', entry: 'missing.html' }),
      bad('app.velvetproject.badhash', {
        slug: 'badhash',
        files: [{ ...good.files[0], sha256: 'xyz' }],
      }),
      bad('app.velvetproject.dupe', { slug: 'vr-hub' }),
    ];
    const { host, logger } = setup({ items });
    const apps = await host.apps();
    expect(apps.map((app) => app.id)).toEqual([good.id]);
    expect(logger.warn).toHaveBeenCalledTimes(6);
    expect(JSON.stringify(logger.warn.mock.calls)).toContain('app.velvetproject.dupe');
  });

  it('drops everything while the contract is disabled', async () => {
    const { host } = setup({ contractEnabled: () => false });
    expect(await host.apps()).toEqual([]);
  });

  it('drops items whose file has an empty or slashless content type', async () => {
    for (const contentType of ['', 'js']) {
      const bad = item();
      bad.files[0] = { ...bad.files[0], contentType };
      const { host } = setup({ items: [bad] });
      expect(await host.apps()).toEqual([]);
    }
  });

  it('rejects when the listing fails', async () => {
    const { host, state } = setup();
    state.listStatus = 500;
    await expect(host.apps()).rejects.toBeInstanceOf(ClientPluginUnavailableError);
  });

  it('rejects when the network fails', async () => {
    const fetchImpl = vi.fn().mockRejectedValue(new Error('boom https://core.test/?x=1'));
    const host = createClientPluginHost({
      baseUrl: 'https://core.test',
      token: 'catalog-token',
      fetchImpl,
    });
    await expect(host.apps()).rejects.toBeInstanceOf(ClientPluginUnavailableError);
  });

  it('never answers from stale data after the TTL', async () => {
    const { host, state, advance } = setup();
    expect(await host.apps()).toHaveLength(1);
    advance(2001);
    state.listStatus = 500;
    await expect(host.apps()).rejects.toBeInstanceOf(ClientPluginUnavailableError);
  });
});

describe('client plugin host files', () => {
  it('fetches by hash, verifies, and serves repeats from cache', async () => {
    const { host, calls } = setup();
    const app = await host.findBySlug('vr-hub');
    const entry = app.files.get('index.html');
    expect((await host.file(app, entry)).toString()).toBe(INDEX);
    expect((await host.file(app, entry)).toString()).toBe(INDEX);
    const fileCalls = calls.filter((call) => call.url.includes('/files/'));
    expect(fileCalls).toHaveLength(1);
    expect(fileCalls[0].url).toBe(
      `https://core.test/api/v1/client-plugins/app.velvetproject.webxr-hub/files/${sha(INDEX)}`
    );
  });

  it('rejects tampered bytes and caches nothing', async () => {
    const files = { [sha(INDEX)]: 'tampered-bytes!!' };
    const { host, calls, logger } = setup({ files });
    const app = await host.findBySlug('vr-hub');
    const entry = app.files.get('index.html');
    const err = await host.file(app, entry).catch((e) => e);
    expect(err).toBeInstanceOf(ClientPluginIntegrityError);
    expect(err).toMatchObject({ pluginId: 'app.velvetproject.webxr-hub', path: 'index.html' });
    await expect(host.file(app, entry)).rejects.toBeInstanceOf(ClientPluginIntegrityError);
    expect(calls.filter((call) => call.url.includes('/files/'))).toHaveLength(2);
    expect(logger.error).toHaveBeenCalled();
  });

  it('rejects a body of the wrong length', async () => {
    const files = { [sha(INDEX)]: INDEX.slice(0, 5) };
    const { host } = setup({ files });
    const app = await host.findBySlug('vr-hub');
    await expect(host.file(app, app.files.get('index.html'))).rejects.toBeInstanceOf(
      ClientPluginIntegrityError
    );
  });

  it('evicts the least recently used file and skips oversized ones', async () => {
    const a = 'aaaaaa';
    const b = 'bbbbbb';
    const big = 'c'.repeat(11);
    const entryFor = (path, text) => ({
      path,
      sha256: sha(text),
      contentType: 'text/plain',
      size: text.length,
    });
    const files = [entryFor('a', a), entryFor('b', b), entryFor('big', big)];
    const { host, calls } = setup({
      cacheBytes: 10,
      items: [item({ entry: 'a', files })],
      files: { [sha(a)]: a, [sha(b)]: b, [sha(big)]: big },
    });
    const app = await host.findBySlug('vr-hub');
    const count = () => calls.filter((call) => call.url.includes('/files/')).length;
    await host.file(app, app.files.get('a'));
    await host.file(app, app.files.get('b'));
    expect(count()).toBe(2);
    await host.file(app, app.files.get('b'));
    expect(count()).toBe(2);
    await host.file(app, app.files.get('a'));
    expect(count()).toBe(3);
    await host.file(app, app.files.get('big'));
    await host.file(app, app.files.get('big'));
    expect(count()).toBe(5);
  });
});

describe('client plugin host logging', () => {
  it('never logs the catalog token', async () => {
    const { host, logger, state } = setup({
      items: [item({ contract: 'bad' }), item()],
      files: { [sha(INDEX)]: 'tampered' },
    });
    const app = await host.findBySlug('vr-hub');
    await host.file(app, app.files.get('index.html')).catch(() => {});
    state.listStatus = 500;
    expect(JSON.stringify(logger.warn.mock.calls)).not.toContain('catalog-token');
    expect(JSON.stringify(logger.error.mock.calls)).not.toContain('catalog-token');
  });
});
