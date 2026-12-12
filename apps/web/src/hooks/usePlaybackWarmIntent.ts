import { useEffect, useRef } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { prefetchPlaybackPlayer } from '../components/playerChunks';
import { canonicalSceneQueryOptions } from '../platform/velvet/canonicalSceneQueries';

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
    const connection = (navigator as Navigator & { connection?: { saveData?: boolean } })
      .connection;
    if (timer.current || connection?.saveData || !navigator.onLine) return;
    const version = ++intent.current;
    timer.current = setTimeout(async () => {
      timer.current = undefined;
      if (!isPageVisible()) return;
      // Same pre-intent signal as HLS warming: fetch the player code alongside the
      // playback session so play-to-first-frame does not wait on the lazy chunk.
      prefetchPlaybackPlayer();
      // Fetched alongside the scene, so the probe is ready when the scene is.
      try {
        const [{ warmScenePlayback }, scene] = await Promise.all([
          loadPlaybackSource(),
          queryClient.fetchQuery({
            ...canonicalSceneQueryOptions(sceneId),
            staleTime: 30_000,
            retry: false,
          }),
        ]);
        const stillWanted = () => version === intent.current && isPageVisible();
        if (stillWanted()) await warmScenePlayback(sceneId, scene, stillWanted);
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
