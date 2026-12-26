// @vitest-environment node
import { describe, expect, it } from 'vitest';

import {
  createMiniPlayerContinuityRuntime,
  createMiniPlayerContinuityState,
  getMiniPlayerSceneRouteId,
  getMiniPlayerRestoreSnapshot,
  getMiniPlayerDockCornerForPoint,
  isScrollDocked,
  reduceMiniPlayerContinuity,
  shouldShowMiniPlayerOverlay,
} from '../miniPlayerContinuity';

const baseSession = {
  sceneId: 'scene-1',
  src: '/media/scene-1.mp4',
  textTracks: [],
  currentTime: 42,
  isPlaying: true,
  dockCorner: 'bottom-right' as const,
};

describe('miniPlayerContinuity', () => {
  it('clears continuity when navigating to a different scene', () => {
    const state = reduceMiniPlayerContinuity(createMiniPlayerContinuityState(), {
      type: 'activate-session',
      session: baseSession,
    }).state;

    const result = reduceMiniPlayerContinuity(state, {
      type: 'route-changed',
      route: { pathname: '/scene/scene-2' },
    });

    expect(result.state.session).toBeNull();
  });

  it('keeps continuity when route changes stay on the same scene or non-scene browse paths', () => {
    const state = reduceMiniPlayerContinuity(createMiniPlayerContinuityState(), {
      type: 'activate-session',
      session: baseSession,
    }).state;

    expect(
      reduceMiniPlayerContinuity(state, {
        type: 'route-changed',
        route: { pathname: '/scene/scene-1' },
      }).state.session?.sceneId
    ).toBe('scene-1');

    expect(
      reduceMiniPlayerContinuity(state, {
        type: 'route-changed',
        route: { pathname: '/performers' },
      }).state.session?.sceneId
    ).toBe('scene-1');

    expect(getMiniPlayerSceneRouteId({ pathname: '/scene/scene-2' })).toBe('scene-2');
    expect(getMiniPlayerSceneRouteId({ pathname: '/performers' })).toBeNull();
  });

  it('suppresses the overlay immediately after restoring to the main player', () => {
    const state = reduceMiniPlayerContinuity(createMiniPlayerContinuityState(), {
      type: 'activate-session',
      session: { ...baseSession, suppressOverlayOnScene: true },
    }).state;

    expect(shouldShowMiniPlayerOverlay(state.session, '/scene/scene-1')).toBe(false);
    expect(shouldShowMiniPlayerOverlay(state.session, '/performers')).toBe(true);
  });

  it('shows the mini player only after the scene page hands over its live position', () => {
    // The page player opened the session when it started playing at 0:00.
    const held = reduceMiniPlayerContinuity(createMiniPlayerContinuityState(), {
      type: 'activate-session',
      session: {
        ...baseSession,
        currentTime: 0,
        suppressOverlayOnScene: true,
        heldByScenePage: true,
      },
    }).state;
    // The address changes before the page leaves: its player still plays the session.
    expect(shouldShowMiniPlayerOverlay(held.session, '/performers')).toBe(false);

    const otherScene = reduceMiniPlayerContinuity(held, {
      type: 'hand-over-from-scene-page',
      sceneId: 'scene-2',
      playbackFacts: { currentTime: 95, paused: false, ended: false },
    }).state;
    expect(otherScene).toBe(held);

    const handedOver = reduceMiniPlayerContinuity(held, {
      type: 'hand-over-from-scene-page',
      sceneId: 'scene-1',
      playbackFacts: { currentTime: 95, paused: false, ended: false },
    }).state;
    expect(handedOver.session).toMatchObject({ currentTime: 95, isPlaying: true });
    expect(handedOver.session?.heldByScenePage).toBeUndefined();
    expect(shouldShowMiniPlayerOverlay(handedOver.session, '/performers')).toBe(true);
    // Suppression on the scene's own page is unchanged.
    expect(shouldShowMiniPlayerOverlay(handedOver.session, '/scene/scene-1')).toBe(false);
  });

  it('keeps the session position when the hand-over sees a torn-down element', () => {
    const held = reduceMiniPlayerContinuity(createMiniPlayerContinuityState(), {
      type: 'activate-session',
      session: { ...baseSession, heldByScenePage: true },
    }).state;

    const result = reduceMiniPlayerContinuity(held, {
      type: 'hand-over-from-scene-page',
      sceneId: 'scene-1',
      playbackFacts: { currentTime: 0, paused: true, ended: false },
    }).state;

    expect(result.session).toMatchObject({ currentTime: 42, isPlaying: true });
    expect(shouldShowMiniPlayerOverlay(result.session, '/performers')).toBe(true);
  });

  it('docks the held page player while it plays out of view, and keeps the rules of the dock', () => {
    const reduce = (
      state: ReturnType<typeof createMiniPlayerContinuityState>,
      event: Parameters<typeof reduceMiniPlayerContinuity>[1]
    ) => reduceMiniPlayerContinuity(state, event).state;
    const pageSession = { ...baseSession, suppressOverlayOnScene: true, heldByScenePage: true };
    let state = reduce(createMiniPlayerContinuityState(), {
      type: 'activate-session',
      session: { ...pageSession, isPlaying: false },
    });

    // Paused playback does not dock.
    state = reduce(state, { type: 'page-player-visibility', sceneId: 'scene-1', outOfView: true });
    expect(isScrollDocked(state.session, 'scene-1')).toBe(false);
    // Playing while out of view docks; the browse-away overlay stays hidden (one player).
    state = reduce(state, { type: 'activate-session', session: pageSession });
    expect(isScrollDocked(state.session, 'scene-1')).toBe(true);
    expect(shouldShowMiniPlayerOverlay(state.session, '/scene/scene-1')).toBe(false);
    // Pausing keeps the dock up.
    state = reduce(state, { type: 'update-playback-state', sceneId: 'scene-1', isPlaying: false });
    expect(isScrollDocked(state.session, 'scene-1')).toBe(true);
    // Back in view undocks.
    state = reduce(state, { type: 'page-player-visibility', sceneId: 'scene-1', outOfView: false });
    expect(isScrollDocked(state.session, 'scene-1')).toBe(false);

    // Closing stays closed until the next play.
    state = reduce(state, { type: 'activate-session', session: pageSession });
    state = reduce(state, { type: 'page-player-visibility', sceneId: 'scene-1', outOfView: true });
    expect(isScrollDocked(state.session, 'scene-1')).toBe(true);
    state = reduce(state, { type: 'close-scroll-dock', sceneId: 'scene-1' });
    state = reduce(state, { type: 'update-playback-state', sceneId: 'scene-1', isPlaying: false });
    expect(isScrollDocked(state.session, 'scene-1')).toBe(false);
    state = reduce(state, { type: 'page-player-visibility', sceneId: 'scene-1', outOfView: false });
    state = reduce(state, { type: 'page-player-visibility', sceneId: 'scene-1', outOfView: true });
    expect(isScrollDocked(state.session, 'scene-1')).toBe(false);
    state = reduce(state, { type: 'activate-session', session: pageSession });
    expect(isScrollDocked(state.session, 'scene-1')).toBe(true);
    expect(isScrollDocked(state.session, 'scene-2')).toBe(false);

    // Browsing away hands the session over: no scroll dock, the persistent mini player shows.
    state = reduce(state, {
      type: 'hand-over-from-scene-page',
      sceneId: 'scene-1',
      playbackFacts: { currentTime: 80, paused: false, ended: false },
    });
    expect(state.session).not.toHaveProperty('scrollDocked');
    expect(state.session).not.toHaveProperty('pagePlayerOutOfView');
    expect(state.session?.currentTime).toBe(80);
    expect(shouldShowMiniPlayerOverlay(state.session, '/performers')).toBe(true);
    // A session the page no longer holds ignores late visibility reports.
    expect(
      reduce(state, { type: 'page-player-visibility', sceneId: 'scene-1', outOfView: true })
    ).toBe(state);
  });

  it('keeps a closed scroll dock closed until the next play, even if playback goes on', () => {
    const reduce = (
      state: ReturnType<typeof createMiniPlayerContinuityState>,
      event: Parameters<typeof reduceMiniPlayerContinuity>[1]
    ) => reduceMiniPlayerContinuity(state, event).state;
    const pageSession = { ...baseSession, suppressOverlayOnScene: true, heldByScenePage: true };
    let state = reduce(createMiniPlayerContinuityState(), {
      type: 'activate-session',
      session: pageSession,
    });
    state = reduce(state, { type: 'page-player-visibility', sceneId: 'scene-1', outOfView: true });
    state = reduce(state, { type: 'close-scroll-dock', sceneId: 'scene-1' });
    // No pause reached the session (the page could not pause its player).
    expect(state.session?.isPlaying).toBe(true);
    state = reduce(state, { type: 'page-player-visibility', sceneId: 'scene-1', outOfView: false });
    state = reduce(state, { type: 'page-player-visibility', sceneId: 'scene-1', outOfView: true });
    expect(isScrollDocked(state.session, 'scene-1')).toBe(false);

    state = reduce(state, { type: 'activate-session', session: pageSession });
    expect(isScrollDocked(state.session, 'scene-1')).toBe(true);
  });

  it('preserves dock corner and size as session continuity state', () => {
    const withDock = reduceMiniPlayerContinuity(createMiniPlayerContinuityState(), {
      type: 'activate-session',
      session: {
        ...baseSession,
        dockCorner: 'top-left',
        dockSize: { width: 420 },
      },
    }).state;

    const result = reduceMiniPlayerContinuity(withDock, {
      type: 'activate-session',
      session: { ...baseSession, currentTime: 55 },
    });

    expect(result.state.session?.dockCorner).toBe('top-left');
    expect(result.state.session?.dockSize).toEqual({ width: 420 });
  });

  it('accepts raw video element snapshots only as restore handoff input', () => {
    const snapshot = getMiniPlayerRestoreSnapshot(baseSession, {
      currentTime: 0,
      paused: true,
      ended: false,
    });

    expect(snapshot).toEqual({
      sceneId: 'scene-1',
      currentTime: 42,
      isPlaying: false,
    });
  });

  it('prepares restore handoff from playback facts through the continuity interface', () => {
    const state = reduceMiniPlayerContinuity(createMiniPlayerContinuityState(), {
      type: 'activate-session',
      session: baseSession,
    }).state;

    const result = reduceMiniPlayerContinuity(state, {
      type: 'prepare-restore-from-playback-facts',
      sceneId: 'scene-1',
      playbackFacts: {
        currentTime: 84,
        paused: false,
        ended: false,
      },
    });

    expect(result.state.session).toBeNull();
    expect(result.state.restoreState).toEqual({
      sceneId: 'scene-1',
      currentTime: 84,
      isPlaying: true,
    });
  });

  it('carries a kept saved resume position through both restore paths', () => {
    const state = reduceMiniPlayerContinuity(createMiniPlayerContinuityState(), {
      type: 'activate-session',
      session: { ...baseSession, keepSavedResume: true },
    }).state;

    const fromFacts = reduceMiniPlayerContinuity(state, {
      type: 'prepare-restore-from-playback-facts',
      sceneId: 'scene-1',
      playbackFacts: { currentTime: 84, paused: false, ended: false },
    });
    const fromSession = reduceMiniPlayerContinuity(state, { type: 'prepare-restore' });

    expect(fromFacts.state.restoreState).toMatchObject({ keepSavedResume: true });
    expect(fromSession.state.restoreState).toMatchObject({ keepSavedResume: true });
  });

  it('keeps restore handoff scene-specific and resilient to teardown resets', () => {
    const state = reduceMiniPlayerContinuity(createMiniPlayerContinuityState(), {
      type: 'activate-session',
      session: baseSession,
    }).state;

    const wrongScene = reduceMiniPlayerContinuity(state, {
      type: 'prepare-restore-from-playback-facts',
      sceneId: 'scene-2',
      playbackFacts: {
        currentTime: 84,
        paused: false,
        ended: false,
      },
    });

    const teardownReset = reduceMiniPlayerContinuity(state, {
      type: 'prepare-restore-from-playback-facts',
      sceneId: 'scene-1',
      playbackFacts: {
        currentTime: 0,
        paused: true,
        ended: false,
      },
    });

    expect(wrongScene.state).toBe(state);
    expect(teardownReset.state.session).toBeNull();
    expect(teardownReset.state.restoreState).toEqual({
      sceneId: 'scene-1',
      currentTime: 42,
      isPlaying: false,
    });
  });

  it('owns dock quadrant and size through the continuity interface', () => {
    const state = reduceMiniPlayerContinuity(createMiniPlayerContinuityState(), {
      type: 'activate-session',
      session: baseSession,
    }).state;

    const moved = reduceMiniPlayerContinuity(state, {
      type: 'set-dock-corner',
      sceneId: 'scene-1',
      corner: 'top-left',
    }).state;
    const resized = reduceMiniPlayerContinuity(moved, {
      type: 'set-dock-size',
      sceneId: 'scene-1',
      size: { width: 520 },
    }).state;
    const wrongSceneCorner = reduceMiniPlayerContinuity(resized, {
      type: 'set-dock-corner',
      sceneId: 'scene-2',
      corner: 'bottom-left',
    }).state;

    expect(moved.session?.dockCorner).toBe('top-left');
    expect(resized.session?.dockSize).toEqual({ width: 520 });
    expect(wrongSceneCorner).toBe(resized);
  });

  it.each([
    [100, 100, 'top-left'],
    [900, 100, 'top-right'],
    [100, 700, 'bottom-left'],
    [900, 700, 'bottom-right'],
  ] as const)('maps viewport point (%s, %s) to %s', (x, y, expected) => {
    expect(getMiniPlayerDockCornerForPoint(x, y, 1000, 800)).toBe(expected);
  });

  it('offers a runtime seam for Provider and route adapters', () => {
    const runtime = createMiniPlayerContinuityRuntime<typeof baseSession>();
    const states: unknown[] = [];
    const unsubscribe = runtime.subscribe((state) => states.push(state));

    const next = runtime.dispatch({ type: 'activate-session', session: baseSession });
    runtime.dispatch({ type: 'update-playback', sceneId: 'scene-1', currentTime: 75 });
    unsubscribe();
    runtime.dispatch({ type: 'clear-session' });

    expect(next.session?.sceneId).toBe('scene-1');
    expect(runtime.getState().session).toBeNull();
    expect(states).toHaveLength(2);
  });
});
