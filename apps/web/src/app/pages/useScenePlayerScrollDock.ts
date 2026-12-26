import { useCallback, useEffect, useRef, useState } from 'react';
import { useAppScrollSurface } from '../context/AppScrollSurfaceContext';
import {
  usePersistentMiniPlayer,
  usePersistentMiniPlayerActions,
} from '../context/PersistentMiniPlayerProvider';
import { isScrollDocked } from '../../utils/miniPlayerContinuity';

/** The slot counts as out of view below this visible share, and back in view from the next. */
export const SCROLL_DOCK_BELOW = 0.25;
export const SCROLL_UNDOCK_FROM = 0.5;
const THRESHOLDS = [0, SCROLL_DOCK_BELOW, SCROLL_UNDOCK_FROM, 0.75, 1];

interface ScenePlayerScrollDockOptions {
  /** The scene whose session the page holds; empty while the page has no handoff source. */
  sceneId: string;
  /** The page player's slot in the page. */
  slot: HTMLElement | null;
}

export interface ScenePlayerScrollDock {
  docked: boolean;
  /** The viewer closed the dock: playback pauses and it stays closed until the next play. */
  close: (video: HTMLVideoElement | null) => void;
}

/**
 * Scene page adapter for scroll docking. It reports whether the page player's
 * slot is mostly out of `<main>`'s scroll surface; Mini-Player Continuity decides whether that
 * docks (playing, not closed). The player itself never
 * moves or remounts, so docking keeps the same video, source and playback session.
 */
export function useScenePlayerScrollDock({
  sceneId,
  slot,
}: ScenePlayerScrollDockOptions): ScenePlayerScrollDock {
  const surface = useAppScrollSurface();
  const { session } = usePersistentMiniPlayer();
  const { reportPagePlayerOutOfView, closeScrollDock } = usePersistentMiniPlayerActions();
  const [slotOutOfView, setSlotOutOfView] = useState(false);
  const outOfViewRef = useRef(false);

  useEffect(() => {
    outOfViewRef.current = false;
    setSlotOutOfView(false);
    if (!slot || !surface || typeof IntersectionObserver === 'undefined') return undefined;
    const observer = new IntersectionObserver(
      (entries) => {
        const entry = entries[entries.length - 1];
        if (!entry) return;
        const ratio = entry.isIntersecting ? entry.intersectionRatio : 0;
        // Hysteresis: between the two thresholds the slot keeps its last state, so a slot
        // resting at the edge does not dock and undock as the page settles.
        const next =
          ratio < SCROLL_DOCK_BELOW
            ? true
            : ratio >= SCROLL_UNDOCK_FROM
              ? false
              : outOfViewRef.current;
        if (next === outOfViewRef.current) return;
        outOfViewRef.current = next;
        setSlotOutOfView(next);
      },
      { root: surface, threshold: THRESHOLDS }
    );
    observer.observe(slot);
    return () => observer.disconnect();
  }, [slot, surface]);

  // Reported whenever the page holds this scene's session, including a session that starts
  // (the first play) while the slot is already scrolled away. A hand-over ignores later reports.
  const held = Boolean(sceneId && session?.sceneId === sceneId && session.heldByScenePage);
  useEffect(() => {
    if (held) reportPagePlayerOutOfView(sceneId, slotOutOfView);
  }, [held, slotOutOfView, reportPagePlayerOutOfView, sceneId]);

  const close = useCallback(
    (video: HTMLVideoElement | null) => {
      if (!sceneId) return;
      closeScrollDock(sceneId);
      video?.pause();
    },
    [closeScrollDock, sceneId]
  );

  const docked = Boolean(sceneId) && isScrollDocked(session, sceneId);
  return { docked, close };
}
