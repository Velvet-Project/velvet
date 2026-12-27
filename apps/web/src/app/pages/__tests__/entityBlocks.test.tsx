import React from 'react';
import { I18nProvider } from '@lingui/react';
import { i18n } from '@lingui/core';
import { act, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import {
  DEFAULT_EXCLUDED_ENTITIES,
  type ExcludedEntities,
} from '../../../platform/settings/entityExclusions';
import CanonicalEntities from '../CanonicalEntities';
import CanonicalEntityDetail from '../CanonicalEntityDetail';
import { SurfaceProvider } from '../../context/SurfaceProvider';
import { SettingsProvider } from '../../context/SettingsProvider';

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    user: { id: 'viewer', roles: ['user'] },
    isLoading: false,
    isAuthenticated: true,
  }),
}));
vi.mock('../../context/ClientPolicyProvider', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../context/ClientPolicyProvider')>()),
  useScopedClientPolicy: () => ({ imagesAllowed: true, galleriesAllowed: true }),
}));
const blocked = vi.hoisted(() => ({ current: {} as ExcludedEntities }));
vi.mock('../../context/SettingsProvider', async (importOriginal) => {
  const original = await importOriginal<typeof import('../../context/SettingsProvider')>();
  return {
    ...original,
    useSettings: () => ({ ...original.useSettings(), excludedEntities: blocked.current }),
  };
});

const libraryId = '00000000-0000-4000-8000-000000000001';
const id = (list: string, index: number) =>
  `00000000-0000-4000-8000-${list}${String(index).padStart(11, '0')}`;
const list = (name: string, count: number) =>
  Array.from({ length: count }, (_, index) => ({ id: id(name, index), name: `${name} ${index}` }));
const entity = (entityId: string, kind: string, name: string) => ({
  id: entityId,
  libraryId,
  kind,
  name,
  description: '',
  sceneCount: 7,
  artworkState: 'missing',
  artworkUrl: '',
  parentId: null,
  createdAt: '2026-08-11T00:00:00Z',
  updatedAt: '2026-08-11T00:00:00Z',
});
const studioId = id('e', 1);
const performerId = id('e', 2);
const parameters = {
  performer: 'performers',
  studio: 'studios',
  tag: 'tags',
} as const;

let requests: URL[];
const sent = (path: string) => requests.filter((url) => url.pathname.endsWith(path));

/** Renders a page; the returned function changes what is blocked. */
const renderPage = (page: React.ReactElement, address: string) => {
  let change!: () => void;
  const Page = () => {
    [, change] = React.useReducer((count: number) => count + 1, 0);
    return React.cloneElement(page);
  };
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <I18nProvider i18n={i18n}>
        <SettingsProvider>
          <SurfaceProvider>
            <TanStackRouterTestProvider initialEntries={[address]}>
              <Page />
            </TanStackRouterTestProvider>
          </SurfaceProvider>
        </SettingsProvider>
      </I18nProvider>
    </QueryClientProvider>
  );
  return (next: ExcludedEntities) => {
    blocked.current = next;
    act(() => change());
  };
};

beforeEach(() => {
  requests = [];
  blocked.current = DEFAULT_EXCLUDED_ENTITIES;
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const url = new URL(input instanceof Request ? input.url : String(input), location.origin);
    requests.push(url);
    const query = url.searchParams;
    if (url.pathname === '/api/v1/libraries')
      return Response.json({ items: [{ id: libraryId, name: 'Main library' }], nextCursor: null });
    if (url.pathname.endsWith('/letters'))
      return Response.json({ letters: query.has('excludeEntityId') ? [] : [{ letter: 'L' }] });
    if (url.pathname.endsWith('/entity-directory')) {
      const items = query.has('excludeEntityId')
        ? []
        : [entity(id('b', 0), query.get('kind')!, 'Left')];
      return Response.json({ items, total: items.length });
    }
    if (url.pathname.endsWith('/scenes')) {
      // As the server does: nothing is left of a performer or studio that is blocked itself.
      const own = query.get('performerId') ?? query.get('studioId') ?? '';
      const hidden = ['excludePerformerId', 'excludeStudioId'].some((name) =>
        query.getAll(name).includes(own)
      );
      const total = hidden
        ? 0
        : (query.get('contentType') === 'film' ? 4 : 9) - (query.has('excludeTagId') ? 3 : 0);
      return Response.json({ items: [], total, targets: [], nextCursor: null });
    }
    if (url.pathname.endsWith('/galleries'))
      return Response.json({ items: [], total: 0, nextCursor: null });
    if (url.pathname.endsWith(`/entities/${studioId}`))
      return Response.json({
        entity: entity(studioId, 'studio', 'Parent studio'),
        parent: null,
        children: [
          entity(id('c', 0), 'studio', 'First child'),
          entity(id('c', 1), 'studio', 'Second child'),
        ],
        scenes: [],
        markers: [],
        childCount: 2,
        sceneCount: 9,
        markerCount: 0,
        externalAliasCount: 0,
        metadataClaimCount: 0,
        externalAliases: [],
        metadataClaims: [],
      });
    if (url.pathname.endsWith(`/entities/${performerId}`))
      return Response.json({
        entity: entity(performerId, 'performer', 'Ada Reed'),
        parent: null,
        children: [],
        scenes: [],
        markers: [],
        childCount: 0,
        sceneCount: 9,
        markerCount: 0,
        externalAliasCount: 0,
        metadataClaimCount: 0,
        externalAliases: [],
        metadataClaims: [],
      });
    return new Response(null, { status: 404 });
  });
});
afterEach(() => vi.restoreAllMocks());

describe('performer, studio and tag lists', () => {
  it.each(['performer', 'studio', 'tag'] as const)(
    'leave out blocked entries of their kind: %s',
    async (kind) => {
      const change = renderPage(<CanonicalEntities kind={kind} />, `/${kind}s`);
      expect(await screen.findByText(`1 ${kind}`)).toBeInTheDocument();
      expect(requests.some((url) => url.searchParams.has('excludeEntityId'))).toBe(false);

      // Only the first 50 of a longer list are sent, of this kind, for the page and for the letters.
      const type = parameters[kind];
      change({
        scenes: list('a', 3),
        performers: list('b', 3),
        studios: list('c', 3),
        tags: list('d', 3),
        [type]: list('f', 52),
      });
      expect(await screen.findByText(`0 ${kind}s`)).toBeInTheDocument();
      const first50 = list('f', 50).map((item) => item.id);
      for (const path of ['/entity-directory', '/entity-directory/letters']) {
        await waitFor(() =>
          expect(sent(path).at(-1)?.searchParams.getAll('excludeEntityId')).toEqual(first50)
        );
      }

      change(DEFAULT_EXCLUDED_ENTITIES);
      expect(await screen.findByText(`1 ${kind}`)).toBeInTheDocument();
    }
  );
});

describe('a studio page', () => {
  it('leaves blocked scenes and films out of its lists and their counts', async () => {
    const change = renderPage(<CanonicalEntityDetail kind="studio" />, `/studio/${studioId}`);
    const tabs = await screen.findByRole('tablist', { name: 'Studio sections' });
    await waitFor(() =>
      expect(within(tabs).getByRole('tab', { name: 'Scenes' })).toHaveTextContent('Scenes9')
    );
    expect(within(tabs).getByRole('tab', { name: 'Films' })).toHaveTextContent('Films4');

    change({ scenes: list('a', 1), performers: list('b', 1), studios: [], tags: list('d', 51) });
    await waitFor(() =>
      expect(within(tabs).getByRole('tab', { name: 'Scenes' })).toHaveTextContent('Scenes6')
    );
    await waitFor(() =>
      expect(within(tabs).getByRole('tab', { name: 'Films' })).toHaveTextContent('Films1')
    );
    for (const { searchParams } of sent('/scenes').slice(-2)) {
      expect(searchParams.getAll('excludeSceneId')).toEqual([id('a', 0)]);
      expect(searchParams.getAll('excludePerformerId')).toEqual([id('b', 0)]);
      expect(searchParams.getAll('excludeTagId')).toHaveLength(50);
    }
  });

  it('leaves out blocked sub-studios', async () => {
    const change = renderPage(<CanonicalEntityDetail kind="studio" />, `/studio/${studioId}`);
    const tabs = await screen.findByRole('tablist', { name: 'Studio sections' });
    const tab = () => within(tabs).queryByRole('tab', { name: 'Sub-Studios' });
    expect(tab()).toHaveTextContent('Sub-Studios2');
    change({ ...DEFAULT_EXCLUDED_ENTITIES, studios: list('c', 1) });
    expect(tab()).toHaveTextContent('Sub-Studios1');
    // The header counts what is left, too.
    expect(screen.getByText('1 Sub-Studios')).toBeInTheDocument();
    const header = () => screen.getByText('1 Sub-Studios').closest('p');
    await waitFor(() => expect(header()?.textContent).toMatch(/\d+ \S+·1 Sub-Studios$/));
    // With no counts before it, it starts without a dot.
    change({
      ...DEFAULT_EXCLUDED_ENTITIES,
      studios: [...list('c', 1), { id: studioId, name: 'Parent studio' }],
    });
    await waitFor(() => expect(header()?.textContent).toBe('1 Sub-Studios'));
    change({ ...DEFAULT_EXCLUDED_ENTITIES, studios: list('c', 2) });
    expect(tab()).toBeNull();
  });
});

describe('the page of a blocked performer or studio', () => {
  it.each([
    ['performer', 'performers', performerId, 'Ada Reed'],
    ['studio', 'studios', studioId, 'Parent studio'],
  ] as const)(
    'says so and leads to Settings, until it is unblocked: %s',
    async (kind, type, own, name) => {
      const change = renderPage(<CanonicalEntityDetail kind={kind} />, `/${kind}/${own}`);
      await screen.findByRole('heading', { level: 1, name });
      expect(await screen.findByRole('tab', { name: 'Films' })).toBeInTheDocument();
      // Blocking somebody else says nothing here.
      change({ ...DEFAULT_EXCLUDED_ENTITIES, [type]: list('f', 2) });
      expect(screen.queryByText(/You blocked this/)).toBeNull();
      // A screen reader announces what changes inside an element that was there before.
      const status = screen.getAllByRole('status').find((element) => element.tagName === 'P');
      expect(status).toBeEmptyDOMElement();

      // The note also comes for one beyond the 50 that the lists apply.
      change({ ...DEFAULT_EXCLUDED_ENTITIES, [type]: [...list('f', 60), { id: own, name }] });
      expect(screen.getByText(/You blocked this/)).toBeInTheDocument();

      change({ ...DEFAULT_EXCLUDED_ENTITIES, [type]: [{ id: own, name }] });
      const note = screen.getByText(/You blocked this/);
      expect(note).toBe(status);
      expect(within(note).getByRole('link', { name: 'Unblock in Settings' })).toHaveAttribute(
        'href',
        '/settings#privacy'
      );
      expect(await screen.findByText('No related scenes are available.')).toBeInTheDocument();
      // Nothing on the page counts, offers or recommends what is hidden.
      expect(screen.queryByText(/^\d+ (scene|film)s?$/)).toBeNull();
      expect(screen.queryByRole('tab', { name: 'Films' })).toBeNull();
      expect(screen.queryByRole('tab', { name: 'Recommended' })).toBeNull();

      change(DEFAULT_EXCLUDED_ENTITIES);
      expect(screen.queryByText(/You blocked this/)).toBeNull();
      expect(await screen.findByRole('tab', { name: 'Films' })).toBeInTheDocument();
    }
  );

  it('opens its scenes when its address asks for recommendations', async () => {
    blocked.current = {
      ...DEFAULT_EXCLUDED_ENTITIES,
      performers: [{ id: performerId, name: 'Ada Reed' }],
    };
    renderPage(
      <CanonicalEntityDetail kind="performer" />,
      `/performer/${performerId}?tab=recommended`
    );
    expect(await screen.findByText('No related scenes are available.')).toBeVisible();
    expect(requests.some((url) => url.pathname.endsWith('/recommendations'))).toBe(false);
  });
});
