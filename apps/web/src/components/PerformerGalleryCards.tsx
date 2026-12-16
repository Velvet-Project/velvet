import React, { useState } from 'react';
import { Link } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';
import type { CatalogGallery } from '../platform/velvet/imageGallerySdk';
import GalleryCardActions from './GalleryCardActions';
import GalleryCover from './GalleryCover';

interface Props {
  galleries: CatalogGallery[];
  libraryId: string;
  imagesAllowed: boolean;
  canEdit?: boolean;
  performerId?: string;
  initialSource?: string;
}

const providerName = (gallery: CatalogGallery): string => {
  const key = gallery.identityNamespace.slice(0, -':gallery'.length);
  return (
    (
      {
        babepedia: 'Babepedia',
        boobpedia: 'Boobpedia',
        stashdb: 'StashDB',
        theporndb: 'ThePornDB',
      } as Record<string, string>
    )[key] || key
  );
};

export default function PerformerGalleryCards({
  galleries,
  libraryId,
  imagesAllowed,
  canEdit,
  performerId,
  initialSource,
}: Props) {
  const [selectedProvider, setSelectedProvider] = useState(initialSource || 'all');
  const providers = new Map<string, CatalogGallery[]>();
  for (const gallery of galleries) {
    if (!gallery.identityNamespace.endsWith(':gallery')) continue;
    const source = gallery.identityNamespace;
    providers.set(source, [...(providers.get(source) ?? []), gallery]);
  }
  const providerOrder = [
    'stashdb:gallery',
    'theporndb:gallery',
    'babepedia:gallery',
    'boobpedia:gallery',
  ];
  const providerGroups = [...providers.entries()].sort(([a], [b]) => {
    const rank = (source: string) => {
      const index = providerOrder.indexOf(source);
      return index < 0 ? providerOrder.length : index;
    };
    return rank(a) - rank(b) || a.localeCompare(b);
  });
  const localGalleries = galleries.filter(
    (gallery) => !gallery.identityNamespace.endsWith(':gallery')
  );
  const cardClass =
    'block min-w-0 overflow-hidden rounded-lg border border-noir-700 bg-noir-900 text-start transition-colors hover:border-noir-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400';
  const card = (gallery: CatalogGallery) => {
    const search = {
      gallery: gallery.id,
      library: libraryId,
      ...(performerId ? { performer: performerId, source: activeSource?.id ?? 'all' } : {}),
    };
    return (
      <div key={gallery.id} className="group relative min-w-0">
        <Link
          to="/galleries"
          search={search}
          aria-label={t`Open ${gallery.name}`}
          className={cardClass}
        >
          <div className="flex aspect-square items-center justify-center overflow-hidden bg-noir-850">
            <GalleryCover gallery={gallery} imagesAllowed={imagesAllowed} />
          </div>
          <div className={canEdit ? 'p-3 pe-11' : 'p-3'}>
            <h3 className="truncate text-sm font-medium text-pearl-100">{gallery.name}</h3>
            <p className="mt-1 text-xs text-pearl-500">{t`${gallery.itemCount} images`}</p>
          </div>
        </Link>
        {canEdit && <GalleryCardActions title={gallery.name} search={search} />}
      </div>
    );
  };
  const sources = [
    ...providerGroups.map(([id, albums]) => ({ id, name: providerName(albums[0]), albums })),
    ...(localGalleries.length
      ? [{ id: 'local', name: t`Local galleries`, albums: localGalleries }]
      : []),
  ];
  const activeSource = sources.find((source) => source.id === selectedProvider);
  const visibleAlbums = activeSource?.albums ?? galleries;
  if (!galleries.length) return null;
  return (
    <section aria-label={t`Gallery albums`} className="mt-3">
      {sources.length > 1 && (
        <label className="mb-4 flex flex-wrap items-center gap-3 text-sm text-pearl-400">
          {t`Source`}
          <select
            value={activeSource?.id ?? 'all'}
            onChange={(event) => setSelectedProvider(event.target.value)}
            className="min-h-11 max-w-full rounded-md border border-noir-700 bg-noir-850 px-3 text-sm text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
          >
            <option value="all">
              {t`All sources`} ({galleries.length})
            </option>
            {sources.map((source) => (
              <option key={source.id} value={source.id}>
                {source.name} ({source.albums.length})
              </option>
            ))}
          </select>
        </label>
      )}
      <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 sm:gap-4 lg:grid-cols-4">
        {visibleAlbums.map(card)}
      </div>
    </section>
  );
}
