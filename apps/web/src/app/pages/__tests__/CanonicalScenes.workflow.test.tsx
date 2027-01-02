import VideoTypeDropdown from '../../../components/VideoTypeDropdown';
import React from 'react';
import { I18nProvider } from '@lingui/react';
import { i18n } from '@lingui/core';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { useRouterState } from '@tanstack/react-router';
import { beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import {
  observeOfflineAccount,
  retireOfflineAccount,
} from '../../../modules/user-data/accountState';
import CanonicalScenes from '../CanonicalScenes';
import CanonicalSceneDetail from '../CanonicalSceneDetail';
import CanonicalEntities from '../CanonicalEntities';
import CanonicalEntityDetail from '../CanonicalEntityDetail';
import CanonicalPerformerEdit from '../CanonicalPerformerEdit';
import { appRouter } from '../../../platform/router/appRouter';
import { queryClient as appQueryClient } from '../../../platform/query/client';
import { queryKeys } from '../../../platform/query/keys';
import { SurfaceProvider } from '../../context/SurfaceProvider';
import { SettingsProvider } from '../../context/SettingsProvider';
import SavedSearchesSection from '../../../components/SavedSearchesSection';
import { useAccountSavedSearches } from '../../../platform/query/savedSearchQueryOptions';
import type { SavedSearch, SavedSearchInput } from '../../../platform/velvet/savedSearchesSdk';

function AccountSavedSearchesSection() {
  return <SavedSearchesSection collection={useAccountSavedSearches()} />;
}

// Saved searches through an in-memory server copy; off unless a test turns it on.
const savedSearches = vi.hoisted(() => ({
  available: false,
  stored: [] as SavedSearch[],
  puts: [] as Array<{ id: string; body: SavedSearchInput }>,
}));
vi.mock('../../../platform/velvet/savedSearchesSdk', () => ({
  savedSearchesAvailable: async () => savedSearches.available,
  listSavedSearches: async () => savedSearches.stored,
  putSavedSearch: async (id: string, body: SavedSearchInput) => {
    savedSearches.puts.push({ id, body });
    const stored = {
      id,
      name: body.name,
      page: body.page,
      query: body.query ?? '',
      filters: body.filters ?? {},
      createdAt: '2026-11-18T12:00:00Z',
      updatedAt: '2026-11-18T12:00:00Z',
    } as SavedSearch;
    savedSearches.stored = [...savedSearches.stored.filter((item) => item.id !== id), stored];
    return stored;
  },
  deleteSavedSearch: async (id: string) => {
    savedSearches.stored = savedSearches.stored.filter((item) => item.id !== id);
  },
  newSavedSearchId: () => 'search-1',
}));
// Clips have their own tests; here the server stores none, and the page never reads
// the shared user-data status for them.
vi.mock('../../../platform/velvet/clipAvailability', () => ({
  clipsAvailable: async () => false,
}));
vi.mock('../../../platform/velvet/clipsSdk', () => ({
  listClips: async () => [],
  putClip: async () => {
    throw new Error('unavailable');
  },
  deleteClip: async () => undefined,
  newClipId: () => 'clip-1',
}));

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: sessionUser, isLoading: false, isAuthenticated: true }),
}));

let sessionUser = { id: 'admin', roles: ['admin'] };

vi.mock('../../../components/VidstackVideoPlayer', () => ({
  default: ({ src }: { src: string }) => <div data-testid="canonical-hls-player" data-src={src} />,
}));

const libraryId = '00000000-0000-4000-8000-000000000001';
const sceneId = '00000000-0000-4000-8000-000000000002';
const tagId = '00000000-0000-4000-8000-000000000003';

const performerId = '00000000-0000-4000-8000-000000000004';
const otherLibraryId = '00000000-0000-4000-8000-000000000005';

const LocationProbe: React.FC = () => {
  const searchStr = useRouterState({ select: (state) => state.location.searchStr });
  return <output data-testid="location-search">{searchStr}</output>;
};

const currentSearch = () =>
  new URLSearchParams(screen.getByTestId('location-search').textContent ?? '');

const requestPath = (input: RequestInfo | URL): string => {
  const url = new URL(input instanceof Request ? input.url : String(input), window.location.origin);
  return `${url.pathname}${url.search}`;
};

const scene = {
  id: sceneId,
  library: { id: libraryId, name: 'Main library' },
  title: 'VR feature',
  createdAt: '2026-08-11T00:00:00Z',
  updatedAt: '2026-08-11T00:00:00Z',
  artworkState: 'missing',
  artworkUrl: '',
  externalAliases: [{ namespace: 'stash', externalId: '42' }],
  editions: [
    {
      id: 'edition-1',
      name: 'VR release',
      position: 0,
      presentations: [
        {
          id: 'presentation-1',
          position: 0,
          kind: 'vr180',
          projection: 'equirectangular_180',
          horizontalFov: 180,
          verticalFov: 180,
          stereoLayout: 'side_by_side',
          eyeOrder: 'left_first',
          lensProfile: '',
          flatViewMode: 'viewport',
          projectionEvidence: null,
          renditions: [
            {
              id: 'rendition-1',
              position: 0,
              label: 'VR 4K',
              container: 'mov,mp4,m4a,3gp,3g2,mj2',
              videoCodec: 'hevc',
              audioCodec: 'aac',
              width: 3840,
              height: 1920,
              bitrate: 12000000,
              frameRate: '30000/1001',
              durationMs: 60000,
              blob: { id: 'blob-1', sha256: 'a'.repeat(64), sizeBytes: 42 },
              availability: [
                {
                  locationId: 'location-1',
                  libraryId,
                  sourceId: 'source-1',
                  source: { id: 'source-1', name: 'Primary', kind: 'filesystem', enabled: true },
                  available: true,
                  missingAt: null,
                },
                {
                  locationId: 'location-2',
                  libraryId,
                  sourceId: 'source-2',
                  source: { id: 'source-2', name: 'Archive', kind: 'filesystem', enabled: true },
                  available: false,
                  missingAt: '2026-08-11T01:00:00Z',
                },
              ],
              seekAssets: [
                {
                  type: 'preview',
                  status: 'ready',
                  assetId: 'asset-preview',
                  generatorVersion: 'preview-video-v1',
                  url: '/api/v1/libraries/library/generated-assets/asset-preview/content',
                },
                { type: 'sprite', status: 'pending', assetId: '', generatorVersion: '', url: '' },
                { type: 'vtt', status: 'missing', assetId: '', generatorVersion: '', url: '' },
                {
                  type: 'perceptual_fingerprint',
                  status: 'failed',
                  assetId: 'asset-fingerprint',
                  generatorVersion: 'perceptual-fingerprint-v1',
                  url: '',
                },
                { type: 'heatmap', status: 'stale', assetId: '', generatorVersion: '', url: '' },
              ],
            },
          ],
        },
      ],
    },
  ],
};

const timestamps = { createdAt: scene.createdAt, updatedAt: scene.updatedAt };
const mainLibrary = { id: libraryId, name: 'Main library' };
const librariesPage = (...items: object[]) => Response.json({ items, nextCursor: null });
const notFound = () => new Response(null, { status: 404 });

// Catalog fixtures; each test overrides only the fields it asserts on.
const sceneSummary = (overrides: Record<string, unknown> = {}) => ({
  id: sceneId,
  libraryId,
  title: 'VR feature',
  description: '',
  performers: [] as object[],
  studios: [] as object[],
  tags: [] as object[],
  durationMs: 0,
  width: 0,
  height: 0,
  isVr: false,
  interactive: false,
  ...timestamps,
  artworkState: 'missing',
  artworkUrl: '',
  ...overrides,
});
const entityRecord = (overrides: Record<string, unknown> = {}) => ({
  id: tagId,
  libraryId,
  kind: 'performer',
  name: 'Canonical performer',
  description: '',
  parentId: null,
  ...timestamps,
  ...overrides,
});
const relation = (id: string, kind: string, name: string) => ({
  id,
  libraryId,
  kind,
  name,
  description: '',
  parentId: null,
});
const stashClaim = (id: string, field: string, value: unknown) => ({
  id,
  field,
  value,
  provider: 'stashdb',
  providerVersion: 'stash-box-v1',
  evidence: {},
  confidence: 1,
  authority: 100,
  observedAt: scene.updatedAt,
});

// Serves one scene detail with empty relationships.
const mockSceneDetail = (detail: object = scene) =>
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const path = requestPath(input);
    if (path === `/api/v1/scenes/${sceneId}`) return Response.json(detail);
    if (path.includes('/relationships/')) return Response.json({ items: [] });
    return notFound();
  });

const createTestClient = () =>
  new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });

const renderPage = (child: React.ReactNode, entry: string, client = createTestClient()) => {
  // Re-spying a spied fetch returns the same spy, so wrap its current implementation instead.
  const currentFetch = globalThis.fetch;
  const fixtureFetch =
    (vi.isMockFunction(currentFetch) && currentFetch.getMockImplementation()) || currentFetch;
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const response = await fixtureFetch(input, init);
    // Authenticated page fixtures need an explicit image policy, just like production.
    if (requestPath(input).startsWith('/api/v1/client-policy') && response.status === 404) {
      return Response.json({
        version: 'v1',
        environment: 'production',
        revision: 1,
        expiresAt: new Date(Date.now() + 600_000).toISOString(),
        cacheTtlSeconds: 60,
        appliedScopes: [`library:${libraryId}`],
        rules: {
          imagesAllowed: true,
          galleriesAllowed: true,
          originalMediaAllowed: true,
          downloadsAllowed: true,
          maxDownloadBytes: 1_000_000,
          immersivePlaybackAllowed: true,
          offlineStorageAllowed: false,
          castingAllowed: false,
          externalPlaybackAllowed: false,
          passthroughAllowed: false,
          mixedRealityAllowed: false,
          spatialSensingAllowed: false,
          interactiveDevicesAllowed: false,
          maxDownloadItems: 1,
          downloadRetentionHours: 1,
          maxPlaybackWidth: 7680,
          maxPlaybackHeight: 4320,
          maxPlaybackBitrate: 100_000_000,
          allowedRenditionClasses: ['stream'],
        },
      });
    }
    return response;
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

// The status element that says something; one for a blocked performer or studio is always there.
const notice = (_text: string, element: Element | null) =>
  element?.getAttribute('role') === 'status' && element.textContent !== '';

describe('canonical scene workflow', () => {
  beforeEach(() => {
    observeOfflineAccount(null);
    vi.restoreAllMocks();
    window.localStorage.clear();
    sessionUser = { id: 'admin', roles: ['admin'] };
    Object.assign(savedSearches, { available: false, stored: [], puts: [] });
  });

  it('saves the browse page exactly as it is and reopens it from My Collection', async () => {
    savedSearches.available = true;
    // Saved searches are read for a signed-in account (see accountQueries).
    observeOfflineAccount('oidc\0https://auth.test\0admin', 'a'.repeat(64));
    onTestFinished(() => retireOfflineAccount());
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) return librariesPage(mainLibrary);
      if (url.startsWith(`/api/v1/libraries/${libraryId}/scenes?`))
        return Response.json({ items: [], total: 0, nextCursor: null });
      return notFound();
    });
    const first = renderPage(
      <CanonicalScenes />,
      `/scenes?q=beach&tags=${tagId}&sort=duration&dir=ASC&cursor=page-two`
    );
    await screen.findByText('No canonical scenes match this view.', {}, { timeout: 5000 });
    expect(screen.queryByTestId('scene-grid-skeleton')).not.toBeInTheDocument();
    fireEvent.click(await screen.findByRole('button', { name: 'Save search' }));
    const dialog = await screen.findByRole('dialog', { name: 'Save search' });
    const name = within(dialog).getByLabelText('Name');
    expect(name).toHaveValue('“beach” · 1 tag');
    fireEvent.change(name, { target: { value: 'Long beach scenes' } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
    expect(await within(dialog).findByRole('status')).toHaveTextContent('Search saved.');
    expect(savedSearches.puts).toEqual([
      {
        id: 'search-1',
        body: {
          name: 'Long beach scenes',
          page: 'scenes',
          query: 'beach',
          filters: {
            contentCategory: 'all',
            contentType: 'scene',
            dir: 'ASC',
            sort: 'duration',
            tags: tagId,
            vrFilter: 'all',
            watchedSceneVisibility: 'show',
          },
        },
      },
    ]);
    first.unmount();

    // Reopening from My Collection restores the URL; applying the saved settings is covered by
    // SavedSearchesSection's own test (this harness cannot resolve the account's settings).
    renderPage(
      <>
        <AccountSavedSearchesSection />
        <LocationProbe />
      </>,
      '/collection'
    );
    fireEvent.click(await screen.findByRole('button', { name: 'Open Long beach scenes' }));
    await waitFor(() =>
      expect(Object.fromEntries(currentSearch())).toEqual({
        q: 'beach',
        dir: 'ASC',
        sort: 'duration',
        tags: tagId,
      })
    );
  });

  it('saves the performers directory from its own URL, with its category and video choice', async () => {
    savedSearches.available = true;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) return librariesPage(mainLibrary);
      return notFound();
    });
    renderPage(
      <CanonicalEntities kind="performer" />,
      '/performers?letter=B&gender=female&sort=sceneCount&dir=desc&cursor=next'
    );
    fireEvent.click(await screen.findByRole('button', { name: 'Save search' }));
    const dialog = await screen.findByRole('dialog', { name: 'Save search' });
    expect(within(dialog).getByLabelText('Name')).toHaveValue('Performers · B');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
    await within(dialog).findByRole('status');
    expect(savedSearches.puts).toEqual([
      {
        id: 'search-1',
        body: {
          name: 'Performers · B',
          page: 'performers',
          query: '',
          filters: {
            contentCategory: 'all',
            dir: 'desc',
            gender: 'female',
            letter: 'B',
            sort: 'sceneCount',
            vrFilter: 'all',
          },
        },
      },
    ]);
  });

  it('offers Save search only when the server stores saved searches', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) return librariesPage(mainLibrary);
      if (url.startsWith(`/api/v1/libraries/${libraryId}/scenes?`))
        return Response.json({ items: [], total: 0, nextCursor: null });
      return notFound();
    });
    renderPage(<CanonicalScenes />, '/scenes?q=beach');
    expect(await screen.findByRole('heading', { name: 'Scenes' })).toBeTruthy();
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(screen.queryByRole('button', { name: 'Save search' })).toBeNull();
  });

  it('opens a dedicated Details-first edit route without preparing playback or mutating the scene', async () => {
    const fetchMock = mockSceneDetail();
    renderPage(<CanonicalSceneDetail requestedSceneId={sceneId} />, `/scene/${sceneId}/edit`);
    expect(await screen.findByRole('heading', { name: 'Edit scene' })).toBeVisible();
    expect(screen.getByRole('tab', { name: 'Details' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByLabelText('Title')).toHaveValue('VR feature');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Playback' })).not.toBeInTheDocument();
    expect(
      fetchMock.mock.calls.every(
        ([input, init]) =>
          (input instanceof Request ? input.method : (init?.method ?? 'GET')) === 'GET'
      )
    ).toBe(true);
    expect(appRouter.routesByPath['/scene/$id/edit']).toBeDefined();
  });

  it('loads the editor and its admin panels on demand for administrators', async () => {
    mockSceneDetail();
    renderPage(<CanonicalSceneDetail requestedSceneId={sceneId} />, `/scene/${sceneId}/edit`);

    const editor = await screen.findByRole('article', { name: /edit scene/i });
    expect(await within(editor).findByLabelText('Title')).toHaveValue('VR feature');
    fireEvent.click(within(editor).getByRole('tab', { name: 'Metadata' }));
    expect(
      await within(editor).findByRole('heading', { name: 'Metadata providers' })
    ).toBeVisible();
    fireEvent.click(within(editor).getByRole('tab', { name: 'Artwork' }));
    expect(await within(editor).findByRole('region', { name: 'Cover artwork' })).toBeVisible();
    fireEvent.click(within(editor).getByRole('tab', { name: 'Generate' }));
    expect(await within(editor).findByRole('button', { name: 'Rescan scene' })).toBeVisible();
  });

  it('puts relationships before advanced fields and separates choosing artwork from generation', async () => {
    mockSceneDetail();
    renderPage(<CanonicalSceneDetail requestedSceneId={sceneId} />, `/scene/${sceneId}/edit`);
    const tags = await screen.findByRole('combobox', { name: 'Search Tags' });
    expect(screen.getByRole('button', { name: 'Add external ID' })).not.toBeVisible();
    fireEvent.click(screen.getByText('More details'));
    const externalIds = screen.getByRole('button', { name: 'Add external ID' });
    expect(
      tags.compareDocumentPosition(externalIds) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
    fireEvent.change(screen.getByLabelText('Title'), { target: { value: 'My manual title' } });
    fireEvent.click(screen.getByRole('tab', { name: 'Artwork' }));
    expect(screen.getByRole('region', { name: 'Cover artwork' })).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Rescan scene' })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('tab', { name: 'Generate' }));
    expect(screen.getByRole('button', { name: 'Rescan scene' })).toBeVisible();
    expect(screen.queryByRole('region', { name: 'Cover artwork' })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Save changes' })).toBeVisible();
    fireEvent.click(screen.getByRole('tab', { name: 'Details' }));
    expect(screen.getByLabelText('Title')).toHaveValue('My manual title');
  });

  it('keeps the edit draft unless navigation is explicitly confirmed', async () => {
    const user = userEvent.setup();
    mockSceneDetail();
    renderPage(<CanonicalSceneDetail requestedSceneId={sceneId} />, `/scene/${sceneId}/edit`);
    await screen.findByRole('heading', { name: 'Edit scene' });
    await user.clear(screen.getByLabelText('Title'));
    await user.type(screen.getByLabelText('Title'), 'Unfinished draft');
    await user.click(screen.getByRole('tab', { name: 'Artwork' }));
    await user.click(screen.getByRole('button', { name: 'Cancel', exact: true }));
    const confirmation = await screen.findByRole('dialog', { name: 'Discard unsaved changes?' });
    await user.click(within(confirmation).getByRole('button', { name: 'Keep editing' }));
    await user.click(screen.getByRole('tab', { name: 'Details' }));
    expect(screen.getByLabelText('Title')).toHaveValue('Unfinished draft');
    await user.click(screen.getByRole('button', { name: 'Back to scene' }));
    await user.click(await screen.findByRole('button', { name: 'Discard changes' }));
    expect(await screen.findByRole('heading', { name: 'VR feature' })).toBeVisible();
    expect(screen.queryByLabelText('Title')).not.toBeInTheDocument();
  });

  it('saves from another section, retains the draft on failure, and can retry without a discard prompt', async () => {
    let saved = { ...scene };
    let shouldFail = true;
    const writes: unknown[] = [];
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const path = requestPath(input);
      if (path === `/api/v1/scenes/${sceneId}`) {
        if ((input instanceof Request ? input.method : init?.method) === 'PATCH') {
          const body =
            input instanceof Request ? await input.clone().json() : JSON.parse(String(init?.body));
          writes.push(body);
          if (shouldFail)
            return Response.json(
              { error: { message: 'Could not save. Try again.' } },
              { status: 503 }
            );
          saved = { ...saved, ...body };
        }
        return Response.json(saved);
      }
      if (path.includes('/relationships/')) return Response.json({ items: [] });
      return new Response(null, { status: 404 });
    });
    renderPage(<CanonicalSceneDetail requestedSceneId={sceneId} />, `/scene/${sceneId}/edit`);
    await screen.findByRole('heading', { name: 'Edit scene' });
    fireEvent.change(screen.getByLabelText('Title'), { target: { value: 'Saved manual title' } });
    fireEvent.click(screen.getByRole('tab', { name: 'Generate' }));
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
    expect(await screen.findByText('Could not save. Try again.')).toBeVisible();
    expect(screen.getByLabelText('Title')).toHaveValue('Saved manual title');
    shouldFail = false;
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
    await waitFor(() =>
      expect(screen.getByRole('heading', { name: 'Saved manual title' })).toBeVisible()
    );
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(writes).toEqual([{ title: 'Saved manual title' }, { title: 'Saved manual title' }]);
  });

  it('browses canonical scene identities without GraphQL', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) return librariesPage(mainLibrary);
      if (url.startsWith(`/api/v1/libraries/${libraryId}/scenes?`)) {
        return Response.json({
          items: [
            sceneSummary({
              performers: [{ id: tagId, name: 'Canonical performer' }],
              studios: [{ id: 'studio-1', name: 'Velvet Studio' }],
              tags: [{ id: 'tag-vr', name: 'Virtual Reality' }],
              durationMs: 60000,
              width: 3840,
              height: 2160,
              isVr: true,
              artworkState: 'ready',
              artworkUrl: `/api/v1/libraries/${libraryId}/generated-assets/asset-1/content`,
            }),
          ],
          total: 1,
          nextCursor: null,
        });
      }
      return notFound();
    });

    renderPage(<CanonicalScenes />, '/scenes?q=VR');

    expect(await screen.findByRole('link', { name: 'VR feature' })).toHaveAttribute(
      'href',
      `/scene/${sceneId}`
    );
    await waitFor(() =>
      expect(screen.getByRole('img', { name: 'VR feature cover' })).toHaveAttribute(
        'src',
        `/api/v1/libraries/${libraryId}/generated-assets/asset-1/content`
      )
    );
    expect(screen.getByText('1 scene')).toBeInTheDocument();
    expect(screen.getByText('Velvet Studio')).toBeInTheDocument();
    expect(screen.getByText('Canonical performer')).toBeInTheDocument();
    expect(screen.getByText('01:00')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Filters' })).toBeInTheDocument();
    expect(fetchMock.mock.calls.map(([input]) => requestPath(input)).join('\n')).not.toContain(
      '/api/graphql'
    );
  });

  const mockUnorganizedScenes = () =>
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) return librariesPage(mainLibrary);
      if (url.startsWith(`/api/v1/libraries/${libraryId}/scenes?`)) {
        return Response.json({
          items: [sceneSummary({ title: 'Needs metadata', organized: false })],
          total: 1,
          nextCursor: null,
        });
      }
      return notFound();
    });

  it('lets administrators filter unorganized scenes and marks them in the grid', async () => {
    const fetchMock = mockUnorganizedScenes();

    renderPage(<CanonicalScenes />, '/scenes?organization=unorganized');

    fireEvent.click(await screen.findByRole('button', { name: 'Filters' }));
    await screen.findByRole('dialog', { name: 'Filters' });
    expect(screen.getByLabelText('Provider match')).toHaveValue('unorganized');
    expect(screen.getByRole('option', { name: 'Unmatched' })).toHaveProperty('selected', true);
    expect(await screen.findByRole('img', { name: 'Unmatched' })).toBeInTheDocument();
    await waitFor(() =>
      expect(fetchMock.mock.calls.map(([input]) => requestPath(input)).join('\n')).toContain(
        'organization=unorganized'
      )
    );
  });

  it('does not expose organization controls or status to ordinary users', async () => {
    sessionUser = { id: 'viewer', roles: ['user'] };
    const fetchMock = mockUnorganizedScenes();

    renderPage(<CanonicalScenes />, '/scenes?organization=unorganized');

    fireEvent.click(await screen.findByRole('button', { name: 'Filters' }));
    await screen.findByRole('dialog', { name: 'Filters' });
    expect(screen.queryByLabelText('Provider match')).not.toBeInTheDocument();
    expect(screen.queryByRole('img', { name: 'Unmatched' })).not.toBeInTheDocument();
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    expect(fetchMock.mock.calls.map(([input]) => requestPath(input)).join('\n')).not.toContain(
      'organization='
    );
  });

  // `/scenes` and `/scene/$id` load through the Velvet SDK; appRouterPreload.test.ts and
  // appRouterLoaders.test.tsx check they never read Stash GraphQL.
  it('does not attach legacy Stash preloaders to canonical routes', () => {
    expect(appRouter.routesByPath['/performers'].options.loader).toBeUndefined();
    expect(appRouter.routesByPath['/performer/$id'].options.loader).toBeUndefined();
    expect(appRouter.routesByPath['/studios'].options.loader).toBeUndefined();
    expect(appRouter.routesByPath['/studio/$id'].options.loader).toBeUndefined();
    expect(appRouter.routesByPath['/tags'].options.loader).toBeUndefined();
  });

  it('browses canonical performers without GraphQL', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) {
        return librariesPage({ ...mainLibrary, ...timestamps });
      }
      if (
        url.startsWith(`/api/v1/libraries/${libraryId}/entity-directory?`) &&
        url.includes('kind=performer')
      ) {
        return Response.json({
          items: [entityRecord({ description: 'Imported identity' })],
          total: 1,
          nextCursor: null,
        });
      }
      return new Response(null, { status: 404 });
    });

    renderPage(<CanonicalEntities kind="performer" />, '/performers');

    expect(await screen.findByRole('link', { name: 'Canonical performer' })).toHaveAttribute(
      'href',
      `/performer/${tagId}`
    );
    expect(screen.getByText('1 performer')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Filters' })).toBeInTheDocument();
    expect(fetchMock.mock.calls.map(([input]) => requestPath(input)).join('\n')).not.toContain(
      '/api/graphql'
    );
  });

  it('makes a studio tile one link and fits the logo inside the frame', async () => {
    const studioId = '00000000-0000-4000-8000-000000000044';
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) {
        return librariesPage({ ...mainLibrary, ...timestamps });
      }
      if (url.startsWith(`/api/v1/libraries/${libraryId}/entity-directory?`)) {
        return Response.json({
          items: [
            entityRecord({
              id: studioId,
              kind: 'studio',
              name: '+33',
              sceneCount: 3,
              artworkState: 'ready',
              artworkUrl: '/media/studio-logo.png',
            }),
            entityRecord({
              id: '00000000-0000-4000-8000-000000000045',
              kind: 'studio',
              name: 'Dark lettering',
              sceneCount: 2,
              artworkState: 'ready',
              artworkUrl: '/media/dark-logo.png',
              artworkTone: 'dark',
            }),
            entityRecord({
              id: '00000000-0000-4000-8000-000000000046',
              kind: 'studio',
              name: 'Light lettering',
              sceneCount: 2,
              artworkState: 'ready',
              artworkUrl: '/media/light-logo.png',
              artworkTone: 'light',
            }),
            entityRecord({
              id: '00000000-0000-4000-8000-000000000047',
              kind: 'studio',
              name: 'Two tone',
              sceneCount: 2,
              artworkState: 'ready',
              artworkUrl: '/media/mixed-logo.png',
              artworkTone: 'mixed',
            }),
          ],
          total: 4,
        });
      }
      return new Response(null, { status: 404 });
    });

    renderPage(<CanonicalEntities kind="studio" />, '/studios');

    const link = await screen.findByRole('link', { name: '+33' });
    expect(link).toHaveAttribute('href', `/studio/${studioId}`);
    expect(within(link).getByRole('presentation')).toHaveClass('object-contain');
    expect(within(link).getByText('3 scenes')).toBeInTheDocument();
    // Only a dark transparent logo sits on the light plate.
    const dark = within(screen.getByRole('link', { name: 'Dark lettering' })).getByRole(
      'presentation'
    );
    expect(dark).toHaveAttribute('data-logo-backdrop', 'dark');
    expect(dark).toHaveClass('bg-pearl-200/90', 'rounded-md', 'object-contain');
    for (const name of ['+33', 'Light lettering', 'Two tone']) {
      const logo = within(screen.getByRole('link', { name })).getByRole('presentation');
      expect(logo).not.toHaveAttribute('data-logo-backdrop');
      expect(logo.className).not.toContain('bg-pearl');
    }
  });

  it.each([
    { mobile: false, hasScenes: true, hasGalleries: true, birthDate: '1990-02-03' },
    { mobile: true, hasScenes: true, hasGalleries: true, birthDate: '1990-02-03' },
    { mobile: true, hasScenes: false, hasGalleries: false, birthDate: '2005' },
  ])(
    'browses an aliased performer ($mobile mobile, $hasScenes scenes)',
    async ({ mobile, hasScenes, hasGalleries, birthDate }) => {
      vi.stubGlobal(
        'matchMedia',
        vi.fn((query: string) => ({
          matches:
            query === '(hover: hover) and (pointer: fine)' ||
            (mobile && query === '(max-width: 767px)'),
          media: query,
          addEventListener() {},
          removeEventListener() {},
        }))
      );
      vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue();
      vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {});
      vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {});
      // A date-only birth date must not shift a day west of UTC.
      const previousTimeZone = process.env.TZ;
      process.env.TZ = 'America/Los_Angeles';
      onTestFinished(() => {
        process.env.TZ = previousTimeZone;
      });
      const performerScene = sceneSummary({
        performers: [
          { id: tagId, name: 'Canonical performer' },
          { id: 'co-star', name: 'Shared star' },
        ],
        studios: [
          { id: 'studio-1', name: 'Velvet Studio' },
          { id: 'studio-2', name: 'Partner Studio' },
        ],
        tags: [{ id: 'tag-vr', name: 'Virtual Reality' }],
        durationMs: 60000,
        width: 3840,
        height: 2160,
        isVr: true,
        artworkState: 'ready',
        artworkUrl: `/api/v1/libraries/${libraryId}/generated-assets/scene-cover/content`,
        previewState: 'ready',
        previewUrl: `/api/v1/libraries/${libraryId}/generated-assets/scene-preview/content`,
      });
      let recommendationFailure = true;
      const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
        const url = requestPath(input);
        if (url.startsWith('/api/v1/libraries?')) {
          return librariesPage({ ...mainLibrary, ...timestamps });
        }
        if (url.startsWith(`/api/v1/libraries/${libraryId}/entities/resolve?`)) {
          return Response.json({ entityId: tagId });
        }
        if (
          url === `/api/v1/libraries/${libraryId}/entities/${tagId}?includeScenes=false` ||
          url === `/api/v1/entities/${tagId}?includeScenes=false`
        ) {
          return Response.json({
            entity: entityRecord({ description: 'Imported identity' }),
            parent: null,
            children: [],
            scenes: hasScenes ? [{ id: sceneId, title: 'VR feature' }] : [],
            markers: [],
            childCount: 0,
            sceneCount: hasScenes ? 1 : 0,
            markerCount: 0,
            externalAliasCount: 2,
            metadataClaimCount: 6,
            externalAliases: [
              { namespace: 'stash', externalId: '42' },
              { namespace: 'plugin-tmdb:person', externalId: '123' },
            ],
            metadataClaims: [
              stashClaim('claim-1', 'birth_date', birthDate),
              stashClaim('claim-2', 'country', 'US'),
              stashClaim('claim-3', 'height_cm', 170),
              stashClaim('claim-4', 'tattoos', [{ location: 'arm', description: 'flower' }]),
              stashClaim('claim-5', 'disambiguation', 'Not the performer with the same stage name'),
              stashClaim('claim-6', 'urls', [{ url: 'https://example.test/performer' }]),
            ],
          });
        }
        if (url === `/api/v1/libraries/${libraryId}/galleries?limit=100&entityId=${tagId}`) {
          if (!hasGalleries) return Response.json({ items: [], total: 0, nextCursor: null });
          return Response.json({
            items: [
              {
                id: 'gallery-1',
                name: 'StashDB portrait set',
                identityNamespace: 'stashdb:gallery',
                itemCount: 8,
                coverImageId: 'image-1',
                artwork: { status: 'missing', url: '' },
                items: [
                  {
                    image: {
                      id: 'image-1',
                      assets: {
                        thumbnail: { status: 'ready', url: '/api/gallery-preview' },
                        original: { status: 'ready', url: '/api/gallery-original' },
                      },
                    },
                  },
                ],
              },
            ],
            total: 1,
            nextCursor: null,
          });
        }
        if (
          url.startsWith(`/api/v1/libraries/${libraryId}/scenes?`) &&
          url.includes(`performerId=${tagId}`)
        ) {
          if (!hasScenes) return Response.json({ items: [], total: 0, nextCursor: null });
          return Response.json({
            items: [performerScene],
            total: 1,
            targets: [],
            nextCursor: null,
          });
        }
        if (url.startsWith(`/api/v1/libraries/${libraryId}/entities/${tagId}/recommendations?`)) {
          if (recommendationFailure)
            return Response.json({ error: { message: 'Unavailable' } }, { status: 503 });
          // Core ranks and drops the performer's own scenes; Web renders its order.
          const item = (scene: typeof performerScene, code: string, entity: object) => ({
            scene,
            score: 0.5,
            reasons: [{ code, entities: [entity] }],
            sources: ['related'],
          });
          return Response.json({
            items: hasScenes
              ? [
                  item(
                    {
                      ...performerScene,
                      id: 'best-match',
                      title: 'Co-star discovery',
                      performers: [{ id: 'co-star', name: 'Shared star' }],
                      studios: [],
                    },
                    'shared_performers',
                    { id: 'co-star', name: 'Shared star' }
                  ),
                  item(
                    {
                      ...performerScene,
                      id: 'studio-match',
                      title: 'Studio discovery',
                      performers: [],
                      studios: [{ id: 'studio-2', name: 'Partner Studio' }],
                      tags: [],
                    },
                    'shared_studios',
                    { id: 'studio-2', name: 'Partner Studio' }
                  ),
                ]
              : [],
            nextCursor: null,
            revision: 'revision-1',
            algorithmVersion: 'catalog-v1',
            diagnostics: {
              sourceFailures: 0,
              candidates: hasScenes ? 2 : 0,
              sourceCounts: {},
              selected: hasScenes ? 2 : 0,
              distinctStudios: 1,
              distinctPerformers: 1,
              fallback: false,
              durationMs: 1,
            },
          });
        }
        return new Response(null, { status: 404 });
      });

      renderPage(<CanonicalEntityDetail kind="performer" />, '/performer/42');

      expect(
        await screen.findByRole('heading', { name: 'Canonical performer' })
      ).toBeInTheDocument();
      {
        if (hasScenes) {
          expect(await screen.findByRole('link', { name: 'VR feature' })).toBeVisible();
          const scenesTab = screen.getByRole('tab', { name: 'Scenes' });
          expect(scenesTab).toHaveAttribute('aria-selected', 'true');
          // The tab carries the count and names the panel; the panel's heading is not shown
          // a second time, though screen readers still reach it.
          expect(scenesTab).toHaveTextContent(/^Scenes\d+$/);
          const scenesPanel = screen.getByRole('tabpanel', { name: 'Scenes' });
          expect(
            within(scenesPanel).getByRole('heading', { name: /^Scenes \(\d+\)$/ })
          ).toHaveClass('sr-only');
          expect(screen.getByRole('tab', { name: 'Galleries' })).toHaveTextContent(
            /^Galleries\d+$/
          );
          expect(screen.queryByRole('heading', { name: 'Details' })).not.toBeInTheDocument();
          expect(
            fetchMock.mock.calls
              .map(([input]) => requestPath(input))
              .filter((path) => path.includes('/scenes?'))
              .every((path) => path.includes(`performerId=${tagId}`))
          ).toBe(true);
          fireEvent.click(screen.getByRole('button', { name: 'About this performer' }));
        } else {
          await waitFor(() =>
            expect(screen.getByRole('button', { name: 'About this performer' })).toHaveAttribute(
              'aria-expanded',
              'true'
            )
          );
          // With no galleries the performer has no Galleries tab, as a studio has none: a
          // provider's portraits are its artwork, never a gallery.
          expect(screen.queryByRole('tab', { name: 'Galleries' })).not.toBeInTheDocument();
        }
        if (hasScenes) expect(screen.getByRole('link', { name: 'VR feature' })).toBeVisible();
      }
      expect(screen.getByRole('heading', { name: 'Details' })).toBeInTheDocument();
      if (birthDate === '2005') expect(screen.getByText('2005')).toBeVisible();
      else expect(screen.getByText(/February 3, 1990 · age \d+/)).toBeInTheDocument();
      expect(screen.getByText('170 cm')).toBeInTheDocument();
      expect(screen.getByText('arm — flower')).toBeInTheDocument();
      expect(screen.getByText('Not the performer with the same stage name')).toBeInTheDocument();
      expect(screen.getByRole('link', { name: 'TMDB' })).toHaveAttribute(
        'href',
        'https://www.themoviedb.org/person/123'
      );
      expect(screen.getByRole('link', { name: 'example.test' })).toHaveAttribute(
        'href',
        'https://example.test/performer'
      );
      if (hasGalleries) {
        fireEvent.keyDown(screen.getByRole('tab', { name: 'Scenes' }), { key: 'End' });
        expect(screen.getByRole('tab', { name: 'Recommended' })).toHaveFocus();
        const recommended = await screen.findByRole('tabpanel', { name: 'Recommended' });
        expect(await within(recommended).findByRole('alert')).toHaveTextContent(
          'Recommendations could not be loaded.'
        );
        recommendationFailure = false;
        fireEvent.click(within(recommended).getByRole('button', { name: 'Try again' }));
        expect(
          await within(recommended).findByRole('link', { name: 'Co-star discovery' })
        ).toHaveAttribute('href', '/scene/best-match');
        expect(
          within(within(recommended).getByRole('list'))
            .getAllByRole('heading')
            .map((heading) => heading.textContent)
        ).toEqual(['Co-star discovery', 'Studio discovery']);
        expect(
          within(recommended).queryByRole('link', { name: 'VR feature' })
        ).not.toBeInTheDocument();
        fireEvent.keyDown(screen.getByRole('tab', { name: 'Recommended' }), { key: 'ArrowLeft' });
        expect(screen.getByRole('tab', { name: 'Galleries' })).toHaveFocus();
        expect(
          await screen.findByRole('link', { name: 'Open StashDB portrait set' })
        ).toBeVisible();
        expect(screen.getByRole('heading', { name: 'Details' })).toBeVisible();
        fireEvent.keyDown(screen.getByRole('tab', { name: 'Galleries' }), { key: 'Home' });
        expect(screen.getByRole('tab', { name: 'Scenes' })).toHaveFocus();
      }
      if (!hasScenes) {
        recommendationFailure = false;
        fireEvent.click(screen.getByRole('tab', { name: 'Recommended' }));
        expect(
          await screen.findByText('No related recommendations are available yet.')
        ).toBeVisible();
        fireEvent.click(screen.getByRole('tab', { name: 'Scenes' }));
        expect(await screen.findByText('No related scenes are available.')).toBeVisible();
        return;
      }
      expect(await screen.findByRole('link', { name: 'VR feature' })).toHaveAttribute(
        'href',
        `/scene/${sceneId}`
      );
      expect(screen.getByText('VR')).toBeInTheDocument();
      fireEvent.click(screen.getByRole('tab', { name: 'Galleries' }));
      expect(
        await screen.findByRole('link', { name: 'Open StashDB portrait set' })
      ).toHaveAttribute(
        'href',
        `/galleries?gallery=gallery-1&library=${libraryId}&performer=${tagId}&source=all`
      );
      expect(screen.getByText('8 images')).toBeInTheDocument();
      fireEvent.click(screen.getByRole('tab', { name: 'Scenes' }));
      await waitFor(() =>
        expect(screen.getByRole('img', { name: 'VR feature cover' })).toHaveAttribute(
          'src',
          `/api/v1/libraries/${libraryId}/generated-assets/scene-cover/content`
        )
      );
      const sceneCard = screen.getByRole('link', { name: 'VR feature' }).closest('article');
      expect(sceneCard?.querySelector('video')).toBeNull();
      fireEvent.pointerEnter(sceneCard!, { pointerType: 'mouse' });
      await waitFor(() =>
        expect(sceneCard?.querySelector('video')).toHaveAttribute(
          'src',
          `/api/v1/libraries/${libraryId}/generated-assets/scene-preview/content`
        )
      );
      expect(screen.getByText('Velvet Studio')).toBeInTheDocument();
      fireEvent.click(screen.getByRole('button', { name: /edit performer/i }));
      expect(appRouter.routesByPath['/performer/$id/edit']).toBeDefined();
      expect(screen.queryByRole('dialog', { name: /edit performer/i })).not.toBeInTheDocument();
      expect(fetchMock.mock.calls.map(([input]) => requestPath(input)).join('\n')).not.toContain(
        '/api/graphql'
      );
    }
  );

  it('edits performer details on a dedicated page while keeping matching and artwork separate', async () => {
    const edits: Record<string, unknown> = {};
    const attempts: string[] = [];
    let failCountry = true;
    let savedName = 'Canonical performer';
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const path = requestPath(input);
      if (path.startsWith('/api/v1/libraries?')) {
        return librariesPage({ ...mainLibrary, ...timestamps });
      }
      const overridePrefix = `/api/v1/libraries/${libraryId}/entities/${tagId}/metadata/override/`;
      if (path.startsWith(overridePrefix)) {
        const field = path.slice(overridePrefix.length);
        attempts.push(field);
        if (field === 'country' && failCountry)
          return Response.json({ error: { message: 'Unavailable' } }, { status: 503 });
        const body = JSON.parse(input instanceof Request ? await input.text() : String(init?.body));
        edits[field] = body.value;
        return Response.json({
          entityId: tagId,
          field,
          value: body.value,
          source: 'user_override',
          providerKey: 'manual',
          providerVersion: 'manual-v1',
          authority: 100,
          confidence: 1,
          observedAt: scene.createdAt,
        });
      }
      if (path.split('?')[0] === `/api/v1/libraries/${libraryId}/entities/${tagId}`) {
        if ((init?.method ?? (input instanceof Request ? input.method : 'GET')) === 'PATCH') {
          savedName = 'Updated performer';
          return Response.json(
            entityRecord({ name: 'Updated performer', description: 'Imported identity' })
          );
        }
        return Response.json({
          entity: entityRecord({ name: savedName, description: 'Imported identity' }),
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
          metadataClaims: Object.entries(edits).map(([field, value]) => ({
            id: field,
            field,
            value,
            provider: 'manual',
            providerVersion: 'manual-v1',
            evidence: {},
            confidence: 1,
            authority: 100,
            observedAt: scene.createdAt,
          })),
        });
      }
      if (path.includes('/metadata/providers')) return Response.json({ items: [] });
      if (path.includes('/portraits')) return Response.json({ items: [] });
      // The performer has no splits; the editor says when they cannot be loaded.
      if (path.endsWith('/splits')) return Response.json({ items: [] });
      return new Response(null, { status: 404 });
    });
    renderPage(<CanonicalPerformerEdit />, `/performer/${tagId}/edit?library=${libraryId}`);

    expect(await screen.findByRole('heading', { name: 'Edit performer' })).toBeVisible();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Details' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByRole('textbox', { name: 'Name' })).toHaveValue('Canonical performer');
    expect(screen.getByRole('tab', { name: 'Metadata' })).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Artwork' })).toBeInTheDocument();
    fireEvent.change(screen.getByRole('textbox', { name: 'Name' }), {
      target: { value: 'Updated performer' },
    });
    fireEvent.change(screen.getByRole('textbox', { name: 'Aliases' }), {
      target: { value: 'Alternate name\nSecond name' },
    });
    fireEvent.change(screen.getByRole('textbox', { name: 'Born' }), { target: { value: '2005' } });
    fireEvent.change(screen.getByRole('textbox', { name: 'Country' }), { target: { value: 'cz' } });
    fireEvent.change(screen.getByRole('spinbutton', { name: 'Height (cm)' }), {
      target: { value: '170' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be saved');
    expect(edits).toEqual({
      aliases: ['Alternate name', 'Second name'],
      birth_date: '2005',
      height_cm: 170,
    });
    expect(screen.getByRole('textbox', { name: 'Country' })).toHaveValue('cz');
    failCountry = false;
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
    expect(await screen.findByText('Changes saved.')).toBeVisible();
    expect(edits.country).toBe('CZ');
    expect(attempts.filter((field) => field !== 'country')).toEqual([
      'aliases',
      'birth_date',
      'height_cm',
    ]);
    expect(attempts.filter((field) => field === 'country')).toHaveLength(2);
    fireEvent.change(screen.getByRole('textbox', { name: 'Born' }), { target: { value: '' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(edits.birth_date).toBeNull());
    expect(await screen.findByText('Changes saved.')).toBeVisible();
    expect(
      fetchMock.mock.calls.some(
        ([input, init]) =>
          requestPath(input) === `/api/v1/libraries/${libraryId}/entities/${tagId}` &&
          (init?.method ?? (input instanceof Request ? input.method : 'GET')) === 'PATCH'
      )
    ).toBe(true);
  });

  it.each([
    ['studio', ''],
    ['performer', ''],
    ['studio', `?library=${libraryId}`],
    ['performer', `?library=${libraryId}`],
  ] as const)(
    'opens a shareable %s profile in its owning library (search=%s)',
    async (kind, search) => {
      const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
        const path = requestPath(input);
        if (path.startsWith('/api/v1/libraries?'))
          return Response.json({
            items: [
              { id: libraryId, name: 'First library' },
              { id: otherLibraryId, name: 'Owning library' },
            ],
            nextCursor: null,
          });
        if (path === `/api/v1/entities/${tagId}?includeScenes=false`)
          return Response.json({
            entity: entityRecord({
              libraryId: otherLibraryId,
              kind,
              name: 'Shared profile',
              sceneCount: 0,
              artworkState: 'missing',
              artworkUrl: '',
            }),
            parent: null,
            children: [],
            scenes: [],
            markers: [],
            childCount: 0,
            sceneCount: 0,
            markerCount: 0,
            externalAliases: [],
            metadataClaims: [],
          });
        if (
          path.startsWith(`/api/v1/libraries/${otherLibraryId}/scenes?`) ||
          path.startsWith(`/api/v1/libraries/${otherLibraryId}/galleries?`)
        )
          return Response.json({ items: [], total: 0, nextCursor: null });
        return new Response(null, { status: 404 });
      });
      renderPage(
        <>
          <CanonicalEntityDetail kind={kind} />
          <LocationProbe />
        </>,
        `/${kind}/${tagId}${search}`
      );
      expect(await screen.findByRole('heading', { name: 'Shared profile' })).toBeVisible();
      await waitFor(() => expect(currentSearch().has('library')).toBe(false));
      expect(
        screen.getByRole('link', {
          name: kind === 'studio' ? 'Back to studios' : 'Back to performers',
        })
      ).toHaveAttribute(
        'href',
        `/${kind === 'studio' ? 'studios' : 'performers'}?library=${otherLibraryId}`
      );
      const requested = fetchMock.mock.calls.map(([input]) => requestPath(input));
      expect(
        requested.some((path) => path.startsWith(`/api/v1/libraries/${otherLibraryId}/scenes?`))
      ).toBe(true);
      expect(
        requested.some(
          (path) =>
            path.startsWith(`/api/v1/libraries/${libraryId}/entities/`) ||
            path.startsWith(`/api/v1/libraries/${libraryId}/scenes?`)
        )
      ).toBe(false);
    }
  );

  it.each([false, true])('offers studio maintenance and navigation (mobile=%s)', async (mobile) => {
    vi.stubGlobal(
      'matchMedia',
      vi.fn((query: string) => ({
        matches: mobile && query === '(max-width: 767px)',
        media: query,
        addEventListener() {},
        removeEventListener() {},
      }))
    );
    onTestFinished(() => vi.unstubAllGlobals());
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) {
        return librariesPage({ ...mainLibrary, ...timestamps });
      }
      if (
        url ===
        `/api/v1/libraries/${libraryId}/entities/00000000-0000-4000-8000-000000000008?includeScenes=false`
      ) {
        return Response.json({
          entity: {
            id: '00000000-0000-4000-8000-000000000008',
            kind: 'studio',
            name: 'Parent network',
          },
          children: [
            { id: tagId, name: 'Canonical studio' },
            {
              id: '00000000-0000-4000-8000-000000000009',
              name: 'Sibling studio',
              sceneCount: 4,
              artworkState: 'missing',
            },
          ],
        });
      }
      if (
        url === `/api/v1/libraries/${libraryId}/entities/${tagId}?includeScenes=false` ||
        url === `/api/v1/entities/${tagId}?includeScenes=false`
      ) {
        return Response.json({
          entity: entityRecord({
            kind: 'studio',
            name: 'Canonical studio',
            description: 'A studio description.',
            sceneCount: mobile ? 0 : 1,
            artworkState: 'ready',
            artworkUrl: `/api/v1/libraries/${libraryId}/generated-assets/studio-cover/content`,
            artworkTone: 'dark',
            parentId: '00000000-0000-4000-8000-000000000008',
          }),
          parent: {
            id: '00000000-0000-4000-8000-000000000008',
            libraryId,
            kind: 'studio',
            name: 'Parent network',
          },
          children: [
            entityRecord({
              id: '00000000-0000-4000-8000-000000000004',
              kind: 'studio',
              name: 'Related studio',
              sceneCount: 7,
              artworkState: 'ready',
              artworkUrl: `/api/v1/libraries/${libraryId}/generated-assets/related-studio/content`,
              artworkTone: 'light',
              parentId: tagId,
            }),
          ],
          scenes: [],
          markers: [],
          childCount: 1,
          sceneCount: mobile ? 0 : 1,
          markerCount: 0,
          externalAliasCount: 1,
          metadataClaimCount: 1,
          externalAliases: [],
          metadataClaims: [stashClaim('studio-url-claim', 'urls', ['https://example.test/studio'])],
        });
      }
      if (
        url.startsWith(`/api/v1/libraries/${libraryId}/scenes?`) &&
        url.includes(`studioId=${tagId}`)
      ) {
        return Response.json({
          items: [],
          total: mobile || url.includes('contentType=film') ? 0 : 1,
          targets: [],
          nextCursor: null,
        });
      }
      if (url === `/api/v1/libraries/${libraryId}/galleries?limit=100&entityId=${tagId}`) {
        return Response.json({
          items: mobile
            ? [
                {
                  id: 'studio-gallery',
                  name: 'Studio album',
                  identityNamespace: 'manual',
                  itemCount: 3,
                  coverImageId: null,
                  artwork: { status: 'missing', url: '' },
                  items: [],
                },
              ]
            : [],
          total: mobile ? 1 : 0,
          nextCursor: null,
        });
      }
      if (url === `/api/v1/libraries/${libraryId}/studios/${tagId}/metadata/refreshes`) {
        return Response.json({ queued: 2 });
      }
      return new Response(null, { status: 404 });
    });

    const adminView = renderPage(
      <CanonicalEntityDetail kind="studio" />,
      `/studio/${tagId}?library=${libraryId}`
    );
    expect(await screen.findByRole('heading', { name: 'Canonical studio' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /edit studio/i })).toBeInTheDocument();
    // The header's dark logo sits on the light plate.
    expect(screen.getByRole('img', { name: 'Canonical studio cover' })).toHaveAttribute(
      'data-logo-backdrop',
      'dark'
    );
    expect(screen.getByRole('link', { name: 'Parent network' })).toBeVisible();
    const tabs = screen.getByRole('tablist', { name: 'Studio sections' });
    const scenesTab = within(tabs).getByRole('tab', { name: 'Scenes' });
    const studiosTab = within(tabs).getByRole('tab', { name: 'Sub-Studios' });
    await waitFor(() =>
      expect(mobile ? studiosTab : scenesTab).toHaveAttribute('aria-selected', 'true')
    );
    expect(screen.getByRole('tabpanel', { name: mobile ? 'Sub-Studios' : 'Scenes' })).toBeVisible();
    expect(screen.queryByRole('heading', { name: 'Related Studios' })).not.toBeInTheDocument();
    // Studio tabs carry counts like a performer's.
    await waitFor(() => expect(scenesTab).toHaveTextContent(`Scenes${mobile ? 0 : 1}`));
    expect(studiosTab).toHaveTextContent('Sub-Studios1');
    await userEvent.click(studiosTab);
    const studiosPanel = screen.getByRole('tabpanel', { name: 'Sub-Studios' });
    expect(studiosPanel).toBeVisible();
    // Its heading is not shown twice under its tab.
    expect(within(studiosPanel).getByRole('heading', { name: 'Sub-Studios (1)' })).toHaveClass(
      'sr-only'
    );
    expect(screen.queryByRole('tabpanel', { name: 'Scenes' })).not.toBeInTheDocument();
    expect(
      screen.queryByRole('link', { name: 'Sibling studio, 4 Scenes' })
    ).not.toBeInTheDocument();
    expect(screen.queryByText('Other studios under Parent network')).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Related studio, 7 Scenes' })).toHaveAttribute(
      'href',
      expect.stringContaining('/studio/00000000-0000-4000-8000-000000000004')
    );
    // A light child logo is shown as it is.
    expect(
      within(screen.getByRole('link', { name: 'Related studio, 7 Scenes' })).getByRole(
        'presentation'
      )
    ).not.toHaveAttribute('data-logo-backdrop');
    studiosTab.focus();
    await userEvent.keyboard('{ArrowLeft}');
    if (mobile) {
      expect(within(tabs).getByRole('tab', { name: 'Galleries' })).toHaveFocus();
      expect(await screen.findByRole('link', { name: 'Open Studio album' })).toHaveAttribute(
        'href',
        `/galleries?gallery=studio-gallery&library=${libraryId}`
      );
    } else {
      await waitFor(() =>
        expect(within(tabs).queryByRole('tab', { name: 'Galleries' })).not.toBeInTheDocument()
      );
      expect(scenesTab).toHaveFocus();
    }
    await userEvent.click(scenesTab);
    expect(screen.getByRole('tabpanel', { name: 'Scenes' })).toBeVisible();
    expect(screen.getByRole('link', { name: 'Parent network' })).toBeVisible();
    if (mobile) {
      expect(screen.queryByText('A studio description.')).not.toBeVisible();
      await userEvent.click(screen.getByRole('button', { name: 'Actions' }));
      await userEvent.click(screen.getByRole('menuitem', { name: 'Force refresh metadata' }));
      expect(await screen.findByText(notice)).toHaveTextContent('Queued 2 metadata refreshes');
      expect(screen.getByText(notice)).toBeVisible();
      expect(screen.queryByRole('tab', { name: 'Recommended' })).not.toBeInTheDocument();
      fireEvent.click(screen.getByRole('button', { name: 'About this studio' }));
      expect(await screen.findByRole('region', { name: 'About this studio' })).toBeVisible();
      expect(screen.getByText('A studio description.')).toBeVisible();
    }
    expect(screen.getByRole('link', { name: 'example.test' })).toHaveAttribute(
      'href',
      'https://example.test/studio'
    );
    adminView.unmount();

    sessionUser = { id: 'viewer', roles: ['user'] };
    renderPage(<CanonicalEntityDetail kind="studio" />, `/studio/${tagId}?library=${libraryId}`);
    expect(await screen.findByRole('heading', { name: 'Canonical studio' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /edit studio/i })).not.toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalled();
  });

  it('opens a studio without galleries on its scenes and reports forced fingerprints', async () => {
    vi.stubGlobal(
      'matchMedia',
      vi.fn((query: string) => ({
        matches: false,
        media: query,
        addEventListener() {},
        removeEventListener() {},
      }))
    );
    onTestFinished(() => vi.unstubAllGlobals());
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) {
        return librariesPage({ ...mainLibrary, ...timestamps });
      }
      if (
        url === `/api/v1/libraries/${libraryId}/entities/${tagId}?includeScenes=false` ||
        url === `/api/v1/entities/${tagId}?includeScenes=false`
      ) {
        return Response.json({
          entity: entityRecord({ kind: 'studio', name: 'Logo studio', sceneCount: 36 }),
          parent: null,
          children: [],
          scenes: [],
          markers: [],
          childCount: 0,
          sceneCount: 36,
          markerCount: 0,
          externalAliasCount: 0,
          metadataClaimCount: 0,
          externalAliases: [],
          metadataClaims: [],
        });
      }
      if (
        url.startsWith(`/api/v1/libraries/${libraryId}/scenes?`) &&
        url.includes(`studioId=${tagId}`)
      ) {
        return Response.json({
          items: [],
          total: url.includes('contentType=film') ? 0 : 36,
          targets: [],
          nextCursor: null,
        });
      }
      // A provider's studio logos are the studio's artwork, not galleries.
      if (url === `/api/v1/libraries/${libraryId}/galleries?limit=100&entityId=${tagId}`) {
        return Response.json({ items: [], total: 0, nextCursor: null });
      }
      if (url === `/api/v1/libraries/${libraryId}/studios/${tagId}/fingerprints`) {
        return Response.json(
          { studioId: tagId, targetCount: 35, queued: 0, promoted: 35, failed: 1, damaged: 1 },
          { status: 202 }
        );
      }
      return new Response(null, { status: 404 });
    });

    renderPage(
      <CanonicalEntityDetail kind="studio" />,
      `/studio/${tagId}?library=${libraryId}&tab=galleries`
    );
    expect(await screen.findByRole('heading', { name: 'Logo studio' })).toBeInTheDocument();
    // With only its scenes left, the studio needs no tab bar; the scenes section
    // is named by its own heading, count included.
    await waitFor(() =>
      expect(screen.queryByRole('tablist', { name: 'Studio sections' })).not.toBeInTheDocument()
    );
    expect(screen.queryByRole('tab', { name: 'Galleries' })).not.toBeInTheDocument();
    expect(await screen.findByRole('region', { name: 'Scenes (36)' })).toBeVisible();

    await userEvent.click(screen.getByRole('button', { name: 'Actions' }));
    await userEvent.click(screen.getByRole('menuitem', { name: 'Force missing fingerprints' }));
    expect(await screen.findByText(notice)).toHaveTextContent(
      "35 already queued — moved to the front. 1 can't be fingerprinted (damaged file)."
    );
  });

  // A performer page offers the studio's forced refresh and fingerprints to the
  // people who can use them, with messages that say what happened.
  it('refreshes a performer and forces their missing fingerprints from the actions menu', async () => {
    vi.stubGlobal(
      'matchMedia',
      vi.fn((query: string) => ({
        matches: false,
        media: query,
        addEventListener() {},
        removeEventListener() {},
      }))
    );
    onTestFinished(() => vi.unstubAllGlobals());
    let refreshes = 0;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) {
        return librariesPage({ ...mainLibrary, ...timestamps });
      }
      if (
        url === `/api/v1/libraries/${libraryId}/entities/${tagId}?includeScenes=false` ||
        url === `/api/v1/entities/${tagId}?includeScenes=false`
      ) {
        return Response.json({
          entity: entityRecord({
            kind: 'performer',
            name: 'Fingerprinted performer',
            sceneCount: 12,
          }),
          parent: null,
          children: [],
          scenes: [],
          markers: [],
          childCount: 0,
          sceneCount: 12,
          markerCount: 0,
          externalAliasCount: 0,
          metadataClaimCount: 0,
          externalAliases: [],
          metadataClaims: [],
        });
      }
      if (url.startsWith(`/api/v1/libraries/${libraryId}/scenes?`)) {
        if (url.includes('contentType=film'))
          return Response.json({
            items: [sceneSummary({ contentType: 'film', title: 'Profile feature' })],
            total: 1,
            targets: [],
            nextCursor: null,
          });
        return Response.json({ items: [], total: 12, targets: [], nextCursor: null });
      }
      if (url.startsWith(`/api/v1/libraries/${libraryId}/galleries?`)) {
        return Response.json({ items: [], total: 0, nextCursor: null });
      }
      if (url === `/api/v1/libraries/${libraryId}/performers/${tagId}/metadata/refreshes`) {
        refreshes += 1;
        return Response.json(
          {
            performerId: tagId,
            providerCount: 2,
            entityCount: 13,
            queued: refreshes === 1 ? 26 : 0,
          },
          { status: 202 }
        );
      }
      if (url === `/api/v1/libraries/${libraryId}/performers/${tagId}/fingerprints`) {
        return Response.json(
          {
            performerId: tagId,
            targetCount: 3,
            queued: 1,
            promoted: 2,
            running: 1,
            damaged: 1,
            failed: 1,
          },
          { status: 202 }
        );
      }
      return new Response(null, { status: 404 });
    });

    const adminView = renderPage(
      <CanonicalEntityDetail kind="performer" />,
      `/performer/${tagId}?library=${libraryId}`
    );
    expect(
      await screen.findByRole('heading', { name: 'Fingerprinted performer' })
    ).toBeInTheDocument();
    const films = await screen.findByRole('tab', { name: 'Films' });
    await waitFor(() => expect(films).toHaveTextContent('Films1'));
    expect(screen.getByRole('tab', { name: 'Scenes' })).toHaveTextContent('Scenes12');
    expect(screen.getByRole('tab', { name: 'Recommended' })).toBeVisible();
    expect(screen.queryByText('Profile feature')).not.toBeInTheDocument();
    await userEvent.click(films);
    expect(await screen.findByRole('tabpanel', { name: 'Films' })).toBeVisible();
    expect((await screen.findByText('Profile feature')).closest('a')).toHaveAttribute(
      'href',
      '/film/' + sceneId
    );
    await userEvent.click(screen.getByRole('tab', { name: 'Scenes' }));
    expect(screen.queryByText('Profile feature')).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Actions' }));
    await userEvent.click(screen.getByRole('menuitem', { name: 'Refresh metadata' }));
    expect(await screen.findByText(notice)).toHaveTextContent(
      'Queued 26 metadata refreshes for this performer and their scenes.'
    );
    await userEvent.click(screen.getByRole('button', { name: 'Actions' }));
    await userEvent.click(screen.getByRole('menuitem', { name: 'Refresh metadata' }));
    await waitFor(() =>
      expect(screen.getByText(notice)).toHaveTextContent(
        "This performer's metadata refresh is already queued."
      )
    );
    await userEvent.click(screen.getByRole('button', { name: 'Actions' }));
    await userEvent.click(screen.getByRole('menuitem', { name: 'Force missing fingerprints' }));
    await waitFor(() =>
      expect(screen.getByText(notice)).toHaveTextContent(
        "Queued 1 fingerprint job. 2 already queued — moved to the front. 1 already running. 1 can't be fingerprinted (damaged file)."
      )
    );
    adminView.unmount();

    sessionUser = { id: 'viewer', roles: ['user'] };
    renderPage(
      <CanonicalEntityDetail kind="performer" />,
      `/performer/${tagId}?library=${libraryId}`
    );
    expect(
      await screen.findByRole('heading', { name: 'Fingerprinted performer' })
    ).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Actions' })).not.toBeInTheDocument();
  });

  it('does not silently reinterpret legacy Stash filters', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) return librariesPage(mainLibrary);
      return notFound();
    });

    renderPage(<CanonicalScenes />, '/scenes?performers=legacy-performer');

    expect(await screen.findByRole('alert')).toHaveTextContent(/cannot be applied/i);
    expect(fetchMock.mock.calls.map(([input]) => requestPath(input)).join('\n')).not.toContain(
      '/scenes?'
    );
  });

  describe('scene filters in the URL', () => {
    const mockFilteredScenes = () =>
      vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
        const url = requestPath(input);
        if (url.startsWith('/api/v1/libraries?')) {
          return librariesPage(mainLibrary, { id: otherLibraryId, name: 'Second library' });
        }
        const match = /^\/api\/v1\/libraries\/([^/]+)\/scenes\?/.exec(url);
        if (match) {
          return Response.json({
            items: [
              sceneSummary({
                libraryId: match[1],
                title: 'Filtered scene',
                performers: [{ id: performerId, name: 'Ada Performer' }],
                tags: [{ id: tagId, name: 'Feature tag' }],
                durationMs: 60000,
                width: 1920,
                height: 1080,
                interactive: true,
              }),
            ],
            total: 1,
            nextCursor: null,
          });
        }
        return notFound();
      });

    const sceneRequests = (fetchMock: ReturnType<typeof mockFilteredScenes>) =>
      fetchMock.mock.calls
        .map(([input]) => requestPath(input))
        .filter((url) => url.includes('/scenes?'));

    const filteredEntry = `/scenes?performers=${performerId}&tags=${tagId}&library=${otherLibraryId}&dir=ASC&interactive=true`;

    it('uses the shared Clips preference in place without duplicating the video selector', async () => {
      const fetchMock = mockFilteredScenes();
      renderPage(
        <>
          <VideoTypeDropdown />
          <CanonicalScenes />
          <LocationProbe />
        </>,
        filteredEntry
      );
      await screen.findByRole('link', { name: 'Filtered scene' });
      expect(screen.queryByRole('radio', { name: 'Verticals' })).toBeNull();
      fireEvent.click(screen.getByRole('button', { name: 'Video type: All' }));
      fireEvent.click(screen.getByRole('option', { name: 'Verticals' }));
      await waitFor(() =>
        expect(sceneRequests(fetchMock).at(-1)).toContain('orientation=portrait')
      );
      expect(currentSearch().has('orientation')).toBe(false);
      expect(currentSearch().get('library')).toBe(otherLibraryId);
      fireEvent.click(screen.getByRole('button', { name: 'Video type: Verticals' }));
      fireEvent.click(screen.getByRole('option', { name: 'VR' }));
      await waitFor(() => expect(sceneRequests(fetchMock).at(-1)).toContain('video=vr'));
      expect(sceneRequests(fetchMock).at(-1)).not.toContain('orientation=');
      expect(currentSearch().get('performers')).toBe(performerId);
    });

    it('keeps URL filters and the library when the filter form is submitted', async () => {
      const fetchMock = mockFilteredScenes();
      renderPage(
        <>
          <CanonicalScenes />
          <LocationProbe />
        </>,
        filteredEntry
      );

      expect(await screen.findByRole('link', { name: 'Filtered scene' })).toBeInTheDocument();
      expect(screen.getByRole('combobox', { name: 'Library' })).toHaveValue(otherLibraryId);
      fireEvent.click(screen.getByRole('button', { name: 'Filters' }));
      await screen.findByRole('dialog', { name: 'Filters' });
      fireEvent.change(screen.getByLabelText('Search'), { target: { value: 'feature' } });
      fireEvent.click(screen.getByRole('button', { name: 'Apply filters' }));

      await waitFor(() => expect(currentSearch().get('q')).toBe('feature'));
      const search = currentSearch();
      expect(search.get('performers')).toBe(performerId);
      expect(search.get('tags')).toBe(tagId);
      expect(search.get('library')).toBe(otherLibraryId);
      expect(search.get('dir')).toBe('ASC');
      expect(search.get('interactive')).toBe('true');
      await waitFor(() => {
        const last = sceneRequests(fetchMock).at(-1) ?? '';
        expect(last).toContain(`/api/v1/libraries/${otherLibraryId}/scenes?`);
        expect(last).toContain('q=feature');
        expect(last).toContain(`performerId=${performerId}`);
        expect(last).toContain(`tagId=${tagId}`);
      });
    });

    it('shows active URL filters as chips and removes only the chosen one', async () => {
      const fetchMock = mockFilteredScenes();
      renderPage(
        <>
          <CanonicalScenes />
          <LocationProbe />
        </>,
        filteredEntry
      );

      const removeTag = await screen.findByRole('button', {
        name: 'Remove filter: Tag Feature tag',
      });
      expect(
        screen.getByRole('button', { name: 'Remove filter: Performer Ada Performer' })
      ).toBeInTheDocument();
      expect(
        screen.getByRole('button', { name: 'Remove filter: Interactive only' })
      ).toBeInTheDocument();
      expect(
        screen.getByRole('button', { name: 'Remove filter: Ascending order' })
      ).toBeInTheDocument();

      fireEvent.click(removeTag);

      await waitFor(() => expect(currentSearch().has('tags')).toBe(false));
      const search = currentSearch();
      expect(search.get('performers')).toBe(performerId);
      expect(search.get('library')).toBe(otherLibraryId);
      expect(search.get('interactive')).toBe('true');
      expect(search.get('dir')).toBe('ASC');
      await waitFor(() => {
        const last = sceneRequests(fetchMock).at(-1) ?? '';
        expect(last).toContain(`/api/v1/libraries/${otherLibraryId}/scenes?`);
        expect(last).toContain(`performerId=${performerId}`);
        expect(last).not.toContain('tagId=');
      });
    });

    it('labels filters by type and id when the entity name is not loaded', async () => {
      mockFilteredScenes();
      const unknownStudio = '00000000-0000-4000-8000-000000000006';
      renderPage(<CanonicalScenes />, `/scenes?studios=${unknownStudio}`);

      expect(
        await screen.findByRole('button', { name: `Remove filter: Studio ${unknownStudio}` })
      ).toBeInTheDocument();
    });

    it('puts the selected library in the URL', async () => {
      const fetchMock = mockFilteredScenes();
      renderPage(
        <>
          <CanonicalScenes />
          <LocationProbe />
        </>,
        '/scenes'
      );

      const select = await screen.findByRole('combobox', { name: 'Library' });
      expect(select).toHaveValue(libraryId);
      expect(currentSearch().has('library')).toBe(false);
      fireEvent.change(select, { target: { value: otherLibraryId } });

      await waitFor(() => expect(currentSearch().get('library')).toBe(otherLibraryId));
      expect(screen.getByRole('combobox', { name: 'Library' })).toHaveValue(otherLibraryId);
      await waitFor(() =>
        expect(sceneRequests(fetchMock).at(-1)).toContain(
          `/api/v1/libraries/${otherLibraryId}/scenes?`
        )
      );
    });

    it('lets administrators filter scenes that are not fingerprinted and keeps URL filters', async () => {
      const fetchMock = mockFilteredScenes();
      renderPage(
        <>
          <CanonicalScenes />
          <LocationProbe />
        </>,
        filteredEntry
      );

      fireEvent.click(await screen.findByRole('button', { name: 'Filters' }));
      await screen.findByRole('dialog', { name: 'Filters' });
      fireEvent.change(screen.getByLabelText('Fingerprint'), { target: { value: 'missing' } });
      fireEvent.change(screen.getByLabelText('Provider match'), {
        target: { value: 'unorganized' },
      });
      fireEvent.click(screen.getByRole('button', { name: 'Apply filters' }));

      await waitFor(() => expect(currentSearch().get('fingerprint')).toBe('missing'));
      const search = currentSearch();
      expect(search.get('organization')).toBe('unorganized');
      expect(search.get('performers')).toBe(performerId);
      expect(search.get('library')).toBe(otherLibraryId);
      await waitFor(() => {
        const last = sceneRequests(fetchMock).at(-1) ?? '';
        expect(last).toContain('fingerprint=missing');
        expect(last).toContain('organization=unorganized');
        expect(last).toContain(`performerId=${performerId}`);
      });

      expect(screen.queryByRole('dialog', { name: 'Filters' })).toBeNull();
      const trigger = screen.getByRole('button', { name: 'Filters' });
      expect(trigger).toHaveFocus();
      fireEvent.click(trigger);
      expect(screen.getByLabelText('Fingerprint')).toHaveValue('missing');
      fireEvent.change(screen.getByLabelText('Fingerprint'), { target: { value: '' } });
      fireEvent.click(screen.getByRole('button', { name: 'Apply filters' }));
      await waitFor(() => expect(currentSearch().has('fingerprint')).toBe(false));
      expect(currentSearch().get('organization')).toBe('unorganized');
    });

    it.each([false, true])(
      'forces only selected loaded scenes in their library and retains failed requests for retry (failure=%s)',
      async (failFirst) => {
        const fetchMock = mockFilteredScenes();
        const browseFetch = fetchMock.getMockImplementation()!;
        const requested: string[] = [];
        let releaseFirst!: () => void;
        const firstResponse = new Promise<void>((resolve) => {
          releaseFirst = resolve;
        });
        fetchMock.mockImplementation(async (input, init) => {
          const path = requestPath(input);
          if (path.endsWith('/fingerprint')) {
            expect(input instanceof Request ? input.method : init?.method).toBe('POST');
            requested.push(path);
            if (requested.length === 1) await firstResponse;
            if (failFirst && path.includes(sceneId)) {
              return Response.json(
                { error: { code: 'fingerprint_source_unavailable', message: 'Unavailable' } },
                { status: 409 }
              );
            }
            return Response.json(
              { job: { id: `job-${requested.length}`, status: 'queued' } },
              { status: 202 }
            );
          }
          // The next page stays unloaded: the grid asks for it, as these few scenes fit on screen.
          if (path.includes('cursor=unloaded-page')) return new Promise<Response>(() => {});
          const response = await browseFetch(input, init);
          if (path.includes('/scenes?')) {
            const page = await response.json();
            return Response.json({
              ...page,
              items: [
                page.items[0],
                { ...page.items[0], id: tagId, title: 'Second scene' },
                { ...page.items[0], id: performerId, title: 'Unselected scene' },
              ],
              total: 100,
              nextCursor: 'unloaded-page',
            });
          }
          return response;
        });
        renderPage(<CanonicalScenes />, `/scenes?library=${otherLibraryId}&fingerprint=missing`);

        fireEvent.click(await screen.findByRole('button', { name: 'Select' }));
        const force = await screen.findByRole('button', { name: 'Force fingerprint' });
        expect(force).toBeDisabled();
        fireEvent.click(screen.getByRole('checkbox', { name: 'Select loaded scenes' }));
        fireEvent.click(screen.getByRole('checkbox', { name: 'Select Unselected scene' }));
        expect(screen.getByText('2 selected')).toBeInTheDocument();
        fireEvent.click(force);
        await waitFor(() => expect(requested.length).toBe(1));
        expect(screen.getByRole('button', { name: 'Queuing…' })).toBeDisabled();
        releaseFirst();

        await screen.findByText(
          failFirst ? '1 fingerprint request accepted.' : '2 fingerprint requests accepted.'
        );
        expect(requested).toEqual([
          `/api/v1/libraries/${otherLibraryId}/metadata/scenes/${sceneId}/fingerprint`,
          `/api/v1/libraries/${otherLibraryId}/metadata/scenes/${tagId}/fingerprint`,
        ]);
        expect(screen.getByRole('checkbox', { name: 'Select Filtered scene' })).toHaveProperty(
          'checked',
          failFirst
        );
        expect(screen.getByRole('checkbox', { name: 'Select Second scene' })).not.toBeChecked();
        // Submitting pages nothing of its own: the only paged reads are the grid's next page.
        expect(
          sceneRequests(fetchMock)
            .filter((path) => path.includes('cursor='))
            .every((path) => path.includes('cursor=unloaded-page'))
        ).toBe(true);
        if (failFirst)
          expect(screen.getByRole('alert')).toHaveTextContent(
            '1 request could not be queued. Retry the selected scenes.'
          );

        fireEvent.change(screen.getByRole('combobox', { name: 'Library' }), {
          target: { value: libraryId },
        });
        await waitFor(() =>
          expect(sceneRequests(fetchMock).at(-1)).toContain(`/libraries/${libraryId}/scenes?`)
        );
        expect(screen.queryByRole('button', { name: 'Force fingerprint' })).not.toBeInTheDocument();
        expect(screen.queryByText(/fingerprint requests? accepted/)).not.toBeInTheDocument();
      }
    );

    it.each([false, true])(
      'queues selected-scene metadata in background and safely retries partial provider failures (failure=%s)',
      async (failFirst) => {
        const fetchMock = mockFilteredScenes();
        const browseFetch = fetchMock.getMockImplementation()!;
        const stashId = '00000000-0000-4000-8000-000000000011';
        const timestampId = '00000000-0000-4000-8000-000000000012';
        const providers = [
          { id: stashId, key: 'stashdb', enabled: true, outboundEnabled: true },
          { id: timestampId, key: 'timestamp_trade', enabled: true, outboundEnabled: true },
          { id: 'babe', key: 'babepedia', enabled: true, outboundEnabled: true },
          {
            id: 'boob',
            key: 'custom',
            pluginId: 'app.velvetproject.metadata.boobpedia',
            enabled: true,
            outboundEnabled: true,
          },
          { id: 'disabled', key: 'theporndb', enabled: false, outboundEnabled: true },
          { id: 'offline', key: 'custom', enabled: true, outboundEnabled: false },
        ];
        const runs: Array<{
          path: string;
          body: { entityId: string; idempotencyKey: string; background: boolean };
        }> = [];
        let releaseFirst!: () => void;
        const firstResponse = new Promise<void>((resolve) => {
          releaseFirst = resolve;
        });
        let failing = failFirst;
        fetchMock.mockImplementation(async (input, init) => {
          const path = requestPath(input);
          if (path === `/api/v1/libraries/${otherLibraryId}/metadata/providers`)
            return Response.json({ items: providers });
          if (path.includes('/jobs/job-'))
            return Response.json({ status: 'succeeded', result: { outcome: 'matched' } });
          if (path.endsWith('/runs')) {
            const body = await (input instanceof Request
              ? input.clone().json()
              : Promise.resolve(JSON.parse(String(init?.body))));
            expect(input instanceof Request ? input.method : init?.method).toBe('POST');
            runs.push({ path, body });
            if (runs.length === 1) await firstResponse;
            if (failing && body.entityId === sceneId && path.includes(stashId))
              return Response.json({ error: { code: 'provider_unavailable' } }, { status: 503 });
            return Response.json({ id: `job-${runs.length}`, status: 'queued' }, { status: 202 });
          }
          // The next page stays unloaded: the grid asks for it, as these few scenes fit on screen.
          if (path.includes('cursor=unloaded-page')) return new Promise<Response>(() => {});
          const response = await browseFetch(input, init);
          if (path.includes('/scenes?')) {
            const page = await response.json();
            return Response.json({
              ...page,
              items: [
                page.items[0],
                { ...page.items[0], id: tagId, title: 'Second scene' },
                { ...page.items[0], id: performerId, title: 'Unselected scene' },
              ],
              total: 100,
              nextCursor: 'unloaded-page',
            });
          }
          return response;
        });
        renderPage(<CanonicalScenes />, `/scenes?library=${otherLibraryId}&fingerprint=missing`);
        fireEvent.click(await screen.findByRole('button', { name: 'Select' }));
        const refresh = await screen.findByRole('button', { name: 'Refresh metadata' });
        expect(refresh).toBeDisabled();
        expect(runs).toHaveLength(0);
        fireEvent.click(screen.getByRole('checkbox', { name: 'Select loaded scenes' }));
        fireEvent.click(screen.getByRole('checkbox', { name: 'Select Unselected scene' }));
        fireEvent.click(refresh);
        await waitFor(() => expect(runs).toHaveLength(1));
        expect(screen.getByRole('button', { name: 'Force fingerprint' })).toBeDisabled();
        expect(screen.getByRole('checkbox', { name: 'Select loaded scenes' })).toBeDisabled();
        releaseFirst();
        await screen.findByText(`${failFirst ? 3 : 4} metadata provider requests accepted.`);
        expect(runs.map(({ path, body }) => [path, body.entityId])).toEqual(
          [sceneId, tagId].flatMap((id) =>
            [stashId, timestampId].map((providerId) => [
              `/api/v1/libraries/${otherLibraryId}/metadata/providers/${providerId}/runs`,
              id,
            ])
          )
        );
        expect(runs.every(({ body }) => body.background && body.idempotencyKey.length <= 128)).toBe(
          true
        );
        expect(screen.getByRole('checkbox', { name: 'Select Filtered scene' })).toHaveProperty(
          'checked',
          failFirst
        );
        expect(screen.getByRole('checkbox', { name: 'Select Second scene' })).not.toBeChecked();
        // Submitting pages nothing of its own: the only paged reads are the grid's next page.
        expect(
          sceneRequests(fetchMock)
            .filter((path) => path.includes('cursor='))
            .every((path) => path.includes('cursor=unloaded-page'))
        ).toBe(true);
        if (failFirst) {
          expect(screen.getByRole('alert')).toHaveTextContent(
            'Some metadata providers could not be queued. Retry the selected scenes.'
          );
          failing = false;
          fireEvent.click(screen.getByRole('button', { name: 'Refresh metadata' }));
          await screen.findByText('2 metadata provider requests accepted.');
          expect(runs.slice(4).map((run) => run.body.idempotencyKey)).toEqual(
            runs.slice(0, 2).map((run) => run.body.idempotencyKey)
          );
          expect(screen.getByRole('checkbox', { name: 'Select Filtered scene' })).not.toBeChecked();
        }
      }
    );

    it.each(['empty', 'unavailable'])(
      'offers metadata refresh outside the fingerprint filter and retains selection when providers are %s',
      async (state) => {
        const fetchMock = mockFilteredScenes();
        const browseFetch = fetchMock.getMockImplementation()!;
        fetchMock.mockImplementation(async (input, init) =>
          requestPath(input).endsWith('/metadata/providers')
            ? Response.json(
                state === 'empty' ? { items: [] } : { error: { code: 'unavailable' } },
                { status: state === 'empty' ? 200 : 503 }
              )
            : browseFetch(input, init)
        );
        renderPage(<CanonicalScenes />, '/scenes?q=filtered');
        fireEvent.click(await screen.findByRole('button', { name: 'Select' }));
        const refresh = await screen.findByRole('button', { name: 'Refresh metadata' });
        fireEvent.click(screen.getByRole('checkbox', { name: 'Select Filtered scene' }));
        fireEvent.click(refresh);
        expect(await screen.findByRole('alert')).toHaveTextContent(
          state === 'empty'
            ? 'No scene metadata providers are enabled.'
            : 'Requests could not be queued. Try again.'
        );
        expect(screen.getByRole('checkbox', { name: 'Select Filtered scene' })).toBeChecked();
        expect(screen.getByRole('button', { name: 'Refresh metadata' })).toBeEnabled();
        expect(fetchMock.mock.calls.some(([input]) => requestPath(input).endsWith('/runs'))).toBe(
          false
        );
      }
    );

    it('does not offer or send the fingerprint filter for ordinary users', async () => {
      sessionUser = { id: 'viewer', roles: ['user'] };
      const fetchMock = mockFilteredScenes();
      renderPage(<CanonicalScenes />, '/scenes?fingerprint=missing');

      fireEvent.click(await screen.findByRole('button', { name: 'Filters' }));
      await screen.findByRole('dialog', { name: 'Filters' });
      expect(screen.queryByLabelText('Fingerprint')).not.toBeInTheDocument();
      expect(screen.queryByRole('button', { name: 'Force fingerprint' })).not.toBeInTheDocument();
      expect(screen.queryByRole('button', { name: 'Refresh metadata' })).not.toBeInTheDocument();
      expect(
        screen.queryByRole('checkbox', { name: 'Select loaded scenes' })
      ).not.toBeInTheDocument();
      await waitFor(() => expect(sceneRequests(fetchMock).length).toBeGreaterThan(0));
      expect(sceneRequests(fetchMock).join('\n')).not.toContain('fingerprint=');
    });
  });

  describe('performer and studio provider-match filter', () => {
    const entityId = '00000000-0000-4000-8000-000000000045';
    const mockEntities = () =>
      vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
        const url = requestPath(input);
        if (url.startsWith('/api/v1/libraries?')) return librariesPage(mainLibrary);
        const kind = /kind=(performer|studio)/.exec(url)?.[1] ?? 'performer';
        const item = entityRecord({
          id: entityId,
          kind,
          name: url.includes('organization=unorganized')
            ? 'Lab needs a match'
            : 'Lab directory entry',
          sceneCount: 2,
          artworkState: 'missing',
          artworkUrl: '',
        });
        if (url.startsWith(`/api/v1/libraries/${libraryId}/entity-directory?`)) {
          return Response.json({ items: [item], total: 1 });
        }
        if (url.startsWith(`/api/v1/libraries/${libraryId}/entities?`)) {
          return Response.json({ items: [item], targets: [], total: 1, nextCursor: null });
        }
        return new Response(null, { status: 404 });
      });
    beforeEach(() => {
      // The directory read is cached per library and kind across renders.
    });
    const requests = (fetchMock: ReturnType<typeof mockEntities>) =>
      fetchMock.mock.calls.map(([input]) => requestPath(input));

    it('reads unmatched performers from the server when an administrator filters', async () => {
      const fetchMock = mockEntities();
      renderPage(<CanonicalEntities kind="performer" />, '/performers?organization=unorganized');

      expect(await screen.findByRole('link', { name: 'Lab needs a match' })).toBeInTheDocument();
      fireEvent.click(screen.getByRole('button', { name: 'Filters' }));
      await screen.findByRole('dialog', { name: 'Filters' });
      expect(screen.getByLabelText('Provider match')).toHaveValue('unorganized');
      const entityRequest =
        requests(fetchMock).find(
          (url) => url.includes('/entity-directory?') && url.includes('organization=unorganized')
        ) ?? '';
      expect(entityRequest).toContain('kind=performer');
      expect(entityRequest).toContain('organization=unorganized');
    });

    it('applies the studio filter from the form and clears it again', async () => {
      const fetchMock = mockEntities();
      renderPage(
        <>
          <CanonicalEntities kind="studio" />
          <LocationProbe />
        </>,
        '/studios?q=lab'
      );

      expect(await screen.findByRole('link', { name: 'Lab directory entry' })).toBeInTheDocument();
      fireEvent.click(screen.getByRole('button', { name: 'Filters' }));
      await screen.findByRole('dialog', { name: 'Filters' });
      fireEvent.change(screen.getByLabelText('Provider match'), {
        target: { value: 'unorganized' },
      });
      fireEvent.click(screen.getByRole('button', { name: 'Apply filters' }));

      await waitFor(() => expect(currentSearch().get('organization')).toBe('unorganized'));
      expect(currentSearch().get('q')).toBe('lab');
      expect(await screen.findByRole('link', { name: 'Lab needs a match' })).toBeInTheDocument();
      const entityRequest =
        requests(fetchMock).find(
          (url) => url.includes('/entity-directory?') && url.includes('organization=unorganized')
        ) ?? '';
      expect(entityRequest).toContain('kind=studio');
      expect(entityRequest).toContain('organization=unorganized');

      expect(screen.queryByRole('dialog', { name: 'Filters' })).toBeNull();
      const trigger = screen.getByRole('button', { name: 'Filters' });
      expect(trigger).toHaveFocus();
      fireEvent.click(trigger);
      expect(screen.getByLabelText('Provider match')).toHaveValue('unorganized');
      fireEvent.change(screen.getByLabelText('Provider match'), { target: { value: '' } });
      fireEvent.click(screen.getByRole('button', { name: 'Apply filters' }));
      await waitFor(() => expect(currentSearch().has('organization')).toBe(false));
      expect(await screen.findByRole('link', { name: 'Lab directory entry' })).toBeInTheDocument();
    });

    it('ignores the filter for ordinary users and never sends it', async () => {
      sessionUser = { id: 'viewer', roles: ['user'] };
      const fetchMock = mockEntities();
      renderPage(<CanonicalEntities kind="studio" />, '/studios?organization=unorganized');

      expect(await screen.findByRole('link', { name: 'Lab directory entry' })).toBeInTheDocument();
      fireEvent.click(screen.getByRole('button', { name: 'Filters' }));
      await screen.findByRole('dialog', { name: 'Filters' });
      expect(screen.queryByLabelText('Provider match')).not.toBeInTheDocument();
      expect(requests(fetchMock).join('\n')).not.toContain('organization=');
      expect(requests(fetchMock).some((url) => url.includes('/entities?'))).toBe(false);
    });

    it('does not offer the filter on the tag directory', async () => {
      mockEntities();
      renderPage(<CanonicalEntities kind="tag" />, '/tags?organization=unorganized');

      fireEvent.click(await screen.findByRole('button', { name: 'Filters' }));
      await screen.findByRole('dialog', { name: 'Filters' });
      expect(screen.queryByLabelText('Provider match')).not.toBeInTheDocument();
      expect(screen.queryByLabelText('Library')).not.toBeInTheDocument();
    });
  });

  it('resolves a Stash alias, distinguishes VR playback choices, and saves an audited edit', async () => {
    const requests: Array<{ url: string; method: string; body: string }> = [];
    let savedTitle = scene.title;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = requestPath(input);
      const method = input instanceof Request ? input.method : (init?.method ?? 'GET');
      const body = input instanceof Request ? await input.clone().text() : String(init?.body ?? '');
      requests.push({ url, method, body });
      if (url.startsWith('/api/v1/scenes/resolve?')) return Response.json({ sceneId });
      if (url === `/api/v1/scenes/${sceneId}` && method === 'PATCH') {
        savedTitle = 'Edited canonical title';
        return Response.json({ ...scene, title: 'Edited canonical title' });
      }
      if (url === `/api/v1/scenes/${sceneId}`)
        return Response.json({
          ...scene,
          title: savedTitle,
          artworkState: 'ready',
          artworkUrl: '/api/scene-cover',
        });
      if (url === `/api/v1/scenes/${sceneId}/files`)
        return Response.json({
          items: [
            {
              editionId: 'edition-1',
              presentationId: 'presentation-1',
              renditionId: 'rendition-1',
              locationId: 'location-1',
              sourceId: 'source-1',
              sourceName: 'Primary',
              relativePath: 'Umbra Films/The Dawnfarers/1080p.mp4',
              available: true,
              sizeBytes: 42,
            },
            {
              editionId: 'edition-1',
              presentationId: 'presentation-1',
              renditionId: 'rendition-1',
              locationId: 'location-2',
              sourceId: 'source-2',
              sourceName: 'Archive',
              relativePath: 'Umbra Films/The Dawnfarers/4K.mp4',
              available: false,
              sizeBytes: 84,
            },
          ],
        });
      if (url.includes('/relationships/') && method === 'PUT') {
        return new Response(null, { status: 204 });
      }
      if (url.split('?')[0].endsWith('/relationships/performer')) {
        return Response.json({
          items: [relation('performer-1', 'performer', 'Featured performer')],
        });
      }
      if (url.includes(`/api/v1/libraries/${libraryId}/entities?`)) {
        const kind = new URL(url, 'http://velvet.local').searchParams.get('kind');
        return Response.json({
          items:
            kind === 'performer'
              ? [entityRecord({ id: 'performer-1', name: 'Featured performer' })]
              : kind === 'tag'
                ? [entityRecord({ kind: 'tag', name: 'Canonical tag' })]
                : [],
          total: kind === 'studio' ? 0 : 1,
          nextCursor: null,
        });
      }
      if (url.includes('/relationships/')) return Response.json({ items: [] });
      return new Response(null, { status: 404 });
    });

    renderPage(<CanonicalSceneDetail requestedSceneId="42" />, '/scene/42');

    const title = await screen.findByRole('heading', { name: 'VR feature' });
    const playback = screen.getByRole('region', { name: 'Playback' });
    expect(playback.compareDocumentPosition(title) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // The back link sits above the player, as on the performer and studio pages.
    const back = screen.getByRole('link', { name: /back to scenes/i });
    expect(back.compareDocumentPosition(playback) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await waitFor(() =>
      expect(screen.getByRole('img', { name: 'VR feature cover' })).toHaveAttribute(
        'src',
        '/api/scene-cover'
      )
    );
    expect(screen.queryByText(/VR180/i)).not.toBeInTheDocument();
    expect(screen.queryByText('Primary — available')).not.toBeInTheDocument();
    // The Starring line and the performer card both name the performer.
    expect(screen.getAllByText('Featured performer')).toHaveLength(2);

    await userEvent.click(screen.getByRole('button', { name: 'More title actions' }));
    await userEvent.click(screen.getByRole('button', { name: /edit scene/i }));
    const editor = await screen.findByRole('article', { name: /edit scene/i });
    expect(editor).toBeInTheDocument();
    expect(within(editor).getByRole('tab', { name: 'Details' })).toHaveAttribute(
      'aria-selected',
      'true'
    );
    expect(within(editor).getByRole('heading', { name: 'General' })).toBeVisible();
    fireEvent.click(within(editor).getByRole('tab', { name: 'Metadata' }));
    expect(within(editor).getByRole('heading', { name: 'Metadata providers' })).toBeVisible();
    fireEvent.click(within(editor).getByRole('tab', { name: 'Info' }));
    expect(within(editor).getByRole('heading', { name: 'Matched files' })).toBeVisible();
    expect(within(editor).getAllByText(/VR180/i).length).toBeGreaterThan(0);
    expect(within(editor).getByText(/View in a 2D window/i)).toBeInTheDocument();
    expect(within(editor).getByText('VR 4K', { selector: 'p' })).toBeInTheDocument();
    expect(within(editor).getByRole('columnheader', { name: 'Path' })).toBeInTheDocument();
    expect(within(editor).getByText('Primary — available')).toBeInTheDocument();
    expect(within(editor).getByText('Archive — unavailable')).toBeInTheDocument();
    expect(await within(editor).findByText('Umbra Films/The Dawnfarers/1080p.mp4')).toBeVisible();
    expect(within(editor).getByText('Umbra Films/The Dawnfarers/4K.mp4')).toBeVisible();
    fireEvent.click(within(editor).getByRole('tab', { name: 'Details' }));
    expect(await screen.findByRole('button', { name: 'Remove Featured performer' })).toBeVisible();
    fireEvent.change(screen.getByLabelText(/^title$/i), {
      target: { value: 'Edited canonical title' },
    });
    fireEvent.focus(screen.getByRole('combobox', { name: 'Search Tags' }));
    await userEvent.click(await screen.findByRole('option', { name: 'Canonical tag' }));
    expect(screen.getByRole('button', { name: 'Remove Canonical tag' })).toBeVisible();
    fireEvent.click(screen.getByRole('button', { name: /save changes/i }));
    await waitFor(() =>
      expect(screen.getByRole('heading', { name: 'Edited canonical title' })).toBeInTheDocument()
    );
    await waitFor(() =>
      expect(requests).toContainEqual({
        url: `/api/v1/scenes/${sceneId}`,
        method: 'PATCH',
        body: JSON.stringify({ title: 'Edited canonical title' }),
      })
    );
    await waitFor(() =>
      expect(requests).toContainEqual({
        url: `/api/v1/scenes/${sceneId}/relationships/tag`,
        method: 'PUT',
        body: JSON.stringify({ ids: [tagId] }),
      })
    );
  });

  it('shows server-ranked related scenes with catalog explanations', async () => {
    const relatedPerformerSceneId = '00000000-0000-4000-8000-000000000021';
    const relatedStudioSceneId = '00000000-0000-4000-8000-000000000022';
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url === `/api/v1/scenes/${sceneId}`) return Response.json(scene);
      if (url.split('?')[0].endsWith('/relationships/performer')) {
        return Response.json({
          items: [relation('performer-1', 'performer', 'Featured performer')],
        });
      }
      if (url.split('?')[0].endsWith('/relationships/studio')) {
        return Response.json({ items: [relation('studio-1', 'studio', 'Velvet Studio')] });
      }
      if (url.includes('/relationships/')) return Response.json({ items: [] });
      if (url.startsWith(`/api/v1/libraries/${libraryId}/scenes/${sceneId}/recommendations?`)) {
        return Response.json({
          items: [
            {
              id: relatedPerformerSceneId,
              title: 'Another scene with Featured performer',
              code: 'shared_performers',
              name: 'Featured performer',
            },
            {
              id: relatedStudioSceneId,
              title: 'Another scene from Velvet Studio',
              code: 'shared_studios',
              name: 'Velvet Studio',
            },
          ].map((item) => ({
            scene: sceneSummary({
              id: item.id,
              title: item.title,
              durationMs: 90000,
              width: 1920,
              height: 1080,
              organized: true,
            }),
            score: 0.5,
            sources: ['related'],
            reasons: [{ code: item.code, entities: [{ id: item.id, name: item.name }] }],
          })),
          nextCursor: null,
          revision: 'fixture',
          algorithmVersion: 'catalog-v1',
          diagnostics: {},
        });
      }
      return new Response(null, { status: 404 });
    });

    renderPage(<CanonicalSceneDetail requestedSceneId={sceneId} />, `/scene/${sceneId}`);

    expect(await screen.findByRole('heading', { name: 'Related scenes' })).toBeInTheDocument();
    expect(
      screen.getByRole('link', { name: 'Another scene with Featured performer' })
    ).toHaveAttribute('href', expect.stringContaining(`/scene/${relatedPerformerSceneId}`));
    expect(screen.getByRole('link', { name: 'Another scene from Velvet Studio' })).toHaveAttribute(
      'href',
      expect.stringContaining(`/scene/${relatedStudioSceneId}`)
    );
    expect(screen.queryAllByRole('link', { name: /VR feature/ })).toHaveLength(0);
    fireEvent.click(
      screen.getByRole('button', { name: 'More actions for Another scene with Featured performer' })
    );
    fireEvent.click(await screen.findByRole('button', { name: 'Why this scene?' }));
    const explanation = await screen.findByRole('region', { name: 'Why this scene?' });
    expect(within(explanation).getByText('Shared with this scene')).toBeVisible();
  });

  it('groups the studio with site links and keeps the viewport-sized player', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url === `/api/v1/scenes/${sceneId}`) {
        return Response.json({
          ...scene,
          createdAt: '2026-09-10T00:00:00Z',
          releaseDate: '2016-02-23',
          description: 'A scene synopsis that belongs directly beneath the core metadata.',
          urls: [
            'https://www.ftvgirls.com/update/maisey-2373.html',
            'https://www.ftvgirls.com/update/maisey-2373.html',
            'https://www.indexxx.com/set/1148967/long-scene-title',
            'javascript:alert(1)',
          ],
        });
      }
      if (url.split('?')[0].endsWith('/relationships/performer')) {
        return Response.json({
          items: [relation('performer-1', 'performer', 'Featured performer')],
        });
      }
      if (url.split('?')[0].endsWith('/relationships/studio')) {
        return Response.json({ items: [relation('studio-1', 'studio', 'Velvet Studio')] });
      }
      if (url.split('?')[0].endsWith('/relationships/tag')) {
        return Response.json({ items: [relation(tagId, 'tag', 'Canonical tag')] });
      }
      if (url.includes('/relationships/')) return Response.json({ items: [] });
      if (url.startsWith(`/api/v1/libraries/${libraryId}/scenes?`)) {
        return Response.json({ items: [], total: 0, targets: [], nextCursor: null });
      }
      return new Response(null, { status: 404 });
    });

    renderPage(<CanonicalSceneDetail requestedSceneId={sceneId} />, `/scene/${sceneId}`);

    const siteLink = await screen.findByRole('link', { name: 'ftvgirls.com' });
    expect(siteLink).toHaveAttribute('href', 'https://www.ftvgirls.com/update/maisey-2373.html');
    expect(siteLink).toHaveAttribute('title', 'https://www.ftvgirls.com/update/maisey-2373.html');
    expect(screen.getAllByRole('link', { name: 'ftvgirls.com' })).toHaveLength(1);
    const favicon = siteLink.querySelector('img');
    expect(favicon).toHaveAttribute('src', '/site-icons/ftvgirls.jpg');
    expect(favicon).toHaveAttribute('alt', '');
    expect(siteLink).toHaveTextContent('ftvgirls.com');
    fireEvent.error(favicon!);
    expect(siteLink.querySelector('img')).toBeNull();
    expect(siteLink).toHaveTextContent('ftvgirls.com');
    expect(screen.getByRole('link', { name: 'indexxx.com' })).toHaveAttribute(
      'href',
      'https://www.indexxx.com/set/1148967/long-scene-title'
    );
    expect(screen.queryByText(/update\/maisey-2373/)).toBeNull();
    expect(screen.queryByRole('link', { name: /javascript/ })).toBeNull();

    const playerFrame = await screen.findByTestId('scene-detail-player-frame');
    expect(playerFrame).toHaveClass('mx-auto');
    expect(playerFrame.className).toContain('max-w-[calc(var(--inline-player-height)*16/9)]');

    const title = screen.getByRole('heading', { name: 'VR feature' });
    const studio = screen.getByRole('link', { name: /Velvet Studio/ });
    const starring = screen.getByText('Starring');
    const specs = screen.getByTestId('scene-spec-grid');
    const duration = within(specs).getByText('1:00');
    const date = within(specs).getByText('Feb 23, 2016');
    const synopsis = screen.getByText(
      'A scene synopsis that belongs directly beneath the core metadata.'
    );
    const tags = screen.getByRole('heading', { name: 'Tags' });
    const performers = screen.getByRole('heading', { name: 'Performers' });

    expect(studio.closest('dd')?.previousElementSibling).toHaveTextContent('Studio');
    expect(studio.closest('dl')).toContainElement(siteLink);
    const actions = screen.getByRole('group', { name: 'Title actions' });
    const inOrder = [title, starring, actions, synopsis, duration, date, tags, performers];
    for (let index = 1; index < inOrder.length; index += 1) {
      expect(
        inOrder[index - 1].compareDocumentPosition(inOrder[index]) &
          Node.DOCUMENT_POSITION_FOLLOWING
      ).toBeTruthy();
    }
  });

  it('does not present failed relationship reads as empty editable metadata', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url === `/api/v1/scenes/${sceneId}`) return Response.json(scene);
      if (url.split('?')[0].endsWith('/relationships/performer')) {
        return Response.json(
          { error: { message: 'Relationship service unavailable.' } },
          { status: 503 }
        );
      }
      if (url.includes('/relationships/')) return Response.json({ items: [] });
      return new Response(null, { status: 404 });
    });

    renderPage(<CanonicalSceneDetail requestedSceneId={sceneId} />, `/scene/${sceneId}`);

    expect(await screen.findByRole('alert')).toHaveTextContent(/could not load performers/i);
    await userEvent.click(screen.getByRole('button', { name: 'More title actions' }));
    await userEvent.click(screen.getByRole('button', { name: /edit scene/i }));
    expect(
      screen
        .getAllByRole('alert')
        .some((alert) => /editing is disabled/i.test(alert.textContent || ''))
    ).toBe(true);
    expect(screen.queryByRole('searchbox', { name: /search performers/i })).not.toBeInTheDocument();
  });

  it('renders the server cubemap projection as VR360', async () => {
    const cubemapScene = {
      ...scene,
      editions: scene.editions.map((edition) => ({
        ...edition,
        presentations: edition.presentations.map((presentation) => ({
          ...presentation,
          kind: 'vr',
          projection: 'cubemap_360',
        })),
      })),
    };
    mockSceneDetail(cubemapScene);

    renderPage(<CanonicalSceneDetail requestedSceneId={sceneId} />, `/scene/${sceneId}`);

    await screen.findByRole('heading', { name: 'VR feature' });
    await userEvent.click(screen.getByRole('button', { name: 'More title actions' }));
    await userEvent.click(screen.getByRole('button', { name: /edit scene/i }));
    await screen.findByRole('article', { name: /edit scene/i });
    fireEvent.click(screen.getByRole('tab', { name: 'Info' }));
    expect(
      within(screen.getByRole('article', { name: /edit scene/i })).getAllByText('VR360').length
    ).toBeGreaterThan(0);
  });

  it('renders rendition seek asset lifecycle and authorized ready links', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url === `/api/v1/scenes/${sceneId}`) return Response.json(scene);
      if (url.includes('/relationships/')) return Response.json({ items: [] });
      return new Response(null, { status: 404 });
    });

    renderPage(<CanonicalSceneDetail requestedSceneId={sceneId} />, `/scene/${sceneId}`);

    await screen.findByRole('heading', { name: 'VR feature' });
    await userEvent.click(screen.getByRole('button', { name: 'More title actions' }));
    await userEvent.click(screen.getByRole('button', { name: /edit scene/i }));
    const editor = await screen.findByRole('article', { name: /edit scene/i });
    fireEvent.click(within(editor).getByRole('tab', { name: 'Info' }));
    expect(within(editor).getAllByText('Seek assets').length).toBeGreaterThan(0);
    expect(within(editor).getAllByText(/MP4 \/ QuickTime/).length).toBeGreaterThan(0);
    expect(within(editor).getAllByText(/29\.97 fps/).length).toBeGreaterThan(0);
    expect(within(editor).getAllByText(/12 Mbps/).length).toBeGreaterThan(0);
    expect(within(editor).queryByText(/MOV,MP4,M4A/)).not.toBeInTheDocument();
    expect(within(editor).getByRole('link', { name: 'Preview video' })).toHaveAttribute(
      'href',
      '/api/v1/libraries/library/generated-assets/asset-preview/content'
    );
    expect(within(editor).getByText(/Seek sprite — Pending/)).toBeInTheDocument();
    expect(within(editor).getByText(/Perceptual fingerprint — Failed/)).toBeInTheDocument();
  });

  it('does not offer an original download without download authority', async () => {
    sessionUser = { id: 'viewer', roles: ['user'] };
    mockSceneDetail();

    renderPage(<CanonicalSceneDetail requestedSceneId={sceneId} />, `/scene/${sceneId}`);

    expect(await screen.findByRole('heading', { name: 'VR feature' })).toBeInTheDocument();
    const specs = screen.getByTestId('scene-spec-grid');
    expect(within(specs).getByText('4K')).toBeInTheDocument();
    expect(within(specs).getByText('3D (SBS)')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /download original/i })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /edit scene/i })).not.toBeInTheDocument();
  });

  it.each(['missing', 'ready'])(
    'updates the %s scene cover when artwork finishes after the metadata refresh',
    async (initialState) => {
      let artworkReads = 0;
      const oldUrl = initialState === 'ready' ? '/art/previous-scene.jpg' : '';
      vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
        const url = requestPath(input);
        if (url === `/api/v1/libraries/${libraryId}/artwork/scene/${sceneId}/cover`) {
          artworkReads += 1;
          const finished = artworkReads >= 3;
          return Response.json({
            assetId: finished ? 'new-cover' : initialState === 'ready' ? 'old-cover' : '',
            status: finished ? 'ready' : initialState,
            url: finished ? '/art/refreshed-scene.jpg' : oldUrl,
            candidates: [
              {
                assetId: 'new-cover',
                status: finished ? 'ready' : artworkReads === 1 ? 'pending' : 'running',
              },
            ],
          });
        }
        if (url === `/api/v1/scenes/${sceneId}`) {
          return Response.json({
            ...scene,
            artworkState: artworkReads < 3 ? initialState : 'ready',
            artworkUrl: artworkReads < 3 ? oldUrl : '/art/refreshed-scene.jpg',
          });
        }
        if (url.includes('/relationships/')) return Response.json({ items: [] });
        return new Response(null, { status: 404 });
      });
      // Fake timers step the one-second artwork poll instead of waiting for it in real time.
      vi.useFakeTimers({ shouldAdvanceTime: true });
      onTestFinished(() => {
        vi.useRealTimers();
      });
      renderPage(<CanonicalSceneDetail requestedSceneId={sceneId} />, `/scene/${sceneId}`);
      expect(await screen.findByRole('heading', { name: 'VR feature' })).toBeVisible();
      const cover = () => screen.queryByRole('img', { name: 'VR feature cover' });
      for (
        let poll = 0;
        poll < 3 && cover()?.getAttribute('src') !== '/art/refreshed-scene.jpg';
        poll++
      ) {
        await vi.advanceTimersByTimeAsync(1_000);
      }
      expect(cover()).toHaveAttribute('src', '/art/refreshed-scene.jpg');
      const settledReads = artworkReads;
      await vi.advanceTimersByTimeAsync(1_100);
      expect(artworkReads).toBe(settledReads);
    }
  );

  it('shows artwork it already knows and reads the resume position while the scene loads', async () => {
    appQueryClient.clear();
    onTestFinished(() => appQueryClient.clear());
    const requests: string[] = [];
    let answerScene!: () => void;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      requests.push(url);
      if (url === '/auth/user')
        return Response.json({
          authenticated: true,
          user: { id: 'admin', name: 'Admin', email: '' },
        });
      if (url === '/api/v1/system/info') return Response.json({ userData: { available: true } });
      if (url === `/api/v1/scenes/${sceneId}`) {
        await new Promise<void>((resolve) => {
          answerScene = resolve;
        });
        return Response.json({ ...scene, artworkState: 'ready', artworkUrl: '/art/scene.jpg' });
      }
      if (url.includes('/relationships/')) return Response.json({ items: [] });
      return new Response(null, { status: 404 });
    });
    observeOfflineAccount('oidc\0\0admin', 'a'.repeat(64));
    onTestFinished(() => retireOfflineAccount());
    // Resume reads ask the app's session; this viewer is signed in.
    appQueryClient.setQueryData(queryKeys.session(), { id: 'admin', name: 'Admin', email: '' });
    // The browse grid the viewer came from already holds the scene's summary.
    const client = createTestClient();
    client.setQueryData(['velvet', 'scenes', libraryId, '', { limit: 50 }], {
      pages: [
        {
          items: [
            {
              id: sceneId,
              libraryId,
              title: 'VR feature',
              description: '',
              performers: [],
              studios: [],
              tags: [],
              durationMs: 60000,
              width: 3840,
              height: 1920,
              isVr: true,
              interactive: false,
              organized: true,
              createdAt: '2026-08-11T00:00:00Z',
              updatedAt: '2026-08-11T00:00:00Z',
              artworkState: 'ready',
              artworkUrl: '/art/scene.jpg',
            },
          ],
          nextCursor: null,
          total: 1,
        },
      ],
      pageParams: [null],
    });

    const { container } = renderPage(
      <CanonicalSceneDetail requestedSceneId={sceneId} />,
      `/scene/${sceneId}`,
      client
    );

    expect(await screen.findByRole('status')).toHaveTextContent('Loading scene…');
    await waitFor(() =>
      expect(container.querySelector('img[src="/art/scene.jpg"]')).toBeInTheDocument()
    );
    // The poster is the page's largest image: it is fetched first.
    expect(container.querySelector('img[src="/art/scene.jpg"]')).toHaveAttribute(
      'fetchpriority',
      'high'
    );
    await waitFor(() =>
      expect(requests).toContain(`/api/v1/libraries/${libraryId}/scenes/${sceneId}/resume`)
    );
    expect(requests.filter((url) => url === `/api/v1/scenes/${sceneId}`)).toHaveLength(1);

    answerScene();
    expect(await screen.findByRole('heading', { name: 'VR feature' })).toBeInTheDocument();
  });

  it('mounts the prominent first-party player from the opaque Velvet HLS manifest', async () => {
    const master = '/api/v1/playback-sessions/00000000-0000-4000-8000-000000000099/master.m3u8';
    const requests: Array<{ url: string; method: string; body: string }> = [];
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = requestPath(input);
      const method = input instanceof Request ? input.method : (init?.method ?? 'GET');
      const body = input instanceof Request ? await input.clone().text() : String(init?.body ?? '');
      requests.push({ url, method, body });
      if (url === `/api/v1/scenes/${sceneId}`) return Response.json(scene);
      if (url.includes('/relationships/')) return Response.json({ items: [] });
      if (url === `/api/v1/scenes/${sceneId}/playback-plans` && method === 'POST') {
        return Response.json({
          sceneId,
          editionId: 'edition-1',
          presentation: {
            id: 'presentation-1',
            kind: 'vr180',
            projection: 'equirectangular_180',
            horizontalFov: 180,
            verticalFov: 180,
            stereoLayout: 'side_by_side',
            eyeOrder: 'left_first',
            lensProfile: '',
            viewMode: 'viewport_2d',
          },
          rendition: {
            id: 'rendition-1',
            label: 'VR 4K',
            container: 'mp4',
            videoCodec: 'hevc',
            audioCodec: 'aac',
            width: 3840,
            height: 1920,
            bitrate: 12000000,
            durationMs: 60000,
          },
          replica: {
            locationId: 'location-1',
            sourceId: 'source-1',
            sourceName: 'Primary',
            sourceKind: 'filesystem',
          },
          intent: 'direct',
          executorPlan: { preferred: 'none', hardwareCapabilityKey: null, fallback: 'software' },
          reasonCodes: ['source_container_supported'],
          fallbacks: [],
          sessionId: '00000000-0000-4000-8000-000000000099',
          masterManifestUrl: master,
        });
      }
      if (url === `${master}?wait=1` && method === 'GET')
        return new Response('#EXTM3U', { status: 200 });
      return new Response(null, { status: 404 });
    });

    renderPage(<CanonicalSceneDetail requestedSceneId={sceneId} />, `/scene/${sceneId}`);

    expect(await screen.findByTestId('canonical-hls-player')).toHaveAttribute('data-src', master);
    expect(requests.filter(({ url }) => url.startsWith(master))).toEqual([
      expect.objectContaining({ url: `${master}?wait=1`, method: 'GET' }),
    ]);
    const playbackRequest = requests.find((request) => request.url.endsWith('/playback-plans'));
    expect(playbackRequest?.body).not.toContain('path');
    const playbackBody = JSON.parse(playbackRequest?.body || '{}');
    expect(playbackBody.renditionId).toBeUndefined();
    expect(playbackBody.presentationId).toBe('presentation-1');
    expect(requests.some((request) => request.url.includes('/api/playback-intents'))).toBe(false);
  });

  it('applies SFW imagery, labels, fields, and pointer accessibility without changing the scene', async () => {
    window.localStorage.setItem('surfaceMode', 'sfw');
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url === `/api/v1/scenes/${sceneId}`) return Response.json(scene);
      if (url.includes('/relationships/')) return Response.json({ items: [] });
      return new Response(null, { status: 404 });
    });

    const { container } = renderPage(
      <CanonicalSceneDetail requestedSceneId={sceneId} />,
      `/scene/${sceneId}`
    );

    expect(await screen.findByRole('img', { name: /feature artwork hidden/i })).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'More title actions' }));
    expect(screen.getByRole('button', { name: /edit feature/i })).toBeInTheDocument();
    expect(screen.queryByText('performers')).not.toBeInTheDocument();
    expect(container.querySelector('article')).toHaveAttribute(
      'data-presentation-input',
      'pointer'
    );
    expect(scene.title).toBe('VR feature');
  });
});
