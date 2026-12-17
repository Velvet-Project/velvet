import { playbackHandoffPosition } from '../../utils/playbackTrust';
import type { CoreResumeProtection } from '../../modules/playback/coreResumeProtection';
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { accountEpoch } from '../../modules/user-data/accountState';
import { useAccountKey } from '../../platform/query/accountQueries';
import type { VRProjectionMode } from '../../utils/vrProjection';
import {
  usePersistentMiniPlayer,
  type PersistentMiniPlayerSession,
} from '../context/PersistentMiniPlayerProvider';

/** What the scene page player needs to describe itself to Mini-Player Continuity. */
export interface SceneMiniPlayerSource {
  sceneId: string;
  contentType?: string;
  libraryId?: string;
  editionId?: string;
  presentationId?: string;
  /** The version the viewer pinned; absent while Auto picks it. */
  renditionId?: string;
  title: string;
  poster?: string;
  duration?: number;
  vttPath?: string;
  vrProjection?: VRProjectionMode;
  portraitRatio?: number;
  startInVRView?: boolean;
}

interface SceneMiniPlayerHandoff {
  sceneId: string;
  currentTime: number;
  isPlaying: boolean;
  keepSavedResume?: boolean;
  coreResumeProtection?: CoreResumeProtection;
  resumeAccountEpoch?: number;
}

export interface SceneMiniPlayerHandoffResult {
  /** Seconds the page player should start from, when continuity handed a position back. */
  initialPosition?: number;
  /** False only when the handed-back session was paused. */
  autoPlay: boolean;
  /**
   * True when the handed-back playback started without reading the saved resume
   * position, so the page player carries the same protection at startup.
   */
  keepSavedResume: boolean;
  coreResumeProtection?: CoreResumeProtection;
  resumeAccountEpoch?: number;
  onReady: (video: HTMLVideoElement) => void;
  /**
   * The page player's play/pause reports. `keepSavedResume` is the page's own flag
   * for this playback; it travels with the continuity session to the mini player.
   */
  onPlaybackStateChange: (
    isPlaying: boolean,
    keepSavedResume?: boolean,
    resumeAccountEpoch?: number,
    coreResumeProtection?: CoreResumeProtection,
    position?: number
  ) => void;
  /** Drops the handed-back position, e.g. when the viewer picks another version. */
  discardHandoff: () => void;
}

const isVideoPlaying = (video: HTMLVideoElement | null): boolean =>
  !!video && !video.paused && !video.ended;

/**
 * Scene page adapter for Mini-Player Continuity.
 *
 * While the page player plays, it keeps a continuity session for the scene so that browsing
 * away hands playback to the persistent mini player. Returning to the scene (the mini player's
 * restore button, or any link while the session exists) hands the timestamp back. Leaving
 * while paused ends the session. Viewport policy stays in the continuity reducer.
 *
 * `source` is null until the scene is known, or when the route id is not the canonical id
 * (an alias route would not match the session's scene route).
 */
export function useSceneMiniPlayerHandoff(
  source: SceneMiniPlayerSource | null
): SceneMiniPlayerHandoffResult {
  const {
    session,
    restoreState,
    activateSession,
    clearSession,
    clearRestoreState,
    updateSessionPlaybackState,
    handOverFromScenePage,
  } = usePersistentMiniPlayer();
  const sceneId = source?.sceneId ?? '';
  const account = useAccountKey();

  // Capture the handoff once per scene, before the page player mounts with its start position.
  const [handoffScene, setHandoffScene] = useState('');
  const [handoff, setHandoff] = useState<SceneMiniPlayerHandoff | null>(null);
  if (sceneId && handoffScene !== sceneId) {
    setHandoffScene(sceneId);
    if (restoreState?.sceneId === sceneId) {
      setHandoff({ ...restoreState });
    } else if (session?.sceneId === sceneId) {
      setHandoff({
        sceneId,
        currentTime: session.currentTime,
        isPlaying: session.isPlaying,
        keepSavedResume: session.keepSavedResume,
        coreResumeProtection: session.coreResumeProtection,
        resumeAccountEpoch: session.resumeAccountEpoch,
      });
    } else {
      setHandoff(null);
    }
  }

  useEffect(() => {
    if (sceneId && restoreState?.sceneId === sceneId) clearRestoreState(sceneId);
  }, [clearRestoreState, restoreState?.sceneId, sceneId]);

  const videoRef = useRef<HTMLVideoElement | null>(null);
  const sourceRef = useRef(source);
  const sessionRef = useRef(session);
  const mountedRef = useRef(false);
  useEffect(() => {
    sourceRef.current = source;
    sessionRef.current = session;
  });

  useLayoutEffect(() => {
    if (!sceneId) return undefined;
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      const current = sessionRef.current;
      if (current?.sceneId !== sceneId) return;
      const video = videoRef.current;
      // Layout cleanup runs before the player tears down, so the video still reports truth.
      // Until this hand-over the session is held by the page: the address changes before the
      // page leaves, and the mini player must start from here, not where the session opened.
      if (video ? isVideoPlaying(video) : current.isPlaying) {
        handOverFromScenePage(sceneId, video);
      } else {
        clearSession();
      }
    };
  }, [clearSession, handOverFromScenePage, sceneId]);

  const onReady = useCallback((video: HTMLVideoElement) => {
    videoRef.current = video;
  }, []);

  const onPlaybackStateChange = useCallback(
    (
      isPlaying: boolean,
      keepSavedResume = false,
      resumeAccountEpoch?: number,
      coreResumeProtection?: CoreResumeProtection,
      position?: number
    ) => {
      const current = sourceRef.current;
      // Teardown pauses arrive after the page has handed playback over; ignore them.
      if (
        !current ||
        !mountedRef.current ||
        (resumeAccountEpoch !== undefined && resumeAccountEpoch !== accountEpoch())
      )
        return;
      if (!isPlaying) {
        updateSessionPlaybackState(current.sceneId, false);
        return;
      }
      const nextSession: PersistentMiniPlayerSession = {
        sceneId: current.sceneId,
        contentType: current.contentType,
        libraryId: current.libraryId,
        editionId: current.editionId,
        presentationId: current.presentationId,
        renditionId: current.renditionId,
        src: '',
        poster: current.poster,
        title: current.title,
        textTracks: [],
        vttPath: current.vttPath,
        duration: current.duration,
        vrProjection: current.vrProjection,
        portraitRatio: current.portraitRatio,
        startInVRView: current.startInVRView,
        currentTime:
          position ??
          (videoRef.current ? playbackHandoffPosition(videoRef.current) : undefined) ??
          0,
        isPlaying: true,
        dockCorner: 'bottom-right',
        suppressOverlayOnScene: true,
        heldByScenePage: true,
        ...(keepSavedResume ? { keepSavedResume: true } : {}),
        coreResumeProtection,
        resumeAccountEpoch,
      };
      activateSession(nextSession);
    },
    [activateSession, updateSessionPlaybackState]
  );

  const discardHandoff = useCallback(() => setHandoff(null), []);

  const currentHandoff =
    handoff?.sceneId === sceneId &&
    (handoff.resumeAccountEpoch === undefined || handoff.resumeAccountEpoch === account.epoch)
      ? handoff
      : null;
  return {
    initialPosition: currentHandoff?.currentTime,
    autoPlay: currentHandoff?.isPlaying ?? true,
    keepSavedResume: Boolean(currentHandoff?.keepSavedResume),
    coreResumeProtection: currentHandoff?.coreResumeProtection,
    resumeAccountEpoch: currentHandoff?.resumeAccountEpoch,
    onReady,
    onPlaybackStateChange,
    discardHandoff,
  };
}
