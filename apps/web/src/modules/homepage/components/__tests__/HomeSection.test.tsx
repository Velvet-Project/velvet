import { titleRail } from '../FilmRails';
import React from 'react';
import { render, screen, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { describe, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../../test/TanStackRouterTestProvider';
import { SettingsProvider } from '../../../../app/context/SettingsProvider';
import { SurfaceProvider } from '../../../../app/context/SurfaceProvider';
import { FavoritesProvider } from '../../../../app/context/FavoritesProvider';
import {
  HOMEPAGE_SECTION_HEADING_CLASS,
  HOMEPAGE_SECTION_TITLE_CLASS,
} from '../../../../app/pages/homepageRail';
import HomepageRecommendationRail from '../HomepageRecommendationRail';
import HomepageFeed from '../HomepageFeed';

vi.mock('../../../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    user: { id: 'viewer', roles: [] },
    isLoading: false,
    isAuthenticated: true,
  }),
}));

const card = (index: number, extra: Record<string, unknown> = {}) => ({
  id: `scene-${index}`,
  libraryId: 'library-1',
  title: `Scene ${index}`,
  studio: { id: 'studio-1', name: 'Aida Winters' },
  performers: [{ id: 'performer-1', name: 'Ella C' }],
  files: [{ duration: 1800 }],
  feedReason: { type: 'studio_new', studioName: 'Aida Winters' },
  ...extra,
});

// "Fresh from Aida Winters" had its own spacing beside "Recommended Performers". Every Home
// row now renders through HomeSection: the same band, title, gap and space below.
describe('Home rows', () => {
  it('give every row, rails and feed sections alike, the same header band', () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <SettingsProvider>
          <SurfaceProvider>
            <FavoritesProvider>
              <TanStackRouterTestProvider renderDirect>
                <HomepageRecommendationRail
                  recommendationMode="smart"
                  performerList={[{ id: 'performer-1', name: 'Ella C', reason: 'Watched' }]}
                  featuredPerformer={{ id: 'performer-1', name: 'Ella C' }}
                  featuredPerformerHeading="Because you watch Ella C"
                  performerRailScenes={[card(90)]}
                  thumbnailSize="medium"
                >
                  {titleRail(
                    'Recommended Films',
                    [{ id: 'film', title: 'Film', libraryId: 'library-1', contentType: 'film' }],
                    'library-1',
                    'medium',
                    undefined,
                    true
                  )}
                  {titleRail(
                    'Recommended Scenes',
                    [{ id: 'scene', title: 'Scene', libraryId: 'library-1' }],
                    'library-1',
                    'medium',
                    undefined,
                    true
                  )}
                </HomepageRecommendationRail>
                <HomepageFeed
                  thumbnailSize="medium"
                  visibleFeed={
                    [
                      card(1, { sectionBreak: true, sectionLabel: 'Fresh from Aida Winters' }),
                      card(2),
                      card(3, { sectionBreak: true, sectionLabel: 'Fresh from Aida Winters' }),
                      card(4, { feedReason: { type: 'discovery' } }),
                      card(5, {
                        sectionBreak: true,
                        sectionLabel: 'You Might Like',
                        feedReason: { type: 'discovery' },
                      }),
                    ] as never[]
                  }
                  hasMoreFeed={false}
                  sentinelRef={null}
                  isLoading={false}
                />
              </TanStackRouterTestProvider>
            </FavoritesProvider>
          </SurfaceProvider>
        </SettingsProvider>
      </QueryClientProvider>
    );

    const titles = [
      'Recommended Performers',
      'Recommended Films',
      'Recommended Scenes',
      'Because you watch Ella C',
      'Fresh from Aida Winters',
      'You Might Like',
    ];
    const bandTitles = Array.from(document.querySelectorAll('.homepage-section-heading > h2'));
    expect(bandTitles.map((heading) => heading.textContent)).toEqual(titles);
    for (const title of titles) {
      const heading = screen.getByRole('heading', { name: title });
      expect(heading.className).toBe(HOMEPAGE_SECTION_TITLE_CLASS);
      expect(heading.parentElement!.className).toBe(HOMEPAGE_SECTION_HEADING_CLASS);
      // Each row is a region named by its title, with the same space below it.
      const region = screen.getByRole('region', { name: title });
      expect(region.className).toBe('mb-8');
      expect(within(region).getByRole('heading', { name: title })).toBe(heading);
      // The same gap from the header band to the row.
      expect(heading.parentElement!.nextElementSibling!.className).toBe('mt-3');
    }
    // The feed's cards sit in their own section, under their own header.
    expect(
      within(screen.getByRole('region', { name: 'Fresh from Aida Winters' })).getAllByRole('link', {
        name: /^Open Scene/,
      })
    ).toHaveLength(2);
  });
});
