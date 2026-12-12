import React from 'react';
import { I18nProvider } from '@lingui/react';
import { i18n } from '@lingui/core';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import FeaturedCategoriesAdmin from '../FeaturedCategoriesAdmin';

const libraryId = '00000000-0000-4000-8000-000000000001';
const tag = (id: string, name: string) => ({
  id,
  libraryId,
  kind: 'tag',
  name,
  description: '',
  sceneCount: 10,
  artworkState: 'missing',
  artworkUrl: '',
  parentId: null,
  createdAt: '2026-08-11T00:00:00Z',
  updatedAt: '2026-08-11T00:00:00Z',
});

describe('featured categories administration', () => {
  let saved: unknown[] = [];
  let conflict = false;
  let featuredCount = 0;
  beforeEach(() => {
    vi.restoreAllMocks();
    saved = [];
    featuredCount = 0;
    conflict = false;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const request = input instanceof Request ? input : new Request(String(input), init);
      const url = new URL(request.url, window.location.origin);
      if (url.pathname.endsWith('/featured-categories/status')) {
        return Response.json({
          computedAt: null,
          running: true,
          lastStartedAt: '2026-11-12T03:00:00Z',
          lastFinishedAt: '2026-11-12T02:00:00Z',
          lastOutcome: 'failed',
          lastError: 'database is locked',
        });
      }
      if (url.pathname.endsWith('/featured-categories/curation')) {
        if (request.method === 'PUT' && conflict) {
          return Response.json(
            {
              error: {
                code: 'featured_categories_conflict',
                message:
                  'A pinned tag and a hidden tag are in one family, and a hidden family is never featured: Doggystyle (pinned) and Doggy Style (hidden). Unpin the tag or stop hiding the other.',
              },
            },
            { status: 400 }
          );
        }
        if (request.method === 'PUT') {
          const body = await request.json();
          saved.push(body);
          return Response.json(body);
        }
        return Response.json({ limit: 2, overlapThreshold: 0.7, pinned: ['t1'], hidden: [] });
      }
      if (url.pathname.endsWith('/featured-categories')) {
        return Response.json({
          items: Array.from({ length: featuredCount }, (_, i) => ({
            name: `Feature ${i + 1}`,
            tagId: `tag-${i + 1}`,
            sceneCount: i + 1,
            pinned: false,
          })),
          limit: 2,
          overlapThreshold: 0.7,
          computedAt: null,
        });
      }
      if (url.pathname.endsWith('/entity-directory/summary')) {
        return Response.json({
          items: [tag('t1', 'Massage'), tag('t2', 'Outdoor'), tag('t3', 'Kitchen')],
          total: 3,
        });
      }
      return new Response(null, { status: 404 });
    });
  });

  const renderAdmin = () =>
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <I18nProvider i18n={i18n}>
          <FeaturedCategoriesAdmin libraryId={libraryId} />
        </I18nProvider>
      </QueryClientProvider>
    );

  it('expands the ranked preview without losing draft changes or saving them early', async () => {
    featuredCount = 13;
    renderAdmin();
    fireEvent.click(await screen.findByRole('button', { name: 'Pin Feature 1' }));
    expect(screen.queryByText('Feature 13')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
    expect(screen.queryByRole('button', { name: 'Load more' })).toBeNull();
    expect(screen.getByText('Feature 13')).toBeVisible();
    fireEvent.click(screen.getByRole('button', { name: 'Hide Feature 13' }));
    expect(saved).toHaveLength(0);
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() =>
      expect(saved).toEqual([
        { limit: 2, overlapThreshold: 0.7, pinned: ['t1', 'tag-1'], hidden: ['tag-13'] },
      ])
    );
  });

  it('mirrors Core’s bounds with messages that say what to change', async () => {
    renderAdmin();
    const tiles = await screen.findByLabelText('Most tiles');
    const overlap = screen.getByLabelText('Skip tiles that overlap (%)');
    expect(tiles).toHaveAttribute('min', '1');
    expect(tiles).toHaveAttribute('max', '200');
    expect(overlap).toHaveAttribute('min', '30');
    expect(overlap).toHaveAttribute('max', '100');
    // The recalculation's state: never calculated, running now, and the last run's failure.
    expect(
      await screen.findByText(/Not calculated yet\. The first calculation runs in the background\./)
    ).toHaveTextContent('Calculating…');
    expect(
      screen.getByText(
        'The last calculation failed. The page shows the previous result until one succeeds.'
      )
    ).toBeInTheDocument();
    expect(screen.getByText('database is locked')).toBeInTheDocument();

    fireEvent.change(overlap, { target: { value: '20' } });
    expect(screen.getAllByRole('alert').at(-1)).toHaveTextContent(
      'Enter an overlap from 30% to 100%.'
    );
    expect(overlap).toHaveAttribute('aria-invalid', 'true');
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();

    fireEvent.change(overlap, { target: { value: '80' } });
    fireEvent.change(tiles, { target: { value: '201' } });
    expect(screen.getAllByRole('alert').at(-1)).toHaveTextContent(
      'Enter a whole number of tiles from 1 to 200.'
    );

    // Two pins with one tile: name the counts and the two ways out.
    fireEvent.change(tiles, { target: { value: '1' } });
    fireEvent.change(screen.getByLabelText('Find a tag to pin or hide'), {
      target: { value: 'out' },
    });
    fireEvent.click(await screen.findByRole('button', { name: 'Pin Outdoor' }));
    expect(screen.getAllByRole('alert').at(-1)).toHaveTextContent(
      'Pinned tags: 2. Tiles shown: 1. Unpin a tag or show more tiles.'
    );
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();

    fireEvent.change(tiles, { target: { value: '3' } });
    expect(screen.queryByText(/Pinned tags:/)).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(saved).toHaveLength(1));
    expect(saved[0]).toEqual({ limit: 3, overlapThreshold: 0.8, pinned: ['t1', 't2'], hidden: [] });
  });

  it('shows Core’s conflict message when a pin and a hide share a family', async () => {
    conflict = true;
    renderAdmin();
    fireEvent.change(await screen.findByLabelText('Find a tag to pin or hide'), {
      target: { value: 'out' },
    });
    fireEvent.click(await screen.findByRole('button', { name: 'Hide Outdoor' }));
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    expect(
      await screen.findByText(/Doggystyle \(pinned\) and Doggy Style \(hidden\)\. Unpin the tag/)
    ).toBeInTheDocument();
  });
});
