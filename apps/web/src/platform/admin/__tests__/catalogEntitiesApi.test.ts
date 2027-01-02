import { QueryClient } from '@tanstack/react-query';
import { afterEach, describe, expect, it, vi } from 'vitest';

import {
  createCatalogEntity,
  deleteCatalogEntity,
  getCatalogEntity,
  getCatalogEntityById,
  listCatalogEntities,
  listCatalogEntityDirectoryFullPage,
  listCatalogEntityDirectoryLetters,
  listCatalogEntityDirectorySummary,
  listCatalogEntityMerges,
  mergeCatalogEntities,
  unmergeCatalogEntity,
  updateCatalogEntity,
} from '../catalogEntitiesApi';
import { catalogEntityGraphQuery, catalogEntityQuery } from '../catalogEntitiesQueries';

const entity = {
  id: 'entity-1',
  libraryId: 'library-1',
  kind: 'tag' as const,
  name: 'Feature',
  description: '',
  parentId: null,
  sceneCount: 0,
  artworkState: 'missing' as const,
  artworkUrl: '',
  createdAt: '2026-08-10T12:00:00Z',
  updatedAt: '2026-08-10T12:00:00Z',
};

describe('catalogEntitiesApi', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('uses bounded versioned entity routes for browse, detail, create, edit, and delete', async () => {
    const graph = {
      entity,
      parent: null,
      children: [],
      scenes: [],
      markers: [],
      childCount: 0,
      sceneCount: 0,
      markerCount: 0,
      externalAliasCount: 0,
      metadataClaimCount: 0,
      externalAliases: [],
      metadataClaims: [],
    };
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ items: [entity], total: 1, nextCursor: null }))
      )
      .mockResolvedValueOnce(new Response(JSON.stringify(graph)))
      .mockResolvedValueOnce(new Response(JSON.stringify(entity), { status: 201 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({ ...entity, name: 'Updated' })))
      .mockResolvedValueOnce(new Response(null, { status: 204 }));
    vi.stubGlobal('fetch', fetchMock);

    await expect(listCatalogEntities('library-1', 'tag')).resolves.toEqual({
      items: [entity],
      total: 1,
      nextCursor: null,
    });
    await expect(getCatalogEntity('library-1', 'entity-1')).resolves.toEqual(graph);
    await createCatalogEntity('library-1', { kind: 'tag', name: 'Feature' });
    await updateCatalogEntity('library-1', 'entity-1', { name: 'Updated' });
    await deleteCatalogEntity('library-1', 'entity-1');

    const requests = fetchMock.mock.calls.map(([request]) => request as Request);
    expect(new URL(requests[0].url).pathname + new URL(requests[0].url).search).toBe(
      '/api/v1/libraries/library-1/entities?kind=tag&limit=50'
    );
    expect(new URL(requests[3].url).pathname).toBe('/api/v1/libraries/library-1/entities/entity-1');
    expect(requests[3].method).toBe('PATCH');
    await expect(requests[3].json()).resolves.toEqual({ name: 'Updated' });
  });

  it('merges a source identity into the destination record', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ ok: true })));
    vi.stubGlobal('fetch', fetchMock);

    await mergeCatalogEntities('library-1', 'destination-1', 'source-1');

    const request = fetchMock.mock.calls[0][0] as Request;
    expect(request.method).toBe('POST');
    expect(new URL(request.url).pathname).toBe(
      '/api/v1/libraries/library-1/entities/destination-1/merge'
    );
    await expect(request.json()).resolves.toEqual({
      sourceId: 'source-1',
      reason: 'manual identity merge',
    });
  });

  it('lists and reverses merges through the generated merge-history operations', async () => {
    const merge = {
      id: 'merge-1',
      sourceId: 'source-1',
      sourceName: 'Source',
      occurredAt: '2026-08-10T12:00:00Z',
    };
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ items: [merge] })))
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ error: { message: 'No merge to reverse.' } }), {
          status: 404,
        })
      );
    vi.stubGlobal('fetch', fetchMock);

    await expect(listCatalogEntityMerges('library-1', 'destination-1')).resolves.toEqual([merge]);
    await expect(unmergeCatalogEntity('library-1', 'destination-1')).rejects.toThrow(
      'No merge to reverse.'
    );

    const [list, unmerge] = fetchMock.mock.calls.map(([request]) => request as Request);
    expect(new URL(list.url).pathname).toBe(
      '/api/v1/libraries/library-1/entities/destination-1/merges'
    );
    expect(unmerge.method).toBe('POST');
    expect(new URL(unmerge.url).pathname).toBe(
      '/api/v1/libraries/library-1/entities/destination-1/unmerge'
    );
  });

  it('reads directory pages, summaries and letter starts through the generated operations', async () => {
    const fetchMock = vi
      .fn()
      .mockImplementation(async (request: Request) =>
        new URL(request.url).pathname.endsWith('/letters')
          ? Response.json({ letters: [{ letter: 'A' }, { letter: 'B', cursor: 'c-b' }] })
          : Response.json({ items: [entity], total: 1, nextCursor: 'c-2' })
      );
    vi.stubGlobal('fetch', fetchMock);

    await expect(
      listCatalogEntityDirectorySummary('directory-library', 'tag', undefined, {
        limit: 12,
        q: ' out ',
        cursor: 'c-1',
      })
    ).resolves.toEqual({ items: [entity], total: 1, nextCursor: 'c-2' });
    await expect(
      listCatalogEntityDirectoryFullPage('directory-library', 'studio', undefined, {
        limit: 60,
        parent: 'top',
      })
    ).resolves.toEqual({ items: [entity], total: 1, nextCursor: 'c-2' });
    await expect(
      listCatalogEntityDirectoryLetters('directory-library', 'performer', undefined, {})
    ).resolves.toEqual([{ letter: 'A' }, { letter: 'B', cursor: 'c-b' }]);

    const urls = fetchMock.mock.calls.map(([request]) => {
      const url = new URL((request as Request).url);
      return url.pathname + url.search;
    });
    expect(urls).toEqual([
      '/api/v1/libraries/directory-library/entity-directory/summary?kind=tag&limit=12&q=out&cursor=c-1',
      '/api/v1/libraries/directory-library/entity-directory?kind=studio&limit=60&parent=top',
      '/api/v1/libraries/directory-library/entity-directory/letters?kind=performer',
    ]);
    expect((fetchMock.mock.calls[0][0] as Request).headers.get('Velvet-Device-Class')).toBe('web');
  });

  it('preserves nullable and hierarchical relationships and surfaces deleted graphs', async () => {
    const parent = { ...entity, id: 'tag-parent', name: 'Parent' };
    const child = { ...entity, id: 'tag-child', name: 'Child', parentId: entity.id };
    const graph = {
      entity,
      parent,
      children: [child],
      scenes: [{ id: 'scene-1', title: 'Related scene' }],
      markers: [
        {
          id: 'marker-1',
          sceneId: 'scene-1',
          title: 'Highlight',
          startMs: 1000,
          endMs: null,
          tags: [entity],
          artwork: { id: '', status: 'missing', url: '' },
          editionTimings: [],
          createdAt: '2026-08-10T12:00:00Z',
          updatedAt: '2026-08-10T12:00:00Z',
        },
      ],
      childCount: 1,
      sceneCount: 1,
      markerCount: 1,
      externalAliasCount: 1,
      metadataClaimCount: 1,
      externalAliases: [{ namespace: 'stash:tag', externalId: '42' }],
      metadataClaims: [
        {
          id: 'claim-1',
          field: 'name',
          value: 'Feature',
          provider: 'fixture',
          providerVersion: '1',
          evidence: { source: 'test' },
          confidence: 0.9,
          authority: 10,
          observedAt: '2026-08-10T12:00:00Z',
        },
      ],
    };
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValueOnce(new Response(JSON.stringify(graph)))
        .mockResolvedValueOnce(
          new Response(
            JSON.stringify({ error: { message: 'The catalog entity was not found.' } }),
            { status: 404 }
          )
        )
    );

    await expect(getCatalogEntity('library-1', entity.id)).resolves.toEqual(graph);
    await expect(getCatalogEntity('library-1', entity.id)).rejects.toThrow(
      'The catalog entity was not found.'
    );
  });

  it('leaves the scenes out unless they are asked for', async () => {
    const fetchMock = vi.fn(async () => new Response(JSON.stringify({ scenes: [] })));
    vi.stubGlobal('fetch', fetchMock);
    await getCatalogEntity('library-1', 'entity-1');
    await getCatalogEntityById('entity-1');
    await getCatalogEntity('library-1', 'entity-1', undefined, true);
    const requested = fetchMock.mock.calls.map(([request]: unknown[]) => {
      const { pathname, search } = new URL((request as Request).url);
      return pathname + search;
    });
    expect(requested).toEqual([
      '/api/v1/libraries/library-1/entities/entity-1?includeScenes=false',
      '/api/v1/entities/entity-1?includeScenes=false',
      '/api/v1/libraries/library-1/entities/entity-1',
    ]);
  });

  // One shared key would show administration an entity without its scenes, or none asked for.
  it.each(['administration first', 'the other pages first'])(
    'keeps answers with and without scenes apart in the cache (%s)',
    async (order) => {
      vi.stubGlobal(
        'fetch',
        vi.fn(async (request: Request) => {
          const without = new URL(request.url).searchParams.get('includeScenes') === 'false';
          const scenes = without ? [] : [{ id: 'scene-1', title: 'Listed' }];
          return new Response(JSON.stringify({ entity, scenes, sceneCount: 1 }));
        })
      );
      const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
      const administration = async () =>
        expect(
          (await client.fetchQuery(catalogEntityQuery('library-1', 'entity-1'))).scenes
        ).toHaveLength(1);
      const otherPages = async () =>
        expect(
          (await client.fetchQuery(catalogEntityGraphQuery('library-1', 'entity-1'))).scenes
        ).toEqual([]);
      const reads = [administration, otherPages];
      if (order !== 'administration first') reads.reverse();
      for (const read of reads) await read();
      client.clear();
    }
  );

  it('walks a deeply nested hierarchy through bounded adjacent graphs', async () => {
    const idAt = (depth: number) => `tag-${String(depth).padStart(2, '0')}`;
    const entityAt = (depth: number) => ({
      ...entity,
      id: idAt(depth),
      name: `Nested ${depth}`,
      parentId: depth === 0 ? null : idAt(depth - 1),
    });
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = input instanceof Request ? input.url : String(input);
        const depth = Number(new URL(url).pathname.slice(-2));
        return new Response(
          JSON.stringify({
            entity: entityAt(depth),
            parent: depth === 0 ? null : entityAt(depth - 1),
            children: depth === 31 ? [] : [entityAt(depth + 1)],
            scenes: [],
            markers: [],
            childCount: depth === 31 ? 0 : 1,
            sceneCount: 0,
            markerCount: 0,
            externalAliasCount: 0,
            metadataClaimCount: 0,
            externalAliases: [],
            metadataClaims: [],
          })
        );
      })
    );

    for (let depth = 0; depth < 32; depth += 1) {
      const graph = await getCatalogEntity('library-1', idAt(depth));
      expect(graph.parent?.id ?? null).toBe(depth === 0 ? null : idAt(depth - 1));
    }
  });
});
