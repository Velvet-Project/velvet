import { TanStackRouterTestProvider } from '../../test/TanStackRouterTestProvider';
import { listCanonicalScenes } from '../../platform/velvet/canonicalScenesSdk';
import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, within } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import RelatedSceneRecommendations from '../RelatedSceneRecommendations';
import { VelvetSdkError } from '../../platform/velvet/velvetSdkError';
import {
  listRelatedScenes,
  type RecommendationItem,
  type RecommendationPage,
} from '../../platform/velvet/recommendationsSdk';

vi.mock('../../platform/velvet/recommendationsSdk', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../platform/velvet/recommendationsSdk')>()),
  listRelatedScenes: vi.fn(),
}));
vi.mock('../../app/context/SettingsProvider', () => ({
  useSettings: () => ({
    excludedEntities: {
      scenes: [{ id: 'hidden', name: 'Hidden' }],
      studios: [],
      performers: [],
      tags: [],
    },
  }),
}));
vi.mock('../../modules/recommendations/useRecommendationFeedback', () => ({
  useRecommendationFeedback: () => ({
    items: [{ libraryId: 'library', kind: 'scene', action: 'dismiss', id: 'dismissed' }],
    canChoose: false,
  }),
}));
vi.mock('../../modules/recommendations/RecommendationFeedbackStatus', () => ({
  default: () => null,
}));
vi.mock('../CanonicalSceneCard', () => ({
  default: ({
    scene,
    compactPoster,
    showProgress,
  }: {
    scene: { id: string };
    compactPoster: boolean;
    showProgress: boolean;
  }) => (
    <article data-compact={compactPoster} data-progress={showProgress}>
      {scene.id}
    </article>
  ),
}));

const item = (
  id: string,
  contentType: 'film' | 'scene',
  code: RecommendationItem['reasons'][number]['code'] = 'shared_tags',
  evidence = true
): RecommendationItem => ({
  scene: {
    id,
    libraryId: 'library',
    contentType,
    studios: [],
    performers: [],
    tags: [],
  } as RecommendationItem['scene'],
  score: 1,
  sources: ['related'],
  reasons: [{ code, entities: evidence ? [{ id: 'entity', name: 'Shared' }] : [] }],
});

function show(items: RecommendationItem[], isFilm = true, client = new QueryClient()) {
  vi.mocked(listRelatedScenes).mockResolvedValueOnce({
    items,
    nextCursor: 'next',
  } as RecommendationPage);
  render(
    <QueryClientProvider client={client}>
      <RelatedSceneRecommendations
        libraryId="library"
        sceneId="context"
        isFilm={isFilm}
        imagesAllowed
      />
    </QueryClientProvider>
  );
}

it('keeps film posters separate from evidence-backed scene recommendations after policy and feedback', async () => {
  show([
    item('hidden', 'scene'),
    item('unrelated', 'film', 'discovery', false),
    item('dismissed', 'scene'),
    ...Array.from({ length: 13 }, (_, i) => item('film-' + i, 'film')),
    item('cast', 'scene', 'shared_performers'),
    item('studio', 'scene', 'shared_studios'),
    item('tag', 'scene'),
    item('recent', 'scene', 'recently_added', false),
    item('explore', 'scene', 'discovery', false),
    item('empty', 'scene', 'shared_tags', false),
  ]);
  const scenes = within(await screen.findByRole('region', { name: 'Related scenes' })).getAllByRole(
    'article'
  );
  expect(scenes.map((el) => el.textContent)).toEqual(['cast', 'studio', 'tag']);
  expect(scenes[0]).toHaveAttribute('data-compact', 'true');
  expect(scenes[0]).toHaveAttribute('data-progress', 'true');
  const films = within(screen.getByRole('region', { name: 'Related films' })).getAllByRole(
    'article'
  );
  expect(films.map((el) => el.textContent)).toEqual(
    Array.from({ length: 12 }, (_, i) => 'film-' + i)
  );
  expect(films[0]).toHaveAttribute('data-compact', 'true');
  expect(films[0]).toHaveAttribute('data-progress', 'false');
  expect(listRelatedScenes).toHaveBeenCalledWith(
    'library',
    'context',
    { limit: 100 },
    expect.anything()
  );
});

it('omits the secondary row when Core has only discovery scenes', async () => {
  show([item('poster', 'film'), item('other', 'scene', 'discovery', false)]);
  expect(await screen.findByText('poster')).toBeVisible();
  expect(screen.queryByRole('region', { name: 'Related scenes' })).toBeNull();
});

it('keeps scene detail scene-only and preserves its existing fallback', async () => {
  show([item('poster', 'film'), item('other', 'scene', 'recently_added', false)], false);
  expect(await screen.findByText('other')).toBeVisible();
  expect(screen.queryByText('poster')).toBeNull();
  expect(listRelatedScenes).toHaveBeenCalledWith(
    'library',
    'context',
    { limit: 24 },
    expect.anything()
  );
});

it('shows scene matches without an empty film grid when none of the ranked titles are films', async () => {
  show([item('cast', 'scene', 'shared_performers')]);
  expect(await screen.findByText('cast')).toBeVisible();
  expect(screen.queryByRole('region', { name: 'Related films' })).toBeNull();
  expect(screen.queryByText('No related recommendations are available yet.')).toBeNull();
});

vi.mock('../../platform/velvet/canonicalScenesSdk', async (original) => ({
  ...(await original<typeof import('../../platform/velvet/canonicalScenesSdk')>()),
  listCanonicalScenes: vi.fn(),
}));

it('keeps four per credit, shows separate performers and reserves titles in section order', async () => {
  const performers = [
    { id: 'a', name: 'Alice' },
    { id: 'b', name: 'Bea' },
  ];
  const studio = { id: 's', name: 'Studio' };
  vi.mocked(listCanonicalScenes).mockImplementation(async (_lib, _cursor, _q, _signal, options) => {
    const ids = options?.studioId
      ? ['common', 'studio']
      : options?.performerId?.[0] === 'b'
        ? ['bea']
        : ['context', 'hidden', 'dismissed', 'common', 'common', '2', '3', '4', '5'];
    return {
      items: ids.map((id) => ({ ...item(id, 'scene').scene, performers, studios: [studio] })),
      total: ids.length,
      nextCursor: null,
    };
  });
  vi.mocked(listRelatedScenes).mockResolvedValueOnce({
    items: ['context', 'common', 'studio', 'bea', 'other'].map((id) => item(id, 'scene')),
    nextCursor: null,
  } as RecommendationPage);
  render(
    <QueryClientProvider client={new QueryClient()}>
      <TanStackRouterTestProvider>
        <RelatedSceneRecommendations
          libraryId="library"
          sceneId="context"
          performers={performers}
          studio={studio}
          imagesAllowed
        />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );
  await screen.findByText('4');
  await screen.findByText('studio');
  await screen.findByText('other');
  const titles = () => screen.getAllByRole('article').map((node) => node.textContent);
  expect(titles()).toEqual(['common', '2', '3', '4', 'bea', 'studio', 'other']);
  const links = screen.getAllByRole('link', { name: 'View All' });
  expect(links[0].getAttribute('href')).toContain('performers=a');
  expect(links[2].getAttribute('href')).toContain('studios=s');
  expect(listCanonicalScenes).toHaveBeenCalledTimes(3);
  expect(screen.queryByRole('combobox')).toBeNull();
  expect(screen.getByRole('heading', { name: 'More with Alice' })).toBeVisible();
  const row = await screen.findByRole('region', { name: 'More with Bea' });
  expect(await within(row).findByText('bea')).toBeVisible();

  expect(within(row).getByRole('link').getAttribute('href')).toContain('performers=b');
});

it.each([
  ['Related films', true],
  ['Related scenes', false],
])(
  'offers another try when %s took too long, and shows them once they arrive',
  async (heading, isFilm) => {
    vi.mocked(listRelatedScenes).mockRejectedValueOnce(
      new VelvetSdkError('Took too long.', 'recommendations_unavailable', {
        status: 503,
        method: 'GET',
      })
    );
    show(
      [item('found', isFilm ? 'film' : 'scene')],
      isFilm,
      new QueryClient({ defaultOptions: { queries: { retry: false } } })
    );
    const section = await screen.findByRole('region', { name: heading });
    expect(await within(section).findByRole('alert')).toHaveTextContent(
      'Recommendations could not be loaded.'
    );
    within(section).getByRole('button', { name: 'Try again' }).click();
    expect(await screen.findByText('found')).toBeInTheDocument();
  }
);

it('fills the grid although the credit rows take the best related scenes', async () => {
  const performers = [{ id: 'a', name: 'Alice' }];
  vi.mocked(listCanonicalScenes).mockResolvedValue({
    items: ['0', '1', '2', '3'].map((id) => ({ ...item(id, 'scene').scene, performers })),
    total: 4,
    nextCursor: null,
  });
  // Core answers with as many as it is asked for.
  vi.mocked(listRelatedScenes).mockImplementationOnce(
    async (_library, _scene, options) =>
      ({
        items: Array.from({ length: options?.limit ?? 60 }, (_, i) => item(String(i), 'scene')),
        nextCursor: null,
      }) as unknown as RecommendationPage
  );
  render(
    <QueryClientProvider client={new QueryClient()}>
      <TanStackRouterTestProvider>
        <RelatedSceneRecommendations
          libraryId="library"
          sceneId="context"
          performers={performers}
          imagesAllowed
        />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );
  await screen.findByText('15');
  await screen.findByRole('region', { name: 'More with Alice' });
  const grid = within(screen.getByRole('region', { name: 'Related scenes' })).getAllByRole(
    'article'
  );
  expect(grid.map((node) => node.textContent)).toEqual(
    Array.from({ length: 12 }, (_, i) => String(i + 4))
  );
});
