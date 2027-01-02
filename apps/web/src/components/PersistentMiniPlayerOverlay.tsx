import { useSceneSubtitleTracks } from '../hooks/useSceneSubtitleTracks';
import React, { useRef } from 'react';
import { useLocation, useNavigate } from '@tanstack/react-router';
import ConditionalVideoPlayer from './LazyConditionalVideoPlayer';
import { usePersistentMiniPlayer } from '../app/context/PersistentMiniPlayerProvider';
import { useMiniPlayerDrag } from '../hooks/useMiniPlayerDrag';
import { useMiniPlayerResize } from '../hooks/useMiniPlayerResize';
import { titleRoute } from '../platform/router/titleRoute';
import {
  getMiniPlayerSceneRouteId,
  shouldShowMiniPlayerOverlay,
} from '../utils/miniPlayerContinuity';
import { MiniPlayerResizeHandles, MiniPlayerWindowBar } from './MiniPlayerChrome';
import {
  miniPlayerStyle,
  MINI_PLAYER_SHELL_CLASSES,
  getDockedPlayerPositionClasses,
} from './miniPlayerWindow';

const PersistentMiniPlayerOverlay: React.FC = () => {
  const location = useLocation();
  const navigate = useNavigate();
  const miniPlayerShellRef = useRef<HTMLDivElement | null>(null);
  const videoElementRef = useRef<HTMLVideoElement | null>(null);
  const playbackIntentRef = useRef<{
    sceneId: string;
    src: string;
    shouldResumePlaying: boolean;
  } | null>(null);
  const initialPositionSeedRef = useRef<{
    sceneId: string;
    src: string;
    currentTime: number;
  } | null>(null);
  const overlayProgressPositionRef = useRef<number | null>(null);
  const {
    session,
    clearSession,
    prepareRestoreFromVideoElement,
    setDockCorner,
    setDockSize,
    updateSessionPlayback,
    updateSessionPlaybackState,
  } = usePersistentMiniPlayer();
  const subtitleTracks = useSceneSubtitleTracks(session?.libraryId, session?.sceneId);
  const miniPlayerDragHandlers = useMiniPlayerDrag({
    sceneId: session?.sceneId,
    playerRef: miniPlayerShellRef,
    setDockCorner,
  });
  const handleMiniPlayerResizeStart = useMiniPlayerResize({
    portraitRatio: session?.portraitRatio,
    sceneId: session?.sceneId,
    playerRef: miniPlayerShellRef,
    setDockSize,
  });

  if (!session) return null;
  if (!shouldShowMiniPlayerOverlay(session, location.pathname)) {
    return null;
  }

  if (
    !playbackIntentRef.current ||
    playbackIntentRef.current.sceneId !== session.sceneId ||
    playbackIntentRef.current.src !== session.src
  ) {
    playbackIntentRef.current = {
      sceneId: session.sceneId,
      src: session.src,
      shouldResumePlaying: session.isPlaying,
    };
  }

  if (
    !initialPositionSeedRef.current ||
    initialPositionSeedRef.current.sceneId !== session.sceneId ||
    initialPositionSeedRef.current.src !== session.src
  ) {
    overlayProgressPositionRef.current = null;
    initialPositionSeedRef.current = {
      sceneId: session.sceneId,
      src: session.src,
      currentTime: session.currentTime,
    };
  } else if (overlayProgressPositionRef.current !== session.currentTime) {
    initialPositionSeedRef.current.currentTime = session.currentTime;
  }

  const shouldAutoPlay = session.isPlaying || !!playbackIntentRef.current?.shouldResumePlaying;

  const handleRestore = () => {
    prepareRestoreFromVideoElement(session.sceneId, videoElementRef.current);

    if (getMiniPlayerSceneRouteId(location) !== session.sceneId) {
      navigate({ to: titleRoute(session.contentType), params: { id: session.sceneId } });
    }
  };

  return (
    <div
      ref={miniPlayerShellRef}
      data-testid="persistent-mini-player-shell"
      className={`${MINI_PLAYER_SHELL_CLASSES} ${getDockedPlayerPositionClasses(session.dockCorner)}`}
      {...miniPlayerDragHandlers}
      style={miniPlayerStyle(session.dockSize?.width, session.portraitRatio)}
    >
      <MiniPlayerWindowBar title={session.title} onReturn={handleRestore} onClose={clearSession} />
      <MiniPlayerResizeHandles onResizeStart={handleMiniPlayerResizeStart} />

      <div className="aspect-video w-full overflow-hidden rounded-xl bg-black">
        <ConditionalVideoPlayer
          key={session.resumeAccountEpoch}
          docked
          src={session.src}
          poster={session.poster}
          title={session.title}
          textTracks={[...session.textTracks, ...subtitleTracks]}
          className="h-full w-full"
          autoPlay={shouldAutoPlay}
          vttPath={session.vttPath}
          duration={session.duration}
          vrProjection={session.vrProjection}
          startInVRView={session.startInVRView}
          sceneId={session.sceneId}
          libraryId={session.libraryId}
          keepSavedResume={session.keepSavedResume}
          coreResumeProtection={session.coreResumeProtection}
          resumeAccountEpoch={session.resumeAccountEpoch}
          editionId={session.editionId}
          presentationId={session.presentationId}
          renditionId={session.renditionId}
          forcePlayerType={session.forcePlayerType}
          initialPosition={initialPositionSeedRef.current?.currentTime ?? session.currentTime}
          onReady={(video: HTMLVideoElement) => {
            videoElementRef.current = video;
          }}
          onProgressUpdate={(position) => {
            overlayProgressPositionRef.current = position;
            updateSessionPlayback(session.sceneId, position);
          }}
          onPlaybackStateChange={(isPlaying: boolean) => {
            if (isPlaying) {
              if (playbackIntentRef.current?.sceneId === session.sceneId) {
                playbackIntentRef.current.shouldResumePlaying = false;
              }
              updateSessionPlaybackState(session.sceneId, true);
              return;
            }

            if (playbackIntentRef.current?.shouldResumePlaying) {
              return;
            }

            updateSessionPlaybackState(session.sceneId, false);
          }}
        />
      </div>
    </div>
  );
};

export default PersistentMiniPlayerOverlay;
