import { t } from '@lingui/core/macro';
import type { PlaybackSessionStage } from '../../hooks/useCanonicalPlaybackSource';
import type { PlaybackFailureKind } from '../../platform/velvet/playbackPreparation';

/**
 * Why the player is waiting. Each stage is shown only while its signal is real:
 *
 * - `preparing`: the plan and session request are in flight (useCanonicalPlaybackSource).
 * - `starting_conversion`: the server created a transcode session and answers 425
 *   playback_preparing for its manifest until the first segments exist.
 * - `lowering_quality`: a buffering report's new, lower-quality session is being prepared.
 * - `server_busy`: the server answered 503 playback_busy; a new plan is asked for after its
 *   Retry-After.
 * - `connecting`: the player has the manifest URL and wants to play, but the media element has
 *   not reached `canplay` yet (manifest and first segment loading).
 * - `buffering`: after it could play, the element fired `waiting` while playing, or its position
 *   stands still in WebKit's own HLS player.
 *
 * Native clients name the same stages from the same signals.
 */
export type PlaybackLoadingStage = PlaybackSessionStage | 'connecting' | 'buffering';

/**
 * A stage that lasts this long offers Retry. A cold transcode usually publishes its
 * first segments within a few seconds and hls.js gives up on a manifest after about 10 s, so 12 s
 * is past every healthy start without leaving the viewer stuck.
 */
export const PLAYBACK_STAGE_RETRY_AFTER_MS = 12_000;

/**
 * A media stage (connecting, buffering) is named only once it lasts this long, so a fast start or
 * a seek's brief wait does not flash a label or interrupt a screen reader. The player's own
 * spinner shows meanwhile.
 */
export const PLAYBACK_MEDIA_STAGE_LABEL_AFTER_MS = 1_000;

export const isMediaStage = (stage: PlaybackLoadingStage): boolean =>
  stage === 'connecting' || stage === 'buffering';

export function playbackStageLabel(stage: PlaybackLoadingStage): string {
  switch (stage) {
    case 'preparing':
    case 'starting_conversion':
      return t`Preparing…`;
    case 'lowering_quality':
      return t`Lowered quality for a smoother stream`;
    case 'server_busy':
      return t`Server busy, trying again…`;
    case 'connecting':
      return t`Connecting…`;
    case 'buffering':
      return t`Buffering…`;
  }
}

export function playbackFailureMessage(kind: PlaybackFailureKind): string {
  switch (kind) {
    case 'conversion_failed':
      return t`This file couldn't be converted.`;
    case 'session_failed':
      return t`This file couldn't be played.`;
    case 'no_response':
      return t`The server didn't respond.`;
    case 'timed_out':
      return t`The server took too long to start playback.`;
    case 'server_busy':
      return t`The server is busy. Try again in a moment.`;
    case 'unavailable':
      return t`Playback could not be prepared.`;
  }
}
