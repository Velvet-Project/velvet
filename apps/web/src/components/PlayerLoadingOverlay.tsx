import React from 'react';
import { t } from '@lingui/core/macro';
import type { PlaybackSessionStage } from '../hooks/useCanonicalPlaybackSource';
import { playbackStageLabel } from '../modules/playback/loadingStage';
import { useMediaElementStage } from '../modules/playback/usePlaybackLoadingStage';
import { useNamedStage, useStageRetryOffer } from '../modules/playback/useStageTimes';

interface PlayerLoadingOverlayProps {
  /** The player's media element, once it exists. */
  video: HTMLVideoElement | null;
  /** The source the element is loading; empty while there is none. */
  source: string;
  autoPlay: boolean;
  /** The session stage of a player that resolves its own plan (the mini player). */
  sessionStage?: PlaybackSessionStage | null;
  /** Stream recovery owns the player while it reconnects or after it gave up. */
  recovering: boolean;
  recoveryFailed: boolean;
  onRetry: () => void;
}

/**
 * Names why the player is waiting, under the player's own spinner, and offers Retry once a stage
 * lasts too long. It is its own component so media events re-render only it, and it
 * keeps the player's single polite live region, which also announces stream recovery.
 */
const PlayerLoadingOverlay: React.FC<PlayerLoadingOverlayProps> = ({
  video,
  source,
  autoPlay,
  sessionStage = null,
  recovering,
  recoveryFailed,
  onRetry,
}) => {
  const mediaStage = useMediaElementStage(video, source, autoPlay);
  const stage = recovering || recoveryFailed ? null : (sessionStage ?? mediaStage);
  const named = useNamedStage(stage);
  const offerRetry = useStageRetryOffer(stage);
  const showLabel =
    named && (offerRetry || (named !== 'preparing' && named !== 'starting_conversion'));
  const announcement =
    recovering && !recoveryFailed
      ? t`Reconnecting stream…`
      : named
        ? playbackStageLabel(named)
        : '';
  return (
    <>
      {/* A live region that stays mounted announces each stage and reconnect episode once; its
          text only changes with the stage, never on polls or time updates. */}
      <div data-testid="video-recovery-announcement" role="status" className="sr-only">
        {announcement}
      </div>
      {showLabel || offerRetry ? (
        <div
          data-testid="player-loading-stage"
          data-stage={stage ?? undefined}
          className="pointer-events-none absolute inset-x-0 top-1/2 z-10 mt-12 flex flex-col items-center px-4 text-center"
        >
          {showLabel ? (
            <p
              aria-hidden="true"
              className="rounded-md bg-black/60 px-3 py-1 text-sm font-medium text-pearl-50"
            >
              {playbackStageLabel(named)}
            </p>
          ) : null}
          {offerRetry ? (
            <button
              type="button"
              onClick={onRetry}
              className="pointer-events-auto mt-3 min-h-11 rounded-md bg-noir-800/90 px-4 text-sm text-pearl-100 transition-colors hover:bg-noir-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
            >
              {t`Retry`}
            </button>
          ) : null}
        </div>
      ) : null}
    </>
  );
};

export default PlayerLoadingOverlay;
