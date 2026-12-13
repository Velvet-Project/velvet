import React from 'react';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import HomepageFeed from '../HomepageFeed';
import type { FeedItem } from '../../../../utils/recommendations';

vi.mock('../../../../components/SceneCard', () => ({
  default: ({ scene, priority }: { scene: { id: string; title: string }; priority?: string }) => (
    <a href={`/scene/${scene.id}`} data-priority={priority ?? 'default'}>
      {scene.title}
    </a>
  ),
}));

const feedItems = (count: number): FeedItem[] =>
  Array.from({ length: count }, (_, index) => ({
    id: `scene-${index + 1}`,
    title: `Scene ${index + 1}`,
    ...(index === 0 ? { sectionBreak: true, sectionLabel: 'Just Added' } : {}),
    ...(index === 12 ? { sectionBreak: true, sectionLabel: 'Picked for You' } : {}),
  })) as FeedItem[];

const renderFeed = (props: Partial<React.ComponentProps<typeof HomepageFeed>> = {}) =>
  render(
    <HomepageFeed
      thumbnailSize="medium"
      visibleFeed={[]}
      hasMoreFeed={false}
      sentinelRef={vi.fn()}
      isLoading={false}
      {...props}
    />
  );

describe('HomepageFeed', () => {
  it('shows a local skeleton with a named loading status while the feed first loads', () => {
    renderFeed({ isLoading: true });

    expect(screen.getByRole('status')).toHaveTextContent('Loading…');
    expect(screen.getByTestId('homepage-feed-skeleton')).toBeInTheDocument();
    expect(screen.queryByText('Nothing matches your current filters')).toBeNull();
  });

  it('never presents rows or page-next intent while the active feed is still loading', () => {
    const sentinelRef = vi.fn();
    renderFeed({ isLoading: true, visibleFeed: feedItems(8), hasMoreFeed: true, sentinelRef });

    expect(screen.queryByRole('link')).toBeNull();
    expect(screen.getByTestId('homepage-feed-skeleton')).toBeInTheDocument();
    expect(sentinelRef).not.toHaveBeenCalledWith(expect.any(HTMLElement));
  });

  it('reports a library failure with a retry instead of an empty filter result', () => {
    const onRetry = vi.fn();
    renderFeed({ loadError: true, onRetry });

    const alert = screen.getByRole('alert');
    expect(alert).toHaveTextContent('Your libraries could not be loaded.');
    expect(screen.queryByText('Nothing matches your current filters')).toBeNull();
    fireEvent.click(within(alert).getByRole('button', { name: 'Try again' }));
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it('offers library setup only to administrators when there are no libraries yet', () => {
    const { rerender } = renderFeed({ noLibraries: true, isAdmin: true });

    expect(screen.getByText('No libraries yet')).toBeInTheDocument();
    expect(screen.queryByText('Nothing matches your current filters')).toBeNull();
    expect(screen.getByRole('link', { name: 'Administration → Libraries' })).toHaveAttribute(
      'href',
      '/admin#libraries'
    );

    rerender(
      <HomepageFeed
        thumbnailSize="medium"
        visibleFeed={[]}
        hasMoreFeed={false}
        sentinelRef={vi.fn()}
        isLoading={false}
        noLibraries
        isAdmin={false}
      />
    );
    expect(screen.getByText('No libraries yet')).toBeInTheDocument();
    expect(screen.queryByRole('link')).toBeNull();
  });

  it('names the load-more indicator with a static localized status', () => {
    renderFeed({ visibleFeed: feedItems(4), hasMoreFeed: true });

    expect(screen.getByRole('status')).toHaveTextContent('Loading…');
  });

  it('leaves artwork at default priority below the top rails', () => {
    renderFeed({ visibleFeed: feedItems(16), prioritizeArtwork: false });
    expect(screen.getAllByRole('link').every((link) => link.dataset.priority === 'default')).toBe(true);
  });

  it('gives only the leading row of the first section high artwork priority', () => {
    renderFeed({ visibleFeed: feedItems(16) });

    const links = screen.getAllByRole('link');
    expect(links.slice(0, 4).map((link) => link.dataset.priority)).toEqual([
      'high',
      'high',
      'high',
      'high',
    ]);
    expect(links.slice(4).every((link) => link.dataset.priority === 'default')).toBe(true);
  });
});
