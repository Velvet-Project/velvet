import type { CoreResumeProtection } from '../modules/playback/coreResumeProtection';
export type MiniPlayerDockCorner = 'bottom-right' | 'bottom-left' | 'top-right' | 'top-left';

export interface MiniPlayerDockSize {
  width: number;
}

export interface MiniPlayerContinuitySession {
  sceneId: string;
  currentTime: number;
  isPlaying: boolean;
  dockCorner: MiniPlayerDockCorner;
  dockSize?: MiniPlayerDockSize;
  suppressOverlayOnScene?: boolean;
  /**
   * The scene page's own player still plays this session. A navigation shows its new address
   * before the page leaves, so the mini player waits until the page hands playback over with
   * its live position ('hand-over-from-scene-page'); started earlier, it would start from where
   * the session opened and play alongside the page player.
   */
  heldByScenePage?: boolean;
  /**
   * Scroll docking, while the scene page holds the session: the page player's slot is
   * mostly out of the main scroll surface (or the page shows it in a view that cannot dock);
   * the page player is docked in the dock corner; the viewer closed the dock, which stays
   * closed until the next play.
   */
  pagePlayerOutOfView?: boolean;
  scrollDocked?: boolean;
  scrollDockClosed?: boolean;
  /**
   * The scene page could not read the viewer's saved resume position, so playback
   * carried on here must not replace it in Velvet Core either.
   */
  keepSavedResume?: boolean;
  coreResumeProtection?: CoreResumeProtection;
  resumeAccountEpoch?: number;
}

export interface MiniPlayerRestoreState {
  sceneId: string;
  currentTime: number;
  isPlaying: boolean;
  keepSavedResume?: boolean;
  coreResumeProtection?: CoreResumeProtection;
  resumeAccountEpoch?: number;
}

export interface MiniPlayerRestorePlaybackFacts {
  currentTime: number | undefined;
  paused: boolean;
  ended: boolean;
}

export interface MiniPlayerContinuityState<Session extends MiniPlayerContinuitySession> {
  session: Session | null;
  restoreState: MiniPlayerRestoreState | null;
  /** Whether the last reported viewport allows a mini player; activation is refused otherwise. */
  viewportAllowsMiniPlayer?: boolean;
}

export interface MiniPlayerViewportContext {
  isMobile: boolean;
  isExactViewportMode: boolean;
}

export interface MiniPlayerRouteContext {
  pathname: string;
}

export type MiniPlayerContinuityEvent<Session extends MiniPlayerContinuitySession> =
  | { type: 'activate-session'; session: Session }
  | { type: 'clear-session' }
  | { type: 'prepare-restore' }
  | {
      type: 'prepare-restore-from-playback-facts';
      sceneId: string;
      playbackFacts: MiniPlayerRestorePlaybackFacts | null;
    }
  | { type: 'prepare-restore-snapshot'; restoreState: MiniPlayerRestoreState }
  | { type: 'clear-restore-state'; sceneId: string }
  | {
      type: 'hand-over-from-scene-page';
      sceneId: string;
      playbackFacts: MiniPlayerRestorePlaybackFacts | null;
    }
  | { type: 'page-player-visibility'; sceneId: string; outOfView: boolean }
  | { type: 'close-scroll-dock'; sceneId: string }
  | { type: 'route-changed'; route: MiniPlayerRouteContext }
  | { type: 'viewport-changed'; viewport: MiniPlayerViewportContext }
  | { type: 'update-playback'; sceneId: string; currentTime: number }
  | { type: 'update-playback-state'; sceneId: string; isPlaying: boolean }
  | { type: 'move-dock-corner' }
  | { type: 'set-dock-corner'; sceneId: string; corner: MiniPlayerDockCorner }
  | { type: 'set-dock-size'; sceneId: string; size: MiniPlayerDockSize };

export function createMiniPlayerContinuityState<
  Session extends MiniPlayerContinuitySession = MiniPlayerContinuitySession,
>(): MiniPlayerContinuityState<Session> {
  return {
    session: null,
    restoreState: null,
  };
}

export function shouldAllowMiniPlayer(context: MiniPlayerViewportContext): boolean {
  return !context.isMobile && !context.isExactViewportMode;
}

export function shouldShowMiniPlayerOverlay(
  session: MiniPlayerContinuitySession | null,
  pathname: string
): boolean {
  if (!session || session.heldByScenePage) return false;
  return !(
    session.suppressOverlayOnScene && getMiniPlayerSceneRouteId({ pathname }) === session.sceneId
  );
}

/**
 * The session as the scene page leaves it while its player plays: the page's live position,
 * and released to the mini player. A position that dropped to 0 on a paused element while the
 * session was well into playback is the element being torn down, not a seek: the session's
 * position stands. Paused facts keep the session's play intent (teardown pauses the element).
 */
export function handOverMiniPlayerSession<Session extends MiniPlayerContinuitySession>(
  session: Session,
  video: MiniPlayerRestorePlaybackFacts | null
): Session {
  const released: Session = withoutScrollDock({ ...session });
  delete released.heldByScenePage;
  if (!video) return released;
  const isPlaying = !video.paused && !video.ended;
  const { currentTime } = video;
  const looksLikeTeardownReset =
    session.currentTime > 0.25 &&
    currentTime !== undefined &&
    currentTime <= 0 &&
    video.paused &&
    !video.ended;
  return {
    ...released,
    currentTime:
      currentTime !== undefined && Number.isFinite(currentTime) && !looksLikeTeardownReset
        ? Math.max(0, currentTime)
        : session.currentTime,
    isPlaying: isPlaying || session.isPlaying,
  };
}

/** Whether the scene page shows its playing player docked in the corner (scroll docking). */
export function isScrollDocked(
  session: MiniPlayerContinuitySession | null,
  sceneId: string
): boolean {
  return Boolean(session?.heldByScenePage && session.sceneId === sceneId && session.scrollDocked);
}

function withoutScrollDock<Session extends MiniPlayerContinuitySession>(session: Session): Session {
  delete session.pagePlayerOutOfView;
  delete session.scrollDocked;
  delete session.scrollDockClosed;
  return session;
}

/**
 * Playing while the page player is out of view docks it, unless the viewer closed the dock or
 * the viewport allows no mini player. A dock that is already up stays up when playback pauses.
 */
function withScrollDock<Session extends MiniPlayerContinuitySession>(
  session: Session,
  viewportAllows: boolean
): Session {
  if (!viewportAllows || !session.heldByScenePage || !session.pagePlayerOutOfView) {
    return session.scrollDocked ? { ...session, scrollDocked: false } : session;
  }
  const scrollDocked =
    Boolean(session.scrollDocked) || (session.isPlaying && !session.scrollDockClosed);
  return scrollDocked === Boolean(session.scrollDocked) ? session : { ...session, scrollDocked };
}

export function getMiniPlayerSceneRouteId(route: MiniPlayerRouteContext): string | null {
  return route.pathname.match(/^\/(?:scene|film)\/([^/]+)$/)?.[1] ?? null;
}

export function shouldClearMiniPlayerForSceneRoute(
  session: MiniPlayerContinuitySession | null,
  sceneId: string | null
): boolean {
  return !!session && !!sceneId && session.sceneId !== sceneId;
}

export function shouldClearMiniPlayerForRoute(
  session: MiniPlayerContinuitySession | null,
  route: MiniPlayerRouteContext
): boolean {
  return shouldClearMiniPlayerForSceneRoute(session, getMiniPlayerSceneRouteId(route));
}

export function getNextMiniPlayerDockCorner(corner: MiniPlayerDockCorner): MiniPlayerDockCorner {
  switch (corner) {
    case 'bottom-right':
      return 'bottom-left';
    case 'bottom-left':
      return 'top-right';
    case 'top-right':
      return 'top-left';
    case 'top-left':
    default:
      return 'bottom-right';
  }
}

export function getMiniPlayerDockCornerForPoint(
  x: number,
  y: number,
  viewportWidth: number,
  viewportHeight: number
): MiniPlayerDockCorner {
  const horizontal = x < viewportWidth / 2 ? 'left' : 'right';
  const vertical = y < viewportHeight / 2 ? 'top' : 'bottom';
  return `${vertical}-${horizontal}` as MiniPlayerDockCorner;
}

export function mergeMiniPlayerSession<Session extends MiniPlayerContinuitySession>(
  currentSession: Session | null,
  nextSession: Session,
  viewportAllows = true
): Session {
  if (currentSession?.sceneId !== nextSession.sceneId) {
    return nextSession;
  }

  // A play on the scene page keeps where its player is scrolled and reopens a closed dock.
  return withScrollDock(
    {
      ...nextSession,
      dockCorner: currentSession.dockCorner,
      dockSize: nextSession.dockSize ?? currentSession.dockSize,
      ...(nextSession.heldByScenePage && currentSession.pagePlayerOutOfView
        ? { pagePlayerOutOfView: true, scrollDocked: currentSession.scrollDocked }
        : {}),
    },
    viewportAllows
  );
}

export function getMiniPlayerRestoreSnapshot(
  session: MiniPlayerContinuitySession,
  video: MiniPlayerRestorePlaybackFacts | null
): MiniPlayerRestoreState {
  const videoCurrentTime = video?.currentTime;
  const hasVideoCurrentTime =
    typeof videoCurrentTime === 'number' && Number.isFinite(videoCurrentTime);
  const looksLikeTeardownReset =
    hasVideoCurrentTime &&
    session.currentTime > 0.25 &&
    videoCurrentTime <= 0 &&
    !!video?.paused &&
    !video.ended;
  const currentTime =
    hasVideoCurrentTime && !looksLikeTeardownReset
      ? Math.max(0, videoCurrentTime)
      : session.currentTime;
  const isPlaying = video ? !video.paused && !video.ended : session.isPlaying;

  return {
    sceneId: session.sceneId,
    currentTime,
    isPlaying,
    ...(session.keepSavedResume ? { keepSavedResume: true } : {}),
    ...(session.coreResumeProtection ? { coreResumeProtection: session.coreResumeProtection } : {}),
    ...(session.resumeAccountEpoch !== undefined
      ? { resumeAccountEpoch: session.resumeAccountEpoch }
      : {}),
  };
}

export function reduceMiniPlayerContinuity<Session extends MiniPlayerContinuitySession>(
  state: MiniPlayerContinuityState<Session>,
  event: MiniPlayerContinuityEvent<Session>
): { state: MiniPlayerContinuityState<Session> } {
  switch (event.type) {
    case 'activate-session':
      // The scene page's own player plays on any viewport; it registers so a wider viewport can
      // dock it and browsing away there can continue it. No other mini player starts while the
      // viewport allows none.
      if (state.viewportAllowsMiniPlayer === false && !event.session.heldByScenePage) {
        return { state };
      }
      return {
        state: {
          ...state,
          restoreState:
            state.restoreState?.sceneId === event.session.sceneId ? null : state.restoreState,
          session: mergeMiniPlayerSession(
            state.session,
            event.session,
            state.viewportAllowsMiniPlayer !== false
          ),
        },
      };
    case 'clear-session':
      return { state: { ...state, session: null } };
    case 'prepare-restore':
      if (!state.session) return { state };
      return {
        state: {
          ...state,
          session: null,
          restoreState: {
            sceneId: state.session.sceneId,
            currentTime: state.session.currentTime,
            isPlaying: state.session.isPlaying,
            ...(state.session.keepSavedResume ? { keepSavedResume: true } : {}),
            ...(state.session.coreResumeProtection
              ? { coreResumeProtection: state.session.coreResumeProtection }
              : {}),
            ...(state.session.resumeAccountEpoch !== undefined
              ? { resumeAccountEpoch: state.session.resumeAccountEpoch }
              : {}),
          },
        },
      };
    case 'prepare-restore-from-playback-facts':
      if (!state.session || state.session.sceneId !== event.sceneId) return { state };
      return {
        state: {
          ...state,
          session: null,
          restoreState: getMiniPlayerRestoreSnapshot(state.session, event.playbackFacts),
        },
      };
    case 'prepare-restore-snapshot':
      return { state: { ...state, session: null, restoreState: event.restoreState } };
    case 'clear-restore-state':
      return {
        state: {
          ...state,
          restoreState: state.restoreState?.sceneId === event.sceneId ? null : state.restoreState,
        },
      };
    case 'hand-over-from-scene-page':
      if (!state.session || state.session.sceneId !== event.sceneId) return { state };
      // Leaving on a viewport that allows no mini player ends playback, as before.
      if (state.viewportAllowsMiniPlayer === false) return { state: { ...state, session: null } };
      return {
        state: {
          ...state,
          session: handOverMiniPlayerSession(state.session, event.playbackFacts),
        },
      };
    case 'page-player-visibility': {
      const session = state.session;
      if (!session?.heldByScenePage || session.sceneId !== event.sceneId) return { state };
      if (Boolean(session.pagePlayerOutOfView) === event.outOfView) return { state };
      return {
        state: {
          ...state,
          session: withScrollDock(
            { ...session, pagePlayerOutOfView: event.outOfView },
            state.viewportAllowsMiniPlayer !== false
          ),
        },
      };
    }
    case 'close-scroll-dock': {
      const session = state.session;
      if (!session?.heldByScenePage || session.sceneId !== event.sceneId) return { state };
      return {
        state: {
          ...state,
          session: { ...session, scrollDocked: false, scrollDockClosed: true },
        },
      };
    }
    case 'route-changed':
      return shouldClearMiniPlayerForRoute(state.session, event.route)
        ? { state: { ...state, session: null } }
        : { state };
    case 'viewport-changed': {
      const allowed = shouldAllowMiniPlayer(event.viewport);
      const session = state.session;
      // A viewport that allows no mini player ends a browse-away mini player. The scene page's
      // own player keeps playing there, so its session stays (with the viewer's corner and size)
      // and only its dock drops; a viewport that allows one again docks it again.
      const nextSession = !session
        ? null
        : session.heldByScenePage
          ? withScrollDock(session, allowed)
          : allowed
            ? session
            : null;
      if (nextSession === session && (state.viewportAllowsMiniPlayer !== false) === allowed) {
        return { state };
      }
      return {
        state: { ...state, session: nextSession, viewportAllowsMiniPlayer: allowed },
      };
    }
    case 'update-playback':
      if (!state.session || state.session.sceneId !== event.sceneId) return { state };
      if (state.session.currentTime === event.currentTime) return { state };
      return {
        state: {
          ...state,
          session: { ...state.session, currentTime: event.currentTime },
        },
      };
    case 'update-playback-state':
      if (!state.session || state.session.sceneId !== event.sceneId) return { state };
      if (state.session.isPlaying === event.isPlaying) return { state };
      return {
        state: {
          ...state,
          session: withScrollDock(
            { ...state.session, isPlaying: event.isPlaying },
            state.viewportAllowsMiniPlayer !== false
          ),
        },
      };
    case 'move-dock-corner':
      if (!state.session) return { state };
      return {
        state: {
          ...state,
          session: {
            ...state.session,
            dockCorner: getNextMiniPlayerDockCorner(state.session.dockCorner),
          },
        },
      };
    case 'set-dock-corner':
      if (!state.session || state.session.sceneId !== event.sceneId) return { state };
      return {
        state: {
          ...state,
          session: { ...state.session, dockCorner: event.corner },
        },
      };
    case 'set-dock-size':
      if (!state.session || state.session.sceneId !== event.sceneId) return { state };
      return {
        state: {
          ...state,
          session: { ...state.session, dockSize: event.size },
        },
      };
    default:
      return { state };
  }
}

export interface MiniPlayerContinuityRuntime<Session extends MiniPlayerContinuitySession> {
  getState: () => MiniPlayerContinuityState<Session>;
  dispatch: (event: MiniPlayerContinuityEvent<Session>) => MiniPlayerContinuityState<Session>;
  subscribe: (listener: (state: MiniPlayerContinuityState<Session>) => void) => () => void;
}

export function createMiniPlayerContinuityRuntime<
  Session extends MiniPlayerContinuitySession = MiniPlayerContinuitySession,
>(
  initialState: MiniPlayerContinuityState<Session> = createMiniPlayerContinuityState<Session>()
): MiniPlayerContinuityRuntime<Session> {
  let state = initialState;
  const listeners = new Set<(state: MiniPlayerContinuityState<Session>) => void>();

  const notify = () => {
    listeners.forEach((listener) => listener(state));
  };

  return {
    getState: () => state,
    dispatch: (event) => {
      const next = reduceMiniPlayerContinuity(state, event).state;
      if (next !== state) {
        state = next;
        notify();
      }
      return state;
    },
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
}
