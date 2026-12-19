import { describe, expect, it, vi } from 'vitest';

import { createVelvetProtocolCatalog } from './velvet-protocol-catalog.js';

const libraryId = '11111111-1111-4111-8111-111111111111';
const sceneId = '22222222-2222-4222-8222-222222222222';

const jsonResponse = (body, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });

const listItem = {
  id: sceneId,
  libraryId,
  title: 'Listed scene',
  description: 'A described scene',
  releaseDate: '2024-02-03',
  performers: [{ id: 'p', name: 'Actor' }],
  studios: [{ id: 's', name: 'Studio' }],
  tags: [{ id: 't', name: 'Tag' }],
  durationMs: 60_000,
  isVr: true,
  createdAt: '2026-01-02T03:04:05Z',
  updatedAt: '2026-01-02T03:04:05Z',
  artworkState: 'ready',
  artworkUrl: `/api/v1/libraries/${libraryId}/generated-assets/a/content`,
};

const catalogWith = (fetchImpl) =>
  createVelvetProtocolCatalog({
    baseUrl: 'http://velvet-server:8080',
    token: 'catalog-secret',
    libraryId,
    fetchImpl,
  });

describe('protocol catalog scene facts', () => {
  it("reads seek asset paths from Core's url field, for Jellyfin and the Hub too", async () => {
    const asset = (type) => ({
      type,
      status: 'ready',
      assetId: type,
      generatorVersion: 'v1',
      url: `/api/v1/libraries/${libraryId}/generated-assets/${type}/content`,
    });
    const fetchImpl = vi.fn(async (url) => {
      const parsed = new URL(String(url));
      if (parsed.pathname === `/api/v1/scenes/${sceneId}`) {
        return jsonResponse({
          id: sceneId,
          library: { id: libraryId },
          title: 'Scene',
          editions: [
            {
              id: 'e',
              presentations: [
                {
                  id: 'p',
                  projection: 'rectilinear',
                  renditions: [
                    {
                      id: 'r',
                      height: 1080,
                      availability: [{ available: true }],
                      seekAssets: [asset('preview'), asset('sprite'), asset('vtt')],
                      timedActions: [],
                    },
                  ],
                },
              ],
            },
          ],
        });
      }
      if (parsed.pathname.includes('/relationships/')) return jsonResponse({ items: [] });
      return jsonResponse({ items: [] });
    });
    const scene = await catalogWith(fetchImpl).getSceneById(sceneId);
    expect(scene.paths).toMatchObject({
      preview: `/api/v1/libraries/${libraryId}/generated-assets/preview/content`,
      sprite: `/api/v1/libraries/${libraryId}/generated-assets/sprite/content`,
      vtt: `/api/v1/libraries/${libraryId}/generated-assets/vtt/content`,
    });
  });

  it('carries the description and release date Core holds', async () => {
    const fetchImpl = vi.fn(async () =>
      jsonResponse({ items: [listItem], total: 1, targets: [], nextCursor: null })
    );
    const page = await catalogWith(fetchImpl).getSceneLibraryPage({ userId: 'viewer' });
    expect(page.scenes[0].scene).toMatchObject({
      details: 'A described scene',
      date: '2024-02-03',
    });
  });

  it('reads one sorted, filtered Core page per list with no per-scene requests', async () => {
    const seen = [];
    const fetchImpl = vi.fn(async (url) => {
      const parsed = new URL(String(url));
      seen.push(parsed);
      return jsonResponse({ items: [listItem], total: 900, targets: [], nextCursor: 'next-1' });
    });
    const catalog = catalogWith(fetchImpl);
    await expect(
      catalog.listScenePage({ sort: 'release_date', video: 'vr', limit: 100, cursor: 'c1' })
    ).resolves.toEqual({ items: [listItem], total: 900, nextCursor: 'next-1' });
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    expect(seen[0].pathname).toBe(`/api/v1/libraries/${libraryId}/scenes`);
    expect(Object.fromEntries(seen[0].searchParams)).toEqual({
      limit: '100',
      sort: 'release_date',
      direction: 'desc',
      video: 'vr',
      cursor: 'c1',
    });

    await catalog.listScenePage({ studioId: 'studio-1', limit: 20 });
    expect(seen[1].searchParams.get('studioId')).toBe('studio-1');
    expect(seen[1].searchParams.get('sort')).toBe('created_at');
  });

  it('hydrates scenes by id 50 at a time, keeping the requested order', async () => {
    const ids = Array.from(
      { length: 60 },
      (_, index) => `00000000-0000-4000-8000-${String(index).padStart(12, '0')}`
    );
    const fetchImpl = vi.fn(async (url) => {
      const requested = new URL(String(url)).searchParams.get('ids').split(',');
      return jsonResponse({
        items: requested
          .slice()
          .reverse()
          .map((id) => ({ ...listItem, id })),
        total: requested.length,
        targets: [],
        nextCursor: null,
      });
    });
    const items = await catalogWith(fetchImpl).listScenesByIds(ids);
    expect(fetchImpl).toHaveBeenCalledTimes(2);
    expect(items.map((item) => item.id)).toEqual(ids);
  });

  it('reads one scene for DeoVR in three parallel Core requests', async () => {
    const fetchImpl = vi.fn(async (url) => {
      const parsed = new URL(String(url));
      if (parsed.pathname === `/api/v1/scenes/${sceneId}`) {
        return jsonResponse({
          id: sceneId,
          library: { id: libraryId },
          title: 'Detail',
          editions: [],
        });
      }
      if (parsed.pathname === `/api/v1/libraries/${libraryId}/scenes`) {
        expect(parsed.searchParams.get('ids')).toBe(sceneId);
        return jsonResponse({ items: [listItem], total: 1, targets: [], nextCursor: null });
      }
      if (parsed.pathname === `/api/v1/scenes/${sceneId}/markers`) {
        return jsonResponse({ items: [{ id: 'm', title: 'Intro', startMs: 0, endMs: 9_000 }] });
      }
      throw new Error(`unexpected ${url}`);
    });
    await expect(catalogWith(fetchImpl).getSceneDetails(sceneId)).resolves.toEqual({
      scene: expect.objectContaining({ id: sceneId }),
      summary: listItem,
      markers: [{ id: 'm', title: 'Intro', startMs: 0, endMs: 9_000 }],
    });
    expect(fetchImpl).toHaveBeenCalledTimes(3);
  });

  it('names the owner it reads a scene for, as a digest, on the scene read only', async () => {
    const seen = [];
    const fetchImpl = vi.fn(async (url, init) => {
      const parsed = new URL(String(url));
      seen.push({ path: parsed.pathname, acting: init.headers['Velvet-Acting-Account'] });
      expect(init.headers.Authorization).toMatch(/^Bearer /);
      if (parsed.pathname === `/api/v1/scenes/${sceneId}`) {
        return jsonResponse({ id: sceneId, library: { id: libraryId }, title: 'D', editions: [] });
      }
      if (parsed.pathname === `/api/v1/libraries/${libraryId}/scenes`) {
        return jsonResponse({ items: [listItem], total: 1, targets: [], nextCursor: null });
      }
      return jsonResponse({ items: [] });
    });
    const catalog = catalogWith(fetchImpl);
    await catalog.getSceneDetails(sceneId, { actingAccount: 'a'.repeat(64) });
    await catalog.getSceneDetails(sceneId, { actingAccount: 'b'.repeat(64) });
    await catalog.getSceneDetails(sceneId);
    await catalog.getSceneDetails(sceneId, { actingAccount: 'not-a-digest' });
    const sceneReads = seen.filter((call) => call.path === `/api/v1/scenes/${sceneId}`);
    const [a, b, none, invalid] = sceneReads.map((call) => call.acting);
    expect(a).toBe('a'.repeat(64));
    expect(b).toBe('b'.repeat(64));
    expect(invalid).toBeUndefined();
    expect(none).toBeUndefined();
    // Only the scene read carries it.
    expect(seen.filter((call) => call.path !== `/api/v1/scenes/${sceneId}` && call.acting)).toEqual(
      []
    );
  });

  it('lists entities with their artwork and asks Core for a seek video', async () => {
    const calls = [];
    const fetchImpl = vi.fn(async (url, init) => {
      calls.push({ url: new URL(String(url)), method: init.method });
      if (init.method === 'POST') return new Response(null, { status: 202 });
      return jsonResponse({
        items: [{ id: 's', name: 'Studio', artworkState: 'ready', artworkUrl: '/api/v1/x' }],
        nextCursor: 'more',
      });
    });
    const catalog = catalogWith(fetchImpl);
    await expect(catalog.listEntityPage('studio', { limit: 100 })).resolves.toEqual({
      items: [{ id: 's', name: 'Studio', artworkState: 'ready', artworkUrl: '/api/v1/x' }],
      nextCursor: 'more',
    });
    expect(calls[0].url.searchParams.get('kind')).toBe('studio');
    await expect(catalog.requestSeekVideo(sceneId, 'rendition-1')).resolves.toBe(true);
    expect(calls[1]).toMatchObject({ method: 'POST' });
    expect(calls[1].url.pathname).toBe(
      `/api/v1/scenes/${sceneId}/renditions/rendition-1/seek-video`
    );
  });
});

it('requests available media on HereSphere pages and owner lists without affecting ordinary catalog calls', async () => {
  const fetchImpl = vi.fn(async () => jsonResponse({ items: [] }));
  const catalog = catalogWith(fetchImpl);
  await catalog.listScenePage({ availableOnly: true, linksOnly: true });
  expect(fetchImpl.mock.calls[0][1].headers['Velvet-Scene-Fields']).toBe('id');
  await catalog.listScenesByIds([sceneId], { availableOnly: true });
  await catalog.listScenePage();
  expect(fetchImpl.mock.calls[0][0].searchParams.get('countMode')).toBe('page');
  expect(fetchImpl.mock.calls.map(([, opts]) => opts.headers['Velvet-Available-Only'])).toEqual([
    'true',
    'true',
    undefined,
  ]);
});
