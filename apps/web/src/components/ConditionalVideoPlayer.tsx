import type { CoreResumeProtection } from '../modules/playback/coreResumeProtection';
import React from 'react';
import NativeVideoPlayer from './NativeVideoPlayer';
import VidstackVideoPlayer from './VidstackVideoPlayer';
import type { SceneVersionOption } from './sceneVersionOptions';
import type { VRProjectionMode } from '../utils/vrProjection';

type VideoPreloadMode = 'none' | 'metadata' | 'auto';
type VidstackLoadMode = 'eager' | 'visible' | 'play' | 'custom';

export interface ConditionalVideoPlayerProps {
  src: string;
  poster?: string;
  title?: string;
  textTracks?: Array<{
    src: string;
    label?: string;
    language: string;
    kind: 'subtitles' | 'captions' | 'chapters';
    type?: 'vtt';
    default?: boolean;
  }>;
  className?: string;
  onReady?: (video: HTMLVideoElement) => void;
  autoPlay?: boolean;
  // Stash-specific props
  vttPath?: string;
  spritePath?: string;
  duration?: number;
  sceneId?: string;
  libraryId?: string;
  /** Protect an unread Core resume at startup; see VidstackVideoPlayer. */
  keepSavedResume?: boolean;
  coreResumeProtection?: CoreResumeProtection;
  resumeAccountEpoch?: number;
  editionId?: string;
  presentationId?: string;
  renditionId?: string;
  // Theater mode support
  isTheaterMode?: boolean;
  onToggleTheater?: () => void;
  forcePlayerType?: 'native';
  // Resume playback support
  initialPosition?: number;
  onProgressUpdate?: (position: number, duration: number) => void;
  onPlaybackStateChange?: (isPlaying: boolean) => void;
  // Prebuffering for instant start (use on scene pages)
  prebuffer?: boolean;
  preload?: VideoPreloadMode;
  load?: VidstackLoadMode;
  versionOptions?: SceneVersionOption[];
  activeVersionIndex?: number;
  onSelectVersion?: (index: number) => void;
  vrProjection?: VRProjectionMode;
  /** Open in the 3D viewer instead of the flat frame; needs vrProjection. */
  startInVRView?: boolean;
}

const ConditionalVideoPlayer: React.FC<ConditionalVideoPlayerProps> = (props) => {
  const { forcePlayerType, vrProjection, ...playerProps } = props;

  return forcePlayerType === 'native' ? (
    <NativeVideoPlayer {...playerProps} src={playerProps.sceneId ? '' : playerProps.src} />
  ) : (
    <VidstackVideoPlayer
      {...playerProps}
      src={playerProps.sceneId ? '' : playerProps.src}
      vrProjection={vrProjection}
    />
  );
};

export default ConditionalVideoPlayer;
