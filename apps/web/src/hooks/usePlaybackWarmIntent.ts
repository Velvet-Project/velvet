import { useEffect, useRef } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { prefetchPlaybackPlayer } from '../components/playerChunks';
import { getCanonicalScene } from '../platform/velvet/canonicalScenesSdk';
import { queryKeys } from '../platform/query/keys';
import {
  canonicalPlaybackOptions,
  selectCanonicalPlayback,
} from '../platform/velvet/canonicalPlaybackSelection';

const isPageVisible = () => document.visibilityState !== 'hidden';
// The session code ships with the player; cards load it only once a dwell starts warming.
const loadPlaybackSource = () => import('./useCanonicalPlaybackSource');

export function usePlaybackWarmIntent(sceneId: string) {
  const queryClient = useQueryClient();
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const intent = useRef(0);
  const cancel = () => {
    intent.current += 1;
    clearTimeout(timer.current);
    timer.current = undefined;
  };
  const dwell = () => {
    if (timer.current) return;
    const version = ++intent.current;
    timer.current = setTimeout(async () => {
      timer.current = undefined;
      if (!isPageVisible()) return;
      // Same pre-intent signal as HLS warming: fetch the player code alongside the
      // playback session so play-to-first-frame does not wait on the lazy chunk.
      prefetchPlaybackPlayer();
      // Fetched alongside the scene, so the probe is ready when the scene is.
      const playbackSource = loadPlaybackSource();
      playbackSource.catch(() => undefined);
      try {
        const scene = await queryClient.fetchQuery({
          queryKey: queryKeys.canonicalScene(sceneId),
          queryFn: ({ signal }) => getCanonicalScene(sceneId, signal),
          staleTime: 30_000,
        });
        const surfaceMode = window.localStorage.getItem('surfaceMode');
        const selected = selectCanonicalPlayback(
          canonicalPlaybackOptions(scene),
          undefined,
          surfaceMode === 'vr' ? 'immersive' : 'flat'
        );
        const stillWanted = () => version === intent.current && isPageVisible();
        if (!stillWanted() || !selected) return;
        const { warmPlaybackSource } = await playbackSource;
        if (stillWanted()) await warmPlaybackSource(sceneId, selected, stillWanted);
      } catch {
        // Speculation is best-effort; opening the scene uses normal error handling.
      }
    }, 250);
  };
  useEffect(() => cancel, [sceneId]);
  return {
    onMouseEnter: dwell,
    onMouseLeave: cancel,
    onFocus: dwell,
    onBlur: cancel,
    onTouchStart: dwell,
    onTouchEnd: cancel,
    onTouchCancel: cancel,
    onTouchMove: cancel,
  };
}
