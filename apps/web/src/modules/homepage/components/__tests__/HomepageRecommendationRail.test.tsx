import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { queryKeys } from '../../../../platform/query/keys';
import { fireEvent } from '@testing-library/react';
import React from 'react';
import { cleanup, render, screen } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';

import HomepageRecommendationRail from '../HomepageRecommendationRail';

const cardRenders = vi.hoisted(() => ({ count: 0 }));

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  Link: ({
    to,
    ...props
  }: React.AnchorHTMLAttributes<HTMLAnchorElement> & { to: string; params?: unknown }) => {
    delete props.params;
    return <a href={to} {...props} />;
  },
}));
vi.mock('../../../../components/SceneCard', async () => {
  const { memo } = await import('react');
  return {
    default: memo(({ feedReason }: { feedReason?: { performerName?: string } }) => {
      cardRenders.count += 1;
      return <article>{feedReason?.performerName}</article>;
    }),
  };
});

afterEach(() => {
  cleanup();
  cardRenders.count = 0;
});

it('keeps performer-rail scene cards memoized across unrelated parent renders', () => {
  const props = {
    recommendationMode: 'smart',
    performerList: [],
    featuredPerformer: { id: 'performer-1', name: 'Performer One' },
    featuredPerformerHeading: 'Because you liked Performer One',
    performerRailScenes: [{ id: 'scene-1' }, { id: 'scene-2' }],
    thumbnailSize: 'medium',
  };
  const view = render(<HomepageRecommendationRail {...props} />);
  expect(cardRenders.count).toBe(2);
  view.rerender(<HomepageRecommendationRail {...props} />);
  expect(cardRenders.count).toBe(2);

  view.rerender(
    <HomepageRecommendationRail
      {...props}
      featuredPerformer={{ id: 'performer-2', name: 'Performer Two' }}
    />
  );
  expect(cardRenders.count).toBe(4);
  expect(screen.getAllByText('Performer Two')).toHaveLength(2);
});

// The performer row scrolls sideways: it snaps to a performer, and its off-screen
// avatars load lazily and decode off the critical path.
it('snaps the performer row and loads its avatars lazily', () => {
  render(
    <HomepageRecommendationRail
      recommendationMode="smart"
      performerList={[
        { id: 'performer-1', name: 'Performer One', image_path: '/performer/1/image' },
        { id: 'performer-2', name: 'Performer Two', image_path: '/performer/2/image' },
      ]}
      featuredPerformer={null}
      featuredPerformerHeading=""
      performerRailScenes={[]}
      thumbnailSize="medium"
    />
  );

  expect(screen.getByRole('heading', { name: 'New Performers' })).toBeTruthy();
  expect(screen.queryByRole('button', { name: /More actions for/ })).toBeNull();
  const avatar = screen.getByRole('img', { name: 'Performer One' });
  expect(avatar.getAttribute('loading')).toBe('lazy');
  expect(avatar.getAttribute('decoding')).toBe('async');
  expect(avatar.getAttribute('fetchpriority')).toBeNull();

  const performerLink = avatar.closest('a')!;
  const card = performerLink.parentElement!;
  expect(performerLink.getAttribute('href')).toBe('/performer/$id');
  expect(card.className).toContain('snap-start');
  expect(card.parentElement!.className).toMatch(/\bsnap-x\b/);
  expect(card.parentElement!.className).toMatch(/\bsnap-proximity\b/);
});

it('uses a scoped portrait outside the directory and shows initials when missing or broken', () => {
  const client = new QueryClient();
  client.setQueryData(
    queryKeys.catalogArtwork({
      libraryId: 'lib',
      targetId: 'p',
      targetKind: 'performer',
      role: 'portrait',
    }),
    { status: 'ready', url: '/performer/p/image' }
  );
  render(
    <QueryClientProvider client={client}>
      <HomepageRecommendationRail
        recommendationMode="smart"
        performerList={[
          { id: 'p', name: 'Ada Smith', portraitLibraryId: 'lib', reason: 'watched' },
          { id: 'q', name: 'Bella Moon' },
        ]}
        featuredPerformer={null}
        featuredPerformerHeading=""
        performerRailScenes={[]}
        thumbnailSize="medium"
      />
    </QueryClientProvider>
  );
  expect(screen.getByText('BM')).toBeVisible();
  fireEvent.error(screen.getByRole('img', { name: 'Ada Smith' }));
  expect(screen.getByText('AS')).toBeVisible();
});
