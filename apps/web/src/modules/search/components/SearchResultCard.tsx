import React from 'react';
import { Link } from '@tanstack/react-router';
import { plural, t } from '@lingui/core/macro';

import { useSceneCardPreview } from '../../../components/SceneCardPreview';
import PolicyImage from '../../../components/PolicyImage';
import { libraryAssetUrl } from '../../../platform/velvet/generatedAssetUrl';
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
  scene: 'aspect-video w-full object-contain bg-noir-800',
  performer: 'aspect-[3/4] w-full object-cover bg-noir-800',
  studio: 'aspect-video w-full object-contain bg-noir-800',
  tag: 'aspect-video w-full object-cover bg-noir-800',
  group: 'aspect-[2/3] w-full object-cover bg-noir-800',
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

  const film = item.kind === 'scene' && item.contentType === 'film';
  const artwork = isArtworkKind(item.kind) ? ARTWORK_FRAMES[item.kind] : null;
  const { interactions, preview } = useSceneCardPreview(
    item.kind === 'scene' ? libraryAssetUrl(libraryId, item.previewUrl) : undefined
  );

  return (
    <Link
      {...interactions}
      to={catalogTargetHref(item.target, libraryId, item.contentType)}
      className="group flex h-full flex-col focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 media-card"
    >
      {artwork && (
        <div className="relative">
          {item.artworkUrl ? (
            <PolicyImage
              src={item.artworkUrl}
              alt=""
              loading="lazy"
              decoding="async"
              className={artwork}
            />
          ) : (
            <div aria-hidden="true" className={artwork} />
          )}
          {preview && (
            <div
              aria-hidden="true"
              className="film-preview pointer-events-none absolute inset-0 overflow-hidden"
            >
              {preview}
            </div>
          )}
          {film && <span className="absolute end-2 top-2 thumbnail-badge">{t`Film`}</span>}
        </div>
      )}
      <div className="min-w-0 p-2.5">
        <p className="line-clamp-2 break-words group-hover:text-crimson-300 media-title">
          <bdi>{item.title}</bdi>
        </p>
        <AlsoKnownAs alias={item.matchedAlias} />
        {details && <p className="mt-0.5 truncate text-xs text-pearl-400">{details}</p>}
        {!film && <p className="mt-1 text-xs text-pearl-400">{searchKindLabel(item.kind)}</p>}
      </div>
    </Link>
  );
};

export default React.memo(SearchResultCard);
