import { useEffect, useRef } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { prefetchPlaybackPlayer } from '../components/playerChunks';
import { prepareBrowserPlaybackRequest } from '../platform/velvet/browserPlayback';
import { warmPlaybackSession } from '../platform/velvet/playbackSessions';
import { getCanonicalScene } from '../platform/velvet/canonicalScenesSdk';
import { queryKeys } from '../platform/query/keys';
import {
  canonicalPlaybackOptions,
  selectCanonicalPlayback,
} from '../platform/velvet/canonicalPlaybackSelection';

const isPageVisible = () => document.visibilityState !== 'hidden';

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
        if (version !== intent.current || !isPageVisible() || !selected) return;
        // The same probe the player runs, so the player reuses this session.
        const request = await prepareBrowserPlaybackRequest(
          selected.edition.id,
          selected.presentation.id,
          undefined,
          { source: selected }
        );
        if (version !== intent.current || !isPageVisible()) return;
        warmPlaybackSession(sceneId, request);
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
