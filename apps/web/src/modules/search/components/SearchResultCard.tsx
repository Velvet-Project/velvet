import React from 'react';
import { Link } from '@tanstack/react-router';
import { plural, t } from '@lingui/core/macro';

import AlsoKnownAs from '../../../components/AlsoKnownAs';
import { useAppLocale } from '../../../i18n/LinguiAppProvider';
import type {
  CatalogDiscoveryResult,
  DiscoveryKind,
} from '../../../platform/velvet/catalogDiscoverySdk';
import { getGenderLabel } from '../../../utils/performerFilterData';
import { formatShortDate } from '../../../utils/formatting';
import { catalogTargetHref } from '../catalogTargetNavigation';
import { searchKindLabel } from '../searchKindLabel';

type ArtworkKind = 'scene' | 'performer' | 'studio' | 'tag' | 'group';

// Frame shape per kind; kinds without card artwork show text only.
const ARTWORK_FRAMES: Record<ArtworkKind, string> = {
  scene: 'aspect-video w-full rounded-md object-cover bg-noir-800',
  performer: 'aspect-[3/4] w-full rounded-md object-cover bg-noir-800',
  studio: 'aspect-video w-full rounded-md object-contain bg-noir-800',
  tag: 'aspect-video w-full rounded-md object-cover bg-noir-800',
  group: 'aspect-[2/3] w-full rounded-md object-cover bg-noir-800',
};

const isArtworkKind = (kind: DiscoveryKind): kind is ArtworkKind => kind in ARTWORK_FRAMES;

interface SearchResultCardProps {
  item: CatalogDiscoveryResult;
  libraryId: string;
}

/**
 * One search hit as a card: its artwork, name, the alias it matched by, and a detail line. The
 * server leaves artworkUrl out when the client policy forbids images, so the card shows what it is given.
 */
const SearchResultCard: React.FC<SearchResultCardProps> = ({ item, libraryId }) => {
  const { locale } = useAppLocale();
  const release =
    item.releaseDate && Number.isFinite(Date.parse(item.releaseDate))
      ? formatShortDate(item.releaseDate, locale, { month: 'short', year: 'numeric' })
      : '';
  const details =
    item.kind === 'scene'
      ? [item.studioName ?? '', release].filter(Boolean).join(' · ') || item.subtitle
      : item.kind === 'performer'
        ? [
            item.gender ? getGenderLabel(item.gender) : '',
            item.sceneCount !== undefined
              ? plural(item.sceneCount, { one: '# scene', other: '# scenes' })
              : '',
          ]
            .filter(Boolean)
            .join(' · ') || item.subtitle
        : item.subtitle;

  return (
    <Link
      to={catalogTargetHref(item.target, libraryId, item.contentType)}
      className="flex h-full flex-col gap-2 rounded-lg p-2 hover:bg-noir-850 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
    >
      {isArtworkKind(item.kind) &&
        (item.artworkUrl ? (
          <img
            src={item.artworkUrl}
            alt=""
            loading="lazy"
            decoding="async"
            className={
              item.kind === 'scene' && item.contentType === 'film'
                ? 'aspect-[2/3] w-full rounded-md object-contain bg-noir-800'
                : ARTWORK_FRAMES[item.kind]
            }
          />
        ) : (
          <div
            aria-hidden="true"
            className={
              item.kind === 'scene' && item.contentType === 'film'
                ? 'aspect-[2/3] w-full rounded-md object-contain bg-noir-800'
                : ARTWORK_FRAMES[item.kind]
            }
          />
        ))}
      <div className="min-w-0">
        <p className="truncate text-sm font-medium text-pearl-100">
          <bdi>{item.title}</bdi>
        </p>
        <AlsoKnownAs alias={item.matchedAlias} />
        {details && <p className="mt-0.5 truncate text-xs text-pearl-500">{details}</p>}
        <p className="mt-1 text-[11px] uppercase tracking-wide text-pearl-500">
          {item.kind === 'scene' && item.contentType === 'film'
            ? t`Film`
            : searchKindLabel(item.kind)}
        </p>
      </div>
    </Link>
  );
};

export default React.memo(SearchResultCard);
