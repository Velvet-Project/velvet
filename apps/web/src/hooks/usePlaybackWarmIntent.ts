import { captureAccount, accountCurrent } from '../modules/user-data/accountState';
import type { CanonicalScene } from '../platform/velvet/canonicalScenesSdk';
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

// Both dialog.close() and the fallback focus() can synchronously fire focus on the poster.
const restoringFocus = new WeakSet<Element>();
export function restoreClipFocus(dialog: HTMLDialogElement, opener: Element | null) {
  if (opener) restoringFocus.add(opener);
  try {
    dialog.close?.();
    if (opener instanceof HTMLElement && opener.isConnected) opener.focus({ preventScroll: true });
  } finally {
    if (opener) restoringFocus.delete(opener);
  }
}

export function usePlaybackWarmIntent(
  sceneId: string,
  resume?: PlaybackProgress,
  clip?: { libraryId: string; renditionId?: string },
  onWarmDetail?: (scene: CanonicalScene) => void,
  libraryId?: string
) {
  const queryClient = useQueryClient();
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const intent = useRef(0);
  const pending = useRef<AbortController | null>(null);
  const focused = useRef<Element | null>(null);
  const scrollListener = useRef<(() => void) | null>(null);
  const cancel = useCallback(function cancel() {
    if (scrollListener.current)
      document.removeEventListener('scroll', scrollListener.current, true);
    scrollListener.current = null;
    focused.current = null;
    document.removeEventListener('wheel', cancel, true);
    intent.current += 1;
    pending.current?.abort();
    pending.current = null;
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
    if (scrollListener.current || !canWarm()) return;
    // Virtual grids can adjust scroll after focus settles. Preserve that intent
    // only while the same link still owns focus and its center is unobscured.
    // A wheel gesture, touch move, blur or offscreen card still cancels.
    const onScroll = () => {
      const link = focused.current;
      if (link && document.activeElement === link) {
        const rect = link.getBoundingClientRect();
        const x = rect.left + rect.width / 2;
        const y = rect.top + rect.height / 2;
        if (
          x >= 0 &&
          x < innerWidth &&
          y >= 0 &&
          y < innerHeight &&
          link.contains(document.elementFromPoint(x, y))
        )
          return;
      }
      cancel();
    };
    scrollListener.current = onScroll;
    document.addEventListener('scroll', onScroll, true);
    document.addEventListener('wheel', cancel, { capture: true, passive: true });
    const version = ++intent.current;
    const account = captureAccount();
    timer.current = setTimeout(async () => {
      timer.current = undefined;
      if (!canWarm()) {
        cancel();
        return;
      }
      // Same pre-intent signal as HLS warming: fetch the player code alongside the
      // playback session so play-to-first-frame does not wait on the lazy chunk.
      prefetchPlaybackPlayer();
      // Fetched alongside the scene, so the probe is ready when the scene is.
      try {
        const [{ warmScenePlayback, warmClipPlayback }, scene] = await Promise.all([
          loadPlaybackSource(),
          fetchDetail(),
        ]);
        const stillWanted = () =>
          version === intent.current &&
          canWarm() &&
          !account.signal.aborted &&
          accountCurrent(account);
        if (!stillWanted()) return;
        if (onWarmDetail && scene.id === sceneId) onWarmDetail(scene);
        if (clip) {
          if (!account.settled) return;
          const controller = new AbortController();
          pending.current = controller;
          try {
            await warmClipPlayback(sceneId, scene, clip, account, controller.signal, stillWanted);
          } finally {
            if (pending.current === controller) pending.current = null;
          }
        } else {
          await warmScenePlayback(sceneId, scene, stillWanted, resume);
        }
      } catch {
        // Speculation is best-effort; opening the scene uses normal error handling.
      } finally {
        if (scrollListener.current === onScroll) cancel();
      }
    }, 250);
  };
  useEffect(() => cancel, [cancel, sceneId, clip?.libraryId, clip?.renditionId]);
  // Start device probes and detail loading together on press. The player
  // still owns the session and uses its authoritative resume position.
  const activate = (event: React.MouseEvent, opening = false) => {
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
    // Only a committed title click reads personal progress. A press may
    // still become a drag, and the clip dialog owns its own handoff.
    if (opening && !clip && libraryId && !event.defaultPrevented) {
      const account = captureAccount();
      if (account.settled)
        void import('../modules/playback/primeSceneResume')
          .then(({ primeSceneResume }) =>
            primeSceneResume(queryClient, account, libraryId, sceneId)
          )
          .catch(() => undefined);
    }
    const detail = fetchDetail();
    const capabilities = import('../platform/velvet/browserPlayback');
    void Promise.all([
      detail,
      capabilities,
      import('../platform/velvet/canonicalPlaybackSelection'),
    ])
      .then(([scene, browser, selection]) => {
        const source = clip
          ? selection.selectClipPlayback(scene, clip.renditionId)
          : selection.selectCanonicalPlayback(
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
    onClickCapture: (event: React.MouseEvent) => activate(event, true),
    onMouseEnter: dwell,
    onMouseLeave: cancel,
    onFocus: (event: React.FocusEvent) => {
      if (restoringFocus.has(event.currentTarget)) return;
      focused.current = event.currentTarget;
      dwell();
    },
    onBlur: cancel,
    onTouchStart: dwell,
    onTouchEnd: cancel,
    onTouchCancel: cancel,
    onTouchMove: cancel,
  };
}
