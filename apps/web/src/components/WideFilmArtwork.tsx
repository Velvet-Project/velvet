import React, { useEffect, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { t } from '@lingui/core/macro';
import { queryKeys } from '../platform/query/keys';
import { catalogArtworkQuery, sceneCoverTarget } from '../platform/velvet/catalogArtworkQueries';
import type { CanonicalSceneListItem } from '../platform/velvet/canonicalScenesSdk';
import {
  GENERATED_CONTENT_URL,
  readGeneratedThumbnailTimeline,
} from '../platform/velvet/generatedAssetContent';
import { filmBackdrop, tmdbFilmArt } from '../platform/velvet/sceneCoverDisplay';
import { observeArtwork } from './observeArtwork';
import PolicyImage from './PolicyImage';

export default function WideFilmArtwork({
  scene,
  wide,
  failedCover,
  children,
}: {
  scene: CanonicalSceneListItem;
  wide: boolean;
  failedCover?: boolean;
  children: React.ReactNode;
}) {
  const slot = useRef<HTMLSpanElement>(null);
  const [visible, setVisible] = useState(false);
  const [failedBackdrop, setFailedBackdrop] = useState('');
  const [failedStill, setFailedStill] = useState('');
  useEffect(() => {
    if (slot.current) return observeArtwork(slot.current, () => setVisible(true));
  }, []);
  const { libraryId, id, artworkUrl, scrubberUrl } = scene;
  const inLibrary = (url: string) =>
    GENERATED_CONTENT_URL.test(url) &&
    url.startsWith(`/api/v1/libraries/${libraryId}/generated-assets/`);
  // Share detail-page reads without polling pending artwork from every rail card.
  const options = { retry: false, refetchOnWindowFocus: false, staleTime: 300000 };
  const { data: art } = useQuery({
    ...catalogArtworkQuery(visible && artworkUrl ? sceneCoverTarget(libraryId, id) : null, 'low'),
    ...options,
    refetchInterval: false,
  });
  const current =
    art?.libraryId === libraryId &&
    art.targetId === id &&
    art.url === artworkUrl &&
    !art.framing &&
    art.recipeVersion === 'provider-scene-cover-v1'
      ? art
      : undefined;
  const selected = current?.candidates?.find((item) => item.selected && item.status === 'ready');
  const poster = wide && selected && tmdbFilmArt(selected) === 'poster';
  const missing = wide && (!artworkUrl || (failedCover && art && !art.framing));
  const preferred = filmBackdrop(scene.contentType, current, wide ? 'backdrop' : 'poster');
  const backdrop =
    preferred !== artworkUrl && inLibrary(preferred) && preferred !== failedBackdrop
      ? preferred
      : '';
  const timeline =
    visible &&
    (poster || missing) &&
    !backdrop &&
    !scene.isVr &&
    scene.scrubberState === 'ready' &&
    scrubberUrl &&
    inLibrary(scrubberUrl)
      ? scrubberUrl
      : '';
  const { data: cues } = useQuery({
    ...options,
    queryKey: queryKeys.sceneCardTimeline(timeline),
    queryFn: ({ signal }) => readGeneratedThumbnailTimeline(timeline, signal),
    enabled: !!timeline,
  });
  const sprite = timeline && cues?.[0]?.url;
  const still = sprite && inLibrary(sprite) ? sprite.replace(/\/content$/, '/backup-still') : '';
  const src = backdrop || (still !== failedStill ? still : '');
  return (
    <span
      ref={slot}
      data-artwork-issue={
        failedCover
          ? 'broken-cover'
          : failedBackdrop
            ? 'broken-alternate'
            : missing
              ? 'missing-cover'
              : poster && !backdrop
                ? 'missing-backdrop'
                : undefined
      }
      className="relative block h-full w-full overflow-hidden"
    >
      {src ? (
        <PolicyImage
          key={src}
          src={src}
          allowed
          alt={backdrop ? t`${scene.title} cover` : t`${scene.title} still`}
          data-cover={backdrop ? (wide ? 'backdrop' : 'poster') : 'backup'}
          decoding="async"
          className="h-full w-full object-cover transition-transform duration-200 group-hover:scale-[1.02] motion-reduced:transition-none"
          onError={() => (backdrop ? setFailedBackdrop(src) : setFailedStill(src))}
        />
      ) : (
        <>
          {poster && (
            <PolicyImage
              allowed
              alt=""
              aria-hidden="true"
              src={artworkUrl}
              className="absolute inset-0 h-full w-full scale-110 object-cover opacity-40 blur-xl"
            />
          )}
          <span
            className={
              wide && selected && selected.width > selected.height
                ? 'relative block h-full w-full transition-transform duration-200 group-hover:scale-[1.02] motion-reduced:transition-none'
                : 'relative block h-full w-full'
            }
          >
            {children}
          </span>
        </>
      )}
    </span>
  );
}
