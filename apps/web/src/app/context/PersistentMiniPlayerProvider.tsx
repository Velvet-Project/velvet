import { playbackHandoffPosition } from '../../utils/playbackHandoff';
import type { CoreResumeProtection } from '../../modules/playback/coreResumeProtection';
import React, {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from 'react';
import { subscribeAccountEpoch } from '../../modules/user-data/accountState';
import type { VRProjectionMode } from '../../utils/vrProjection';
import {
  createMiniPlayerContinuityRuntime,
  type MiniPlayerContinuityEvent,
  type MiniPlayerContinuityRuntime,
  type MiniPlayerRestorePlaybackFacts,
  type MiniPlayerViewportContext,
} from '../../utils/miniPlayerContinuity';

export type DockCorner = 'bottom-right' | 'bottom-left' | 'top-right' | 'top-left';

export interface DockSize {
  width: number;
}

type MiniPlayerTrack = {
  src: string;
  label?: string;
  language: string;
  kind: 'subtitles' | 'captions' | 'chapters';
  type?: 'vtt';
  default?: boolean;
};

export interface PersistentMiniPlayerSession {
  sceneId: string;
  contentType?: string;
  libraryId?: string;
  editionId?: string;
  presentationId?: string;
  /** The version the viewer pinned; absent while Auto picks it. */
  renditionId?: string;
  src: string;
  poster?: string;
  title?: string;
  textTracks: MiniPlayerTrack[];
  vttPath?: string;
  duration?: number;
  /** The scene page's VR view, so the mini player keeps the 3D viewer. */
  vrProjection?: VRProjectionMode;
  portraitRatio?: number;
  startInVRView?: boolean;
  forcePlayerType?: 'native';
  currentTime: number;
  isPlaying: boolean;
  dockCorner: DockCorner;
  dockSize?: DockSize;
  suppressOverlayOnScene?: boolean;
  /** The scene page's player still plays this session; see MiniPlayerContinuitySession. */
  heldByScenePage?: boolean;
  /** Scroll docking on the scene page; see MiniPlayerContinuitySession. */
  pagePlayerOutOfView?: boolean;
  scrollDocked?: boolean;
  scrollDockClosed?: boolean;
  /**
   * The scene page could not read the viewer's saved resume position from Velvet
   * Core, or read this browser's copy instead, so playback carried on here must not
   * replace it in Velvet Core either.
   */
  keepSavedResume?: boolean;
  coreResumeProtection?: CoreResumeProtection;
  resumeAccountEpoch?: number;
}

interface RestoreState {
  sceneId: string;
  currentTime: number;
  isPlaying: boolean;
  keepSavedResume?: boolean;
  coreResumeProtection?: CoreResumeProtection;
  resumeAccountEpoch?: number;
}

type PersistentMiniPlayerEvent = MiniPlayerContinuityEvent<PersistentMiniPlayerSession>;

interface PersistentMiniPlayerActions {
  activateSession: (session: PersistentMiniPlayerSession) => void;
  clearSession: () => void;
  prepareRestore: () => void;
  prepareRestoreFromVideoElement: (sceneId: string, video: HTMLVideoElement | null) => void;
  clearRestoreState: (sceneId: string) => void;
  handleRouteChange: (pathname: string) => void;
  handleViewportChange: (context: MiniPlayerViewportContext) => void;
  updateSessionPlayback: (sceneId: string, currentTime: number) => void;
  updateSessionPlaybackState: (sceneId: string, isPlaying: boolean) => void;
  syncSessionFromVideoElement: (sceneId: string, video: HTMLVideoElement | null) => void;
  /** The scene page leaves while its player plays: the mini player continues from `video`. */
  handOverFromScenePage: (sceneId: string, video: HTMLVideoElement | null) => void;
  /** The scene page player's slot scrolled mostly out of view (or back), for scroll docking. */
  reportPagePlayerOutOfView: (sceneId: string, outOfView: boolean) => void;
  /** The viewer closed the scroll dock: it stays closed until the next play. */
  closeScrollDock: (sceneId: string) => void;
  moveDockCorner: () => void;
  setDockCorner: (sceneId: string, corner: DockCorner) => void;
  setDockSize: (sceneId: string, size: DockSize) => void;
}

interface PersistentMiniPlayerContextValue extends PersistentMiniPlayerActions {
  session: PersistentMiniPlayerSession | null;
  restoreState: RestoreState | null;
}

const noopActions: PersistentMiniPlayerActions = {
  activateSession: () => {},
  clearSession: () => {},
  prepareRestore: () => {},
  prepareRestoreFromVideoElement: () => {},
  clearRestoreState: () => {},
  handleRouteChange: () => {},
  handleViewportChange: () => {},
  updateSessionPlayback: () => {},
  updateSessionPlaybackState: () => {},
  syncSessionFromVideoElement: () => {},
  handOverFromScenePage: () => {},
  reportPagePlayerOutOfView: () => {},
  closeScrollDock: () => {},
  moveDockCorner: () => {},
  setDockCorner: () => {},
  setDockSize: () => {},
};

const PersistentMiniPlayerContext = createContext<PersistentMiniPlayerContextValue>({
  session: null,
  restoreState: null,
  ...noopActions,
});

// Actions never change identity, so action-only consumers (Layout) skip playback updates.
const PersistentMiniPlayerActionsContext = createContext<PersistentMiniPlayerActions>(noopActions);

const readRestorePlaybackFacts = (
  video: HTMLVideoElement | null
): MiniPlayerRestorePlaybackFacts | null => {
  if (!video) return null;

  return {
    currentTime: playbackHandoffPosition(video),
    paused: video.paused,
    ended: video.ended,
  };
};

// eslint-disable-next-line react-refresh/only-export-components
export const usePersistentMiniPlayer = () => useContext(PersistentMiniPlayerContext);

// eslint-disable-next-line react-refresh/only-export-components
export const usePersistentMiniPlayerActions = () => useContext(PersistentMiniPlayerActionsContext);

export const PersistentMiniPlayerProvider: React.FC<{ children: ReactNode }> = ({ children }) => {
  const runtimeRef = useRef<MiniPlayerContinuityRuntime<PersistentMiniPlayerSession> | null>(null);
  if (!runtimeRef.current) {
    runtimeRef.current = createMiniPlayerContinuityRuntime<PersistentMiniPlayerSession>();
  }
  const [continuityState, setContinuityState] = useState(() => runtimeRef.current!.getState());
  const { session, restoreState } = continuityState;

  useEffect(() => {
    const runtime = runtimeRef.current;
    if (!runtime) return undefined;

    return runtime.subscribe(setContinuityState);
  }, []);

  const dispatchContinuity = useCallback((event: PersistentMiniPlayerEvent) => {
    const runtime = runtimeRef.current;
    if (!runtime) return;
    setContinuityState(runtime.dispatch(event));
  }, []);

  useEffect(
    () =>
      subscribeAccountEpoch(() => {
        const restore = runtimeRef.current?.getState().restoreState;
        dispatchContinuity({ type: 'clear-session' });
        if (restore) dispatchContinuity({ type: 'clear-restore-state', sceneId: restore.sceneId });
      }),
    [dispatchContinuity]
  );

  const activateSession = useCallback(
    (nextSession: PersistentMiniPlayerSession) => {
      dispatchContinuity({ type: 'activate-session', session: nextSession });
    },
    [dispatchContinuity]
  );

  const clearSession = useCallback(() => {
    dispatchContinuity({ type: 'clear-session' });
  }, [dispatchContinuity]);

  const prepareRestore = useCallback(() => {
    dispatchContinuity({ type: 'prepare-restore' });
  }, [dispatchContinuity]);

  const prepareRestoreFromVideoElement = useCallback(
    (sceneId: string, video: HTMLVideoElement | null) => {
      dispatchContinuity({
        type: 'prepare-restore-from-playback-facts',
        sceneId,
        playbackFacts: readRestorePlaybackFacts(video),
      });
    },
    [dispatchContinuity]
  );

  const clearRestoreState = useCallback(
    (sceneId: string) => {
      dispatchContinuity({ type: 'clear-restore-state', sceneId });
    },
    [dispatchContinuity]
  );

  const handleRouteChange = useCallback(
    (pathname: string) => {
      dispatchContinuity({ type: 'route-changed', route: { pathname } });
    },
    [dispatchContinuity]
  );

  const handleViewportChange = useCallback(
    (context: MiniPlayerViewportContext) => {
      dispatchContinuity({ type: 'viewport-changed', viewport: context });
    },
    [dispatchContinuity]
  );

  const updateSessionPlayback = useCallback(
    (sceneId: string, currentTime: number) => {
      dispatchContinuity({ type: 'update-playback', sceneId, currentTime });
    },
    [dispatchContinuity]
  );

  const updateSessionPlaybackState = useCallback(
    (sceneId: string, isPlaying: boolean) => {
      dispatchContinuity({ type: 'update-playback-state', sceneId, isPlaying });
    },
    [dispatchContinuity]
  );

  const syncSessionFromVideoElement = useCallback(
    (sceneId: string, video: HTMLVideoElement | null) => {
      if (!video) return;

      const currentSession = runtimeRef.current?.getState().session;
      if (!currentSession || currentSession.sceneId !== sceneId) return;
      const currentTime = playbackHandoffPosition(video);
      const isPlaying = !video.paused && !video.ended;

      if (currentTime !== undefined)
        dispatchContinuity({ type: 'update-playback', sceneId, currentTime });
      dispatchContinuity({ type: 'update-playback-state', sceneId, isPlaying });
    },
    [dispatchContinuity]
  );

  const handOverFromScenePage = useCallback(
    (sceneId: string, video: HTMLVideoElement | null) => {
      dispatchContinuity({
        type: 'hand-over-from-scene-page',
        sceneId,
        playbackFacts: readRestorePlaybackFacts(video),
      });
    },
    [dispatchContinuity]
  );

  const reportPagePlayerOutOfView = useCallback(
    (sceneId: string, outOfView: boolean) => {
      dispatchContinuity({ type: 'page-player-visibility', sceneId, outOfView });
    },
    [dispatchContinuity]
  );

  const closeScrollDock = useCallback(
    (sceneId: string) => {
      dispatchContinuity({ type: 'close-scroll-dock', sceneId });
    },
    [dispatchContinuity]
  );

  const moveDockCorner = useCallback(() => {
    dispatchContinuity({ type: 'move-dock-corner' });
  }, [dispatchContinuity]);

  const setDockCorner = useCallback(
    (sceneId: string, corner: DockCorner) => {
      dispatchContinuity({ type: 'set-dock-corner', sceneId, corner });
    },
    [dispatchContinuity]
  );

  const setDockSize = useCallback(
    (sceneId: string, size: DockSize) => {
      dispatchContinuity({ type: 'set-dock-size', sceneId, size });
    },
    [dispatchContinuity]
  );

  const actions = useMemo<PersistentMiniPlayerActions>(
    () => ({
      activateSession,
      clearSession,
      prepareRestore,
      prepareRestoreFromVideoElement,
      clearRestoreState,
      handleRouteChange,
      handleViewportChange,
      updateSessionPlayback,
      updateSessionPlaybackState,
      syncSessionFromVideoElement,
      handOverFromScenePage,
      reportPagePlayerOutOfView,
      closeScrollDock,
      moveDockCorner,
      setDockCorner,
      setDockSize,
    }),
    [
      activateSession,
      clearSession,
      prepareRestore,
      prepareRestoreFromVideoElement,
      clearRestoreState,
      handleRouteChange,
      handleViewportChange,
      updateSessionPlayback,
      updateSessionPlaybackState,
      syncSessionFromVideoElement,
      handOverFromScenePage,
      reportPagePlayerOutOfView,
      closeScrollDock,
      moveDockCorner,
      setDockCorner,
      setDockSize,
    ]
  );

  const value = useMemo(
    () => ({ session, restoreState, ...actions }),
    [session, restoreState, actions]
  );

  return (
    <PersistentMiniPlayerActionsContext.Provider value={actions}>
      <PersistentMiniPlayerContext.Provider value={value}>
        {children}
      </PersistentMiniPlayerContext.Provider>
    </PersistentMiniPlayerActionsContext.Provider>
  );
};
