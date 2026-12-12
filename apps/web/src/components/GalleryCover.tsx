import React, { useState } from 'react';
import { PhotoIcon } from '@heroicons/react/24/outline';
import { galleryCoverUrl } from '../modules/artwork/catalogArtwork';
import type { CatalogGallery } from '../platform/velvet/imageGallerySdk';
import PolicyImage from './PolicyImage';

interface Props {
  gallery: CatalogGallery;
  imagesAllowed: boolean;
  hero?: boolean;
}

export default function GalleryCover({ gallery, imagesAllowed, hero = false }: Props) {
  const [failed, setFailed] = useState<Set<string>>(() => new Set());
  // Don't turn a storage outage into a request for every photo in a large album.
  const src = failed.size < 5 ? galleryCoverUrl(gallery, imagesAllowed, failed) : '';
  if (!src) {
    return hero ? null : <PhotoIcon className="h-9 w-9 text-pearl-600" aria-hidden="true" />;
  }
  const photo = (
    <PolicyImage
      key={src}
      src={src}
      allowed={imagesAllowed}
      alt={hero ? gallery.name : ''}
      loading={hero ? 'eager' : 'lazy'}
      className="relative h-full w-full object-contain"
      onError={() => setFailed((previous) => new Set(previous).add(src))}
    />
  );
  if (!hero) return photo;
  return (
    <div className="relative isolate mb-4 h-[clamp(12rem,36svh,26rem)] overflow-hidden rounded-xl bg-noir-900">
      <PolicyImage
        src={src}
        allowed={imagesAllowed}
        alt=""
        aria-hidden="true"
        className="pointer-events-none absolute inset-0 h-full w-full scale-110 object-cover opacity-40 blur-2xl"
      />
      {photo}
    </div>
  );
}
