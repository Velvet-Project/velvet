import type { PlaybackProgress } from './playbackProgressStore';
import { useCallback, useEffect, useRef } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { prefetchPlaybackPlayer } from '../components/playerChunks';
import { canonicalSceneQueryOptions } from '../platform/velvet/canonicalSceneQueries';

const isPageVisible = () => document.visibilityState !== 'hidden';
const canWarm = () => {
  const connection = (navigator as Navigator & { connection?: { saveData?: boolean } }).connection;
  return navigator.onLine && !connection?.saveData && isPageVisible();
};
// The session code ships with the player; cards load it only once a dwell starts warming.
const loadPlaybackSource = () => import('./useCanonicalPlaybackSource');

export function usePlaybackWarmIntent(
  sceneId: string,
  resume?: PlaybackProgress,
  mode: 'detail' | 'session' = 'session'
) {
  const queryClient = useQueryClient();
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const intent = useRef(0);
  const cancel = useCallback(function cancel() {
    document.removeEventListener('scroll', cancel, true);
    intent.current += 1;
    clearTimeout(timer.current);
    timer.current = undefined;
  }, []);
  const fetchDetail = () =>
    queryClient.fetchQuery({
      ...canonicalSceneQueryOptions(sceneId),
      staleTime: 30_000,
      retry: false,
    });
  const dwell = () => {
    if (timer.current || !canWarm()) return;
    document.addEventListener('scroll', cancel, true);
    const version = ++intent.current;
    timer.current = setTimeout(async () => {
      timer.current = undefined;
      if (!canWarm()) return;
      // Same pre-intent signal as HLS warming: fetch the player code alongside the
      // playback session so play-to-first-frame does not wait on the lazy chunk.
      prefetchPlaybackPlayer();
      // Fetched alongside the scene, so the probe is ready when the scene is.
      try {
        // The vertical viewer owns resume and playback. Returning focus to
        // its poster must not start a second session from the beginning.
        if (mode === 'detail') {
          await fetchDetail();
          return;
        }
        const [{ warmScenePlayback }, scene] = await Promise.all([
          loadPlaybackSource(),
          fetchDetail(),
        ]);
        const stillWanted = () => version === intent.current && canWarm();
        if (stillWanted()) await warmScenePlayback(sceneId, scene, stillWanted, resume);
      } catch {
        // Speculation is best-effort; opening the scene uses normal error handling.
      }
    }, 250);
  };
  useEffect(() => cancel, [cancel, sceneId, mode]);
  // Start device probes and detail loading together on press. The player
  // still owns the session and uses its authoritative resume position.
  const activate = (event: React.MouseEvent) => {
    if (
      !canWarm() ||
      event.button ||
      event.metaKey ||
      event.ctrlKey ||
      event.shiftKey ||
      event.altKey
    )
      return;
    cancel();
    prefetchPlaybackPlayer();
    const detail = fetchDetail();
    const capabilities = import('../platform/velvet/browserPlayback');
    void Promise.all([
      detail,
      capabilities,
      import('../platform/velvet/canonicalPlaybackSelection'),
    ])
      .then(([scene, browser, selection]) => {
        const source = selection.selectCanonicalPlayback(
          selection.canonicalPlaybackOptions(scene),
          undefined,
          window.localStorage.getItem('surfaceMode') === 'vr' ? 'immersive' : 'flat'
        );
        if (source) return browser.probeDirectPlay(source);
      })
      .catch(() => undefined);
    void capabilities
      .then((browser) => Promise.all([browser.probeHdrFormats(), browser.probeHevcDecodeLevel()]))
      .catch(() => undefined);
  };
  return {
    // Touch-down can be the start of a scroll. Touch dwell and click already
    // handle stationary holds and quick taps without speculating on a swipe.
    onPointerDown: (event: React.PointerEvent) => {
      if (event.pointerType !== 'touch') activate(event);
    },
    onClickCapture: activate,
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
