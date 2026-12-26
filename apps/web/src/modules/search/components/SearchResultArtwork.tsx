import React, { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useClientPolicy } from '../../../app/context/ClientPolicyProvider';
import PolicyImage from '../../../components/PolicyImage';
import { canonicalSceneQueryOptions } from '../../../platform/velvet/canonicalSceneQueries';
import { getCatalogEntityById } from '../../../platform/admin/catalogEntitiesApi';
import { queryKeys } from '../../../platform/query/keys';

/** Discovery hits carry their artwork on current servers. A hit from an older server carries
 * identity only, so its artwork resolves through the same detail cache as navigation, without
 * delaying search results or creating an original-media fallback. */
export default function SearchResultArtwork({
  id,
  kind,
  src,
  preview,
  resolved = false,
  className,
}: {
  id: string;
  kind: 'scene' | 'performer' | 'studio' | 'tag' | 'group';
  src?: string | null;
  preview?: React.ReactNode;
  /** The server answered this hit's card: no src means no artwork, never a detail read. */
  resolved?: boolean;
  className: string;
}) {
  const { imagesAllowed } = useClientPolicy();
  const enabled = imagesAllowed && !src && !resolved && Boolean(id);
  const scene = useQuery({
    ...canonicalSceneQueryOptions(id),
    enabled: enabled && kind === 'scene',
    staleTime: 60_000,
    retry: false,
  });
  const entity = useQuery({
    queryKey: queryKeys.catalogEntityById(id),
    queryFn: ({ signal }) => getCatalogEntityById(id, signal),
    enabled: enabled && kind !== 'scene',
    staleTime: 60_000,
    retry: false,
  });
  const artwork = kind === 'scene' ? scene.data : entity.data?.entity;
  const url = imagesAllowed
    ? src || (artwork?.artworkState === 'ready' ? artwork.artworkUrl : '')
    : '';
  // Load state belongs to one URL, so a replaced row starts over and a failed URL never retries.
  const [loadState, setLoadState] = useState<{ url: string; status: 'loaded' | 'error' } | null>(
    null
  );
  const status = loadState?.url === url ? loadState.status : 'loading';
  // The frame keeps the row's size and shape; only fit and corner classes carry to the image.
  const imageClasses = className
    .split(/\s+/)
    .filter((name) => name.startsWith('object-') || name.startsWith('rounded'))
    .join(' ');
  return (
    <div aria-hidden="true" className={`relative overflow-hidden ${className}`}>
      {url && status !== 'error' ? (
        <PolicyImage
          src={url}
          alt=""
          loading="lazy"
          onLoad={() => setLoadState({ url, status: 'loaded' })}
          onError={() => setLoadState({ url, status: 'error' })}
          className={`absolute inset-0 h-full w-full ${imageClasses} motion-allowed:transition-opacity motion-allowed:duration-200 ${
            status === 'loaded' ? 'opacity-100' : 'opacity-0'
          }`}
        />
      ) : null}
      {preview && (
        <span className="film-preview pointer-events-none absolute inset-0">{preview}</span>
      )}
    </div>
  );
}
