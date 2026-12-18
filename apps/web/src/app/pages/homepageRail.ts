export interface HomepageRailPerformer {
  id: string;
  name: string;
}

/**
 * Every Home row's header band: sticky to the top of the page while its own section
 * scrolls, full-bleed with a bottom border, the title and the row's action link on one line.
 */
export const HOMEPAGE_SECTION_HEADING_CLASS =
  'homepage-section-heading sticky top-0 z-20 -mx-4 flex items-center justify-between gap-4 border-b border-noir-800 bg-noir-950/95 px-4 py-3 backdrop-blur-sm sm:-mx-6 sm:px-6 lg:-mx-8 lg:px-8';

/** A Home row's action link: a 44 px target that does not make the header band taller. */
export const HOMEPAGE_SECTION_ACTION_CLASS =
  '-my-3 inline-flex min-h-[44px] flex-shrink-0 items-center gap-1 text-xs font-medium text-crimson-400 hover:text-crimson-300 sm:text-sm';

/** Every Home row's title. */
export const HOMEPAGE_SECTION_TITLE_CLASS =
  'min-w-0 truncate font-display text-lg font-bold leading-tight text-pearl-50 sm:text-xl';

export function selectHomepageFeaturedPerformer(
  favoritePerformers: HomepageRailPerformer[],
  performerList: HomepageRailPerformer[],
  strongestWatchedPerformer: HomepageRailPerformer | null
): HomepageRailPerformer | null {
  if (favoritePerformers.length > 0) {
    const performersById = new Map(performerList.map((performer) => [performer.id, performer]));

    for (const favoritePerformer of favoritePerformers) {
      const matchedPerformer = performersById.get(favoritePerformer.id);
      if (matchedPerformer) {
        return matchedPerformer;
      }
    }

    return favoritePerformers[0];
  }

  return strongestWatchedPerformer;
}

export function getHomepageFeaturedPerformerHeading(
  featuredPerformer: HomepageRailPerformer | null,
  favoritePerformers: HomepageRailPerformer[]
): string {
  if (!featuredPerformer) {
    return '';
  }

  const isFavoritePerformer = favoritePerformers.some(
    (favoritePerformer) => favoritePerformer.id === featuredPerformer.id
  );

  return isFavoritePerformer
    ? `Because you liked ${featuredPerformer.name}`
    : `Because you watch ${featuredPerformer.name}`;
}

// Match the card grid below at each Tailwind breakpoint.
export function homeColumns(size: string, tablet: boolean, desktop: boolean) {
  if (size === 'vertical') return desktop ? 6 : tablet ? 4 : 2;
  if (size === 'large') return desktop ? 3 : tablet ? 2 : 1;
  return desktop ? 4 : tablet ? (size === 'small' ? 4 : 3) : 2;
}

export function homeCardLayout(thumbnailSize: string) {
  if (thumbnailSize === 'vertical')
    return 'home-cards [--home-columns:2] sm:[--home-columns:4] lg:[--home-columns:6]';
  if (thumbnailSize === 'small')
    return 'home-cards [--home-columns:2] md:[--home-columns:4] lg:[--home-columns:4]';
  if (thumbnailSize === 'large')
    return 'home-cards [--home-columns:1] md:[--home-columns:2] lg:[--home-columns:3]';
  return 'home-cards [--home-columns:2] md:[--home-columns:3] lg:[--home-columns:4]';
}
