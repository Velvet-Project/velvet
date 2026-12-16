import React from 'react';
import { I18nProvider } from '@lingui/react';
import { i18n } from '@lingui/core';
import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import CanonicalEntities from '../CanonicalEntities';
import { SurfaceProvider } from '../../context/SurfaceProvider';
import { SettingsProvider, useSettings } from '../../context/SettingsProvider';
import * as settingsPersistence from '../../../platform/settings/settingsPersistence';

let sessionUser = { id: 'admin', roles: ['admin'] };

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: sessionUser, isLoading: false, isAuthenticated: true }),
}));

vi.mock('../../context/ClientPolicyProvider', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../context/ClientPolicyProvider')>()),
  useScopedClientPolicy: () => ({ imagesAllowed: true }),
}));

const libraryId = '00000000-0000-4000-8000-000000000001';

const observers: Array<(entries: Array<{ isIntersecting: boolean }>) => void> = [];
class ControlledIntersectionObserver {
  constructor(callback: (entries: Array<{ isIntersecting: boolean }>) => void) {
    observers.push(callback);
  }
  observe() {}
  unobserve() {}
  disconnect() {}
  takeRecords() {
    return [];
  }
}
const requestPath = (input: RequestInfo | URL): string => {
  const url = new URL(input instanceof Request ? input.url : String(input), window.location.origin);
  return `${url.pathname}${url.search}`;
};

const entity = (id: string, name: string, kind = 'tag') => ({
  id,
  libraryId,
  kind,
  name,
  description: '',
  sceneCount: 2,
  artworkState: 'missing',
  artworkUrl: '',
  parentId: null,
  createdAt: '2026-08-11T00:00:00Z',
  updatedAt: '2026-08-11T00:00:00Z',
});

const librariesResponse = () =>
  Response.json({ items: [{ id: libraryId, name: 'Main library' }], nextCursor: null });

const VideoModeControls = () => {
  const { setVRFilter } = useSettings();
  return (
    <>
      <button onClick={() => setVRFilter('vr-only')}>VR only</button>
      <button onClick={() => setVRFilter('no-vr')}>Flat only</button>
      <button onClick={() => setVRFilter('all')}>All videos</button>
    </>
  );
};

const renderPage = (child: React.ReactNode, entry: string) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <I18nProvider i18n={i18n}>
        <SettingsProvider>
          <SurfaceProvider>
            <TanStackRouterTestProvider initialEntries={[entry]}>
              {child}
            </TanStackRouterTestProvider>
          </SurfaceProvider>
        </SettingsProvider>
      </I18nProvider>
    </QueryClientProvider>
  );
};

describe('CanonicalEntities load states', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
    observers.length = 0;
    vi.stubGlobal('IntersectionObserver', ControlledIntersectionObserver);
    window.localStorage.clear();
    sessionUser = { id: 'admin', roles: ['admin'] };
  });

  // A search that matched a performer by an alias shows which alias, so the owner sees why Quinn
  // Finite answers "Corinne".
  it('shows the alias a search matched on the performer it found', async () => {
    const corinne = entity('corinne', 'Corinne', 'performer');
    const quinn = { ...entity('quinn', 'Quill Fenwick', 'performer'), matchedAlias: 'Corinne' };
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const path = requestPath(input);
      if (path.startsWith('/api/v1/libraries?')) return librariesResponse();
      if (path.startsWith(`/api/v1/libraries/${libraryId}/entity-directory?`)) {
        return Response.json({ items: [corinne, quinn], total: 2 });
      }
      return new Response(null, { status: 404 });
    });
    renderPage(<CanonicalEntities kind="performer" />, '/performers?q=corinne');
    expect(await screen.findByRole('link', { name: 'Quill Fenwick' })).toHaveTextContent(
      'AKA Corinne'
    );
    expect(screen.getByRole('link', { name: 'Corinne' })).not.toHaveTextContent('AKA');
    const actions = screen.getByRole('button', { name: 'More actions for Quill Fenwick' });
    expect(actions.closest('a')).toBeNull();
    fireEvent.click(actions);
    const dialog = await screen.findByRole('dialog');
    expect(await within(dialog).findByRole('button', { name: 'Edit performer' })).toBeVisible();
  });

  it('switches the studio directory and its counts with the global video mode', async () => {
    vi.spyOn(settingsPersistence, 'loadPersistedVisualSettingsState').mockResolvedValue(null);
    vi.spyOn(settingsPersistence, 'savePersistedVisualSettings').mockResolvedValue({
      outcome: 'saved',
    });
    const flat = entity('flat-studio', 'Flat studio', 'studio');
    const mixed = entity('mixed-studio', 'Mixed studio', 'studio');
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const path = requestPath(input);
      if (path.startsWith('/api/v1/libraries?')) return librariesResponse();
      if (path.startsWith(`/api/v1/libraries/${libraryId}/entity-directory?`)) {
        const video = new URL(path, window.location.origin).searchParams.get('video');
        const items =
          video === 'vr'
            ? [{ ...mixed, sceneCount: 1 }]
            : video === 'flat'
              ? [flat, { ...mixed, sceneCount: 3 }]
              : [flat, { ...mixed, sceneCount: 4 }];
        return Response.json({ items, total: items.length });
      }
      return new Response(null, { status: 404 });
    });
    renderPage(
      <>
        <VideoModeControls />
        <CanonicalEntities kind="studio" />
      </>,
      '/studios'
    );
    expect(await screen.findByRole('link', { name: 'Flat studio' })).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'VR only' }));
    expect(await screen.findByText('1 scene')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Flat studio' })).toBeNull();
    expect(screen.getByRole('link', { name: 'Mixed studio' })).toHaveAttribute(
      'href',
      '/studio/mixed-studio'
    );
    fireEvent.click(screen.getByRole('button', { name: 'Flat only' }));
    expect(await screen.findByText('3 scenes')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Flat studio' })).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'All videos' }));
    expect(await screen.findByText('4 scenes')).toBeInTheDocument();
  });

  // Core keeps a performer with a scene in the video choice (and the content
  // category, both on one scene) and counts only those scenes; the list, the A-Z starts and the
  // scene-count order all ask with both.
  it('switches the performer directory, its counts and its A–Z starts with video and category', async () => {
    vi.spyOn(settingsPersistence, 'loadPersistedVisualSettingsState').mockResolvedValue(null);
    vi.spyOn(settingsPersistence, 'savePersistedVisualSettings').mockResolvedValue({
      outcome: 'saved',
    });
    const flatOnly = entity('flat-performer', 'Flat performer', 'performer');
    const both = entity('both-performer', 'Both performer', 'performer');
    const requests: URL[] = [];
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const path = requestPath(input);
      if (path.startsWith('/api/v1/libraries?')) return librariesResponse();
      const url = new URL(path, window.location.origin);
      if (url.pathname.startsWith(`/api/v1/libraries/${libraryId}/entity-directory`)) {
        requests.push(url);
      }
      if (url.pathname === `/api/v1/libraries/${libraryId}/entity-directory/letters`) {
        return Response.json({ letters: [{ letter: 'B', cursor: '' }] });
      }
      if (url.pathname === `/api/v1/libraries/${libraryId}/entity-directory`) {
        const video = url.searchParams.get('video');
        const category = url.searchParams.get('category');
        const items =
          video === 'vr'
            ? [{ ...both, sceneCount: category === 'gay' ? 1 : 2 }]
            : video === 'flat'
              ? [flatOnly, { ...both, sceneCount: 3 }]
              : [flatOnly, { ...both, sceneCount: 5 }];
        return Response.json({ items, total: items.length });
      }
      return new Response(null, { status: 404 });
    });
    const CategoryControls = () => {
      const { setContentCategory } = useSettings();
      return <button onClick={() => setContentCategory('gay')}>Gay only</button>;
    };
    renderPage(
      <>
        <VideoModeControls />
        <CategoryControls />
        <CanonicalEntities kind="performer" />
      </>,
      '/performers'
    );
    expect(await screen.findByRole('link', { name: /Flat performer/ })).toBeInTheDocument();
    expect(requests.some((url) => url.searchParams.has('video'))).toBe(false);

    fireEvent.click(screen.getByRole('button', { name: 'VR only' }));
    expect(await screen.findByText('2 scenes')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /Flat performer/ })).toBeNull();
    const vrReads = requests.filter((url) => url.searchParams.get('video') === 'vr');
    expect(vrReads.map((url) => url.pathname.endsWith('/letters'))).toEqual(
      expect.arrayContaining([true, false])
    );

    fireEvent.click(screen.getByRole('button', { name: 'Gay only' }));
    expect(await screen.findByText('1 scene')).toBeInTheDocument();
    expect(
      requests.some(
        (url) =>
          url.pathname.endsWith('/entity-directory') &&
          url.searchParams.get('video') === 'vr' &&
          url.searchParams.get('category') === 'gay'
      )
    ).toBe(true);

    fireEvent.click(screen.getByRole('button', { name: 'Flat only' }));
    expect(await screen.findByText('3 scenes')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: /Flat performer/ })).toBeInTheDocument();
  });

  // Studios follow the content category as performers do, with the video choice on
  // the same scenes; the A-Z starts ask with both, and a list Core is still sorting says so and is
  // read again.
  it('switches the studio directory and its A–Z starts with the content category', async () => {
    vi.spyOn(settingsPersistence, 'loadPersistedVisualSettingsState').mockResolvedValue(null);
    vi.spyOn(settingsPersistence, 'savePersistedVisualSettings').mockResolvedValue({
      outcome: 'saved',
    });
    const straight = entity('straight-studio', 'Straight studio', 'studio');
    const gay = entity('gay-studio', 'Gay studio', 'studio');
    const requests: URL[] = [];
    let sorted = false;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const path = requestPath(input);
      if (path.startsWith('/api/v1/libraries?')) return librariesResponse();
      const url = new URL(path, window.location.origin);
      if (url.pathname.startsWith(`/api/v1/libraries/${libraryId}/entity-directory`)) {
        requests.push(url);
      }
      if (url.pathname === `/api/v1/libraries/${libraryId}/entity-directory/letters`) {
        return Response.json({ letters: [{ letter: 'G', cursor: '' }] });
      }
      if (url.pathname === `/api/v1/libraries/${libraryId}/entity-directory`) {
        const category = url.searchParams.get('category');
        const video = url.searchParams.get('video');
        if (category === 'gay') {
          const items = [{ ...gay, sceneCount: video === 'vr' ? 1 : 3 }];
          // The first read under the category is still being sorted; a later one is not.
          const pending = !sorted;
          sorted = true;
          return Response.json({
            items,
            total: items.length,
            ...(pending ? { contentCategoriesPending: true } : {}),
          });
        }
        const items = [straight, { ...gay, sceneCount: 5 }];
        return Response.json({ items, total: items.length });
      }
      return new Response(null, { status: 404 });
    });
    const CategoryControls = () => {
      const { setContentCategory } = useSettings();
      return <button onClick={() => setContentCategory('gay')}>Gay only</button>;
    };
    renderPage(
      <>
        <VideoModeControls />
        <CategoryControls />
        <CanonicalEntities kind="studio" />
      </>,
      '/studios'
    );
    expect(await screen.findByRole('link', { name: /Straight studio/ })).toBeInTheDocument();
    expect(requests.some((url) => url.searchParams.has('category'))).toBe(false);

    fireEvent.click(screen.getByRole('button', { name: 'Gay only' }));
    expect(await screen.findByText('3 scenes')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /Straight studio/ })).toBeNull();
    expect(
      await screen.findByText(
        'Sorting your library into content categories. This list may be incomplete for a moment.'
      )
    ).toBeInTheDocument();
    const gayReads = requests.filter((url) => url.searchParams.get('category') === 'gay');
    expect(gayReads.map((url) => url.pathname.endsWith('/letters'))).toEqual(
      expect.arrayContaining([true, false])
    );

    fireEvent.click(screen.getByRole('button', { name: 'VR only' }));
    expect(await screen.findByText('1 scene')).toBeInTheDocument();
    expect(
      requests.some(
        (url) =>
          url.pathname.endsWith('/entity-directory') &&
          url.searchParams.get('category') === 'gay' &&
          url.searchParams.get('video') === 'vr'
      )
    ).toBe(true);
    expect(
      screen.queryByText(
        'Sorting your library into content categories. This list may be incomplete for a moment.'
      )
    ).toBeNull();
  });

  it('orders performers by their scene count under the video choice', async () => {
    vi.spyOn(settingsPersistence, 'loadPersistedVisualSettingsState').mockResolvedValue(null);
    vi.spyOn(settingsPersistence, 'savePersistedVisualSettings').mockResolvedValue({
      outcome: 'saved',
    });
    const requests: URL[] = [];
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const path = requestPath(input);
      if (path.startsWith('/api/v1/libraries?')) return librariesResponse();
      const url = new URL(path, window.location.origin);
      if (url.pathname === `/api/v1/libraries/${libraryId}/entity-directory`) {
        requests.push(url);
        return Response.json({
          items: [entity('p1', 'Performer one', 'performer')],
          total: 1,
        });
      }
      return new Response(null, { status: 404 });
    });
    renderPage(
      <>
        <VideoModeControls />
        <CanonicalEntities kind="performer" />
      </>,
      '/performers?sort=sceneCount&direction=desc'
    );
    expect(await screen.findByRole('link', { name: /Performer one/ })).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'VR only' }));
    await vi.waitFor(() =>
      expect(
        requests.some(
          (url) =>
            url.searchParams.get('sort') === 'sceneCount' && url.searchParams.get('video') === 'vr'
        )
      ).toBe(true)
    );
  });

  it('never sends the video or category choice for tags', async () => {
    vi.spyOn(settingsPersistence, 'loadPersistedVisualSettingsState').mockResolvedValue(null);
    vi.spyOn(settingsPersistence, 'savePersistedVisualSettings').mockResolvedValue({
      outcome: 'saved',
    });
    const requests: URL[] = [];
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const path = requestPath(input);
      if (path.startsWith('/api/v1/libraries?')) return librariesResponse();
      const url = new URL(path, window.location.origin);
      if (url.pathname.startsWith(`/api/v1/libraries/${libraryId}/entity-directory`)) {
        requests.push(url);
        if (url.pathname.endsWith('/letters')) return Response.json({ letters: [] });
        return Response.json({ items: [entity('t1', 'Tag one')], total: 1 });
      }
      return new Response(null, { status: 404 });
    });
    renderPage(
      <>
        <VideoModeControls />
        <CanonicalEntities kind="tag" />
      </>,
      '/tags'
    );
    expect(await screen.findByRole('link', { name: /Tag one/ })).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'VR only' }));
    await act(async () => {});
    expect(requests.length).toBeGreaterThan(0);
    expect(requests.some((url) => url.searchParams.has('video'))).toBe(false);
    expect(requests.some((url) => url.searchParams.has('category'))).toBe(false);
  });

  it('shows a directory failure with a retry and never the empty state at the same time', async () => {
    let fail = true;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) return librariesResponse();
      if (url.startsWith(`/api/v1/libraries/${libraryId}/entity-directory?`)) {
        if (fail) return Response.json({ error: { message: 'db down' } }, { status: 503 });
        return Response.json({ items: [entity('tag-1', 'Outdoor')], total: 1 });
      }
      return new Response(null, { status: 404 });
    });

    renderPage(<CanonicalEntities kind="tag" />, '/tags');

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('The catalog could not be loaded.');
    expect(alert).not.toHaveTextContent('db down');
    expect(screen.queryByText('No tags yet')).toBeNull();

    fail = false;
    fireEvent.click(within(alert).getByRole('button', { name: 'Try again' }));
    expect(await screen.findByRole('link', { name: /Outdoor/ })).toBeInTheDocument();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('shows a local skeleton while the directory loads instead of rows or an empty state', async () => {
    let release: (() => void) | null = null;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) return librariesResponse();
      if (url.startsWith(`/api/v1/libraries/${libraryId}/entity-directory?`)) {
        await new Promise<void>((resolve) => {
          release = resolve;
        });
        return Response.json({ items: [entity('tag-1', 'Outdoor')], total: 1 });
      }
      return new Response(null, { status: 404 });
    });

    renderPage(<CanonicalEntities kind="tag" />, '/tags');

    expect(await screen.findByTestId('entity-list-skeleton')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Filters' })).toBeEnabled();
    expect(screen.queryByText('No tags yet')).toBeNull();
    await act(async () => {
      release?.();
    });
    expect(await screen.findByRole('link', { name: /Outdoor/ })).toBeInTheDocument();
    expect(screen.queryByTestId('entity-list-skeleton')).toBeNull();
  });

  it('retries a failed provider-match directory without showing an empty result', async () => {
    let fail = true;
    let filteredRequests = 0;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) return librariesResponse();
      if (
        url.startsWith(`/api/v1/libraries/${libraryId}/entity-directory?`) &&
        url.includes('organization=unorganized')
      ) {
        filteredRequests += 1;
        if (fail) return Response.json({ error: { message: 'boom' } }, { status: 503 });
        return Response.json({
          items: [entity('p-1', 'First performer', 'performer')],
          total: 1,
        });
      }
      return new Response(null, { status: 404 });
    });

    renderPage(<CanonicalEntities kind="performer" />, '/performers?organization=unorganized');

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('The catalog could not be loaded.');
    expect(screen.queryByText('No catalog items match this view.')).toBeNull();
    expect(filteredRequests).toBe(1);
    fail = false;
    fireEvent.click(within(alert).getByRole('button', { name: 'Try again' }));
    expect(await screen.findByRole('link', { name: 'First performer' })).toBeInTheDocument();
    expect(filteredRequests).toBe(2);
  });

  it('makes the whole tag chip one link with no nested controls', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) return librariesResponse();
      if (url.startsWith(`/api/v1/libraries/${libraryId}/entity-directory?`)) {
        return Response.json({ items: [entity('tag-1', 'Outdoor')], total: 1 });
      }
      return new Response(null, { status: 404 });
    });

    renderPage(<CanonicalEntities kind="tag" />, '/tags');

    const link = await screen.findByRole('link', { name: /Outdoor/ });
    expect(within(link).getByText('2 scenes')).toBeInTheDocument();
    expect(link).toHaveClass('px-3', 'py-2');
    expect(link.className).toMatch(/focus-visible:ring/);
    expect(within(link).queryAllByRole('link')).toHaveLength(0);
    expect(within(link).queryAllByRole('button')).toHaveLength(0);
    const item = link.closest('li');
    expect(item?.querySelectorAll('a, button')).toHaveLength(1);
  });
});

// The A–Z index on large screens is a vertical rail that fits all 27 entries.
// A letter jump while Core is still sorting the library into the chosen
// category. Each refresh reads the A-Z index again (which rebuilds the snapshot) and walks from the
// letter's new cursor, so entities sorted in meanwhile appear; once a read says sorting is done,
// one more read takes the finished snapshot (with a new letter), and the polling stops.
describe('CanonicalEntities while Core is sorting', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
    observers.length = 0;
    vi.stubGlobal('IntersectionObserver', ControlledIntersectionObserver);
    window.localStorage.clear();
    sessionUser = { id: 'admin', roles: ['admin'] };
  });

  it('follows a non-first letter jump to the rebuilt snapshot until sorting is done', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    onTestFinished(() => vi.useRealTimers());
    vi.spyOn(settingsPersistence, 'loadPersistedVisualSettingsState').mockResolvedValue(null);
    const studio = (id: string, name: string) => entity(id, name, 'studio');
    // Each read of the letters is a newer snapshot: the backfill adds Mosaic, then Mostly and Zenith.
    const snapshots = [
      {
        letters: [
          { letter: 'A', cursor: '' },
          { letter: 'M', cursor: 'm1' },
        ],
      },
      {
        letters: [
          { letter: 'A', cursor: '' },
          { letter: 'M', cursor: 'm2' },
        ],
      },
      {
        letters: [
          { letter: 'A', cursor: '' },
          { letter: 'M', cursor: 'm3' },
          { letter: 'Z', cursor: 'z3' },
        ],
      },
    ];
    const pages: Record<string, { names: string[]; pending: boolean }> = {
      m1: { names: ['Moon'], pending: true },
      m2: { names: ['Moon', 'Mosaic'], pending: false },
      m3: { names: ['Moon', 'Mosaic', 'Mostly'], pending: false },
    };
    let letterReads = 0;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const path = requestPath(input);
      if (path.startsWith('/api/v1/libraries?')) return librariesResponse();
      const url = new URL(path, window.location.origin);
      if (url.pathname === `/api/v1/libraries/${libraryId}/entity-directory/letters`) {
        const snapshot = snapshots[Math.min(letterReads, snapshots.length - 1)];
        letterReads += 1;
        return Response.json(snapshot);
      }
      if (url.pathname === `/api/v1/libraries/${libraryId}/entity-directory`) {
        const page = pages[url.searchParams.get('cursor') ?? ''] ?? { names: [], pending: false };
        const items = page.names.map((name) => studio(name.toLowerCase(), name));
        return Response.json({
          items,
          total: items.length,
          ...(page.pending ? { contentCategoriesPending: true } : {}),
        });
      }
      return new Response(null, { status: 404 });
    });
    renderPage(<CanonicalEntities kind="studio" />, '/studios?letter=M');

    expect(await screen.findByRole('link', { name: /Moon/ })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /Mosaic/ })).toBeNull();
    expect(
      screen.getByText(
        'Sorting your library into content categories. This list may be incomplete for a moment.'
      )
    ).toBeInTheDocument();

    // The poll reads the letters again and walks M from its new cursor.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5000);
    });
    expect(await screen.findByRole('link', { name: /Mosaic/ })).toBeInTheDocument();
    // That read says sorting is done; one more read takes the finished snapshot.
    expect(await screen.findByRole('link', { name: /Mostly/ })).toBeInTheDocument();
    expect(letterReads).toBe(3);
    expect(
      screen.queryByText(
        'Sorting your library into content categories. This list may be incomplete for a moment.'
      )
    ).toBeNull();
    const rail = (await screen.findAllByRole('navigation', { name: 'A–Z' })).find(
      (element) => within(element).queryAllByRole('button').length > 0
    );
    await vi.waitFor(() =>
      expect(within(rail!).getByRole('button', { name: 'Jump to Z' })).toBeEnabled()
    );

    // And then it stops.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15000);
    });
    expect(letterReads).toBe(3);
  });
});

describe('CanonicalEntities A–Z rail', () => {
  const studio = (id: string, name: string) => entity(id, name, 'studio');
  const fromA = [studio('a', 'Alpha'), studio('a2', 'Aurora'), studio('m', 'Moon')];
  let delayJump: Promise<void> | undefined;
  const fromM = [studio('m', 'Moon'), studio('m2', 'Mosaic'), studio('z', 'Zenith')];

  beforeEach(() => {
    vi.restoreAllMocks();
    observers.length = 0;
    vi.stubGlobal('IntersectionObserver', ControlledIntersectionObserver);
    window.localStorage.clear();
    sessionUser = { id: 'admin', roles: ['admin'] };
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const path = requestPath(input);
      if (path.startsWith('/api/v1/libraries?')) return librariesResponse();
      if (path.startsWith(`/api/v1/libraries/${libraryId}/entity-directory/letters`)) {
        return Response.json({
          letters: [
            { letter: 'A', cursor: '' },
            { letter: 'M', cursor: 'cursor-m' },
            { letter: 'Z', cursor: 'cursor-z' },
          ],
        });
      }
      if (path.startsWith(`/api/v1/libraries/${libraryId}/entity-directory?`)) {
        const cursor = new URL(path, window.location.origin).searchParams.get('cursor');
        if (cursor === 'cursor-m') await delayJump;
        const items = cursor === 'cursor-m' ? fromM : fromA;
        return Response.json({ items, total: 4 });
      }
      return new Response(null, { status: 404 });
    });
  });

  const rail = async () => {
    await screen.findAllByRole('link', { name: /Alpha|Moon/ });
    const jump = await screen.findByRole('button', { name: 'Jump to M' });
    const navigation = jump.closest('nav')!;
    await vi.waitFor(() =>
      expect(within(navigation).getByRole('button', { name: 'Jump to M' })).toBeEnabled()
    );
    return navigation;
  };

  it('lists all 27 entries and disables the letters with no entries', async () => {
    renderPage(<CanonicalEntities kind="studio" />, '/studios');
    const navigation = await rail();
    expect(within(navigation).getAllByRole('button')).toHaveLength(27);
    expect(within(navigation).getByRole('button', { name: 'Jump to A' })).toBeEnabled();
    expect(within(navigation).getByRole('button', { name: 'Jump to Z' })).toBeEnabled();
    for (const empty of ['B', 'L', 'N', 'Y', '#'])
      expect(within(navigation).getByRole('button', { name: `Jump to ${empty}` })).toBeDisabled();
    // No horizontal letter scroller is left on large screens.
    expect(
      document.querySelector('.overflow-x-auto [data-letter], nav .overflow-x-auto')
    ).toBeNull();
  });

  it('keeps the previous cards and active letter controls during a slow jump', async () => {
    const pending = Promise.withResolvers<void>();
    const original = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = vi.fn();
    onTestFinished(() => {
      Element.prototype.scrollIntoView = original;
    });
    delayJump = pending.promise;
    onTestFinished(() => {
      pending.resolve();
      delayJump = undefined;
    });
    renderPage(<CanonicalEntities kind="studio" />, '/studios');
    const nav = await rail();
    const jump = within(nav).getByRole('button', { name: 'Jump to M' });
    fireEvent.click(jump, { detail: 0 });
    await vi.waitFor(() => expect(jump).toHaveAttribute('aria-current', 'true'));
    expect(screen.getByRole('link', { name: /Alpha/ })).toBeInTheDocument();
    expect(nav).toBeInTheDocument();
    pending.resolve();
    expect(await screen.findByRole('link', { name: /Mosaic/ })).toBeInTheDocument();
  });

  it('jumps to the first entry of a letter and scrolls the directory to it', async () => {
    const scrollIntoView = vi.fn();
    const original = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = scrollIntoView;
    onTestFinished(() => {
      Element.prototype.scrollIntoView = original;
    });
    renderPage(<CanonicalEntities kind="studio" />, '/studios');
    const navigation = await rail();
    fireEvent.click(within(navigation).getByRole('button', { name: 'Jump to M' }), { detail: 0 });
    expect(await screen.findByRole('link', { name: /Mosaic/ })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /Alpha/ })).toBeNull();
    const firstCard = screen.getAllByRole('link', { name: /Moon|Mosaic|Zenith/ })[0];
    expect(firstCard).toHaveAccessibleName(/Moon/);
    expect(scrollIntoView).toHaveBeenCalledWith({ block: 'start' });
    await vi.waitFor(() =>
      expect(within(navigation).getByRole('button', { name: 'Jump to M' })).toHaveAttribute(
        'aria-current',
        'true'
      )
    );
  });

  it('highlights the letter whose entries reached the top while scrolling', async () => {
    // Where each letter header sits in the viewport.
    const tops: Record<string, number> = { A: 200, M: 900 };
    const rect = Element.prototype.getBoundingClientRect;
    vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (
      this: Element
    ) {
      const letter = (this as HTMLElement).dataset?.directoryLetter;
      return letter ? ({ top: tops[letter] } as DOMRect) : rect.call(this);
    });
    renderPage(<CanonicalEntities kind="studio" />, '/studios');
    const navigation = await rail();
    const current = () =>
      within(navigation)
        .getAllByRole('button')
        .filter((button) => button.getAttribute('aria-current') === 'true')
        .map((button) => button.textContent);
    expect(current()).toEqual(['A']);
    const headers = document.querySelectorAll<HTMLElement>('[data-directory-letter]');
    expect([...headers].map((header) => header.dataset.directoryLetter)).toEqual(['A', 'M']);
    // M's header scrolls up under the page header.
    Object.assign(tops, { A: -400, M: 40 });
    act(() => {
      window.dispatchEvent(new Event('scroll'));
    });
    await vi.waitFor(() => expect(current()).toEqual(['M']));
    // Back up: A again.
    Object.assign(tops, { A: 120, M: 820 });
    act(() => {
      window.dispatchEvent(new Event('scroll'));
    });
    await vi.waitFor(() => expect(current()).toEqual(['A']));
  });
});
