import type { CatalogArtwork } from './generated';
import { useCallback, useState } from 'react';

/**
 * What a scene shows in its cover slot. A ready cover always
 * wins. While the server holds the cover for a metadata agent's
 * (`artworkWaiting`), the scene shows its backup still: a frame the server
 * picked from the scene's existing sprite, display-only and never the cover.
 * Without a backup URL it shows the neutral placeholder; nothing here asks
 * the server to make anything.
 */
export type SceneCoverDisplay =
  { kind: 'cover'; url: string } | { kind: 'backup'; url: string } | { kind: 'placeholder' };

export interface SceneCoverFields {
  artworkState?: string;
  artworkUrl?: string;
  artworkWaiting?: { backupUrl: string } | null;
}

/** Only the server's own versioned backup-still route is shown. */
export const BACKUP_STILL_URL =
  /^\/api\/v1\/libraries\/[a-zA-Z0-9-]+\/generated-assets\/[a-zA-Z0-9-]+\/backup-still(\?v=[A-Za-z0-9%._-]{1,128})?$/;

export const sceneCoverDisplay = (scene: SceneCoverFields): SceneCoverDisplay => {
  if (scene.artworkState === 'ready' && scene.artworkUrl) {
    return { kind: 'cover', url: scene.artworkUrl };
  }
  const backupUrl = scene.artworkWaiting?.backupUrl ?? '';
  if (BACKUP_STILL_URL.test(backupUrl)) {
    return { kind: 'backup', url: backupUrl };
  }
  return { kind: 'placeholder' };
};

/** The URL to show in the cover slot, or '' for the placeholder. */
export const sceneCoverDisplayUrl = (scene: SceneCoverFields): string => {
  const display = sceneCoverDisplay(scene);
  return display.kind === 'placeholder' ? '' : display.url;
};

/**
 * A cover slot's display for a scene (the card, the scene page's poster, the player's poster): a
 * backup still that fails to load gives way to the placeholder. Cards can ask for the same
 * fallback for covers. A new URL is tried afresh.
 */
export function useSceneCoverDisplay(
  scene: SceneCoverFields,
  { fallbackOnCoverError = false }: { fallbackOnCoverError?: boolean } = {}
): {
  display: SceneCoverDisplay;
  onError: () => void;
} {
  const [failed, setFailed] = useState('');
  const offered = sceneCoverDisplay(scene);
  const url =
    offered.kind === 'backup' || (offered.kind === 'cover' && fallbackOnCoverError)
      ? offered.url
      : '';
  const display: SceneCoverDisplay = url && url === failed ? { kind: 'placeholder' } : offered;
  const onError = useCallback(() => {
    if (url) setFailed(url);
  }, [url]);
  return { display, onError };
}

// Older servers send a shared cover list. TMDB supplies posters and backdrops
// in this list, while an unrecognized source may also supply video stills.
export function tmdbFilmArt(item: { source: string; width: number; height: number }) {
  if (
    !/^(?:plugin-)?tmdb(?:-\d+)?$/.test(item.source) ||
    !(item.width > 0 && item.height > 0) ||
    item.width === item.height
  )
    return undefined;
  return item.height > item.width ? 'poster' : 'backdrop';
}

// Wide players and landscape cards can use an alternate. Keep manual artwork intact.
export function filmBackdrop(
  contentType: string | undefined,
  artwork?: Pick<CatalogArtwork, 'recipeVersion' | 'candidates' | 'framing'>,
  desired: 'poster' | 'backdrop' = 'backdrop'
) {
  if (
    contentType !== 'film' ||
    artwork?.recipeVersion !== 'provider-scene-cover-v1' ||
    artwork.framing
  )
    return '';
  const selected = artwork.candidates?.find((item) => item.selected && item.status === 'ready');
  if (!selected || !tmdbFilmArt(selected)) return '';
  if (tmdbFilmArt(selected) === desired) return selected.url ?? '';
  return (
    artwork.candidates?.find(
      (item) =>
        !item.selected &&
        item.source === selected.source &&
        item.status === 'ready' &&
        tmdbFilmArt(item) === desired &&
        item.url
    )?.url ?? ''
  );
}
