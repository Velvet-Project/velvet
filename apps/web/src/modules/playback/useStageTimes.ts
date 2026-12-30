import { useEffect, useMemo, useState } from 'react';
import {
  PLAYBACK_MEDIA_STAGE_LABEL_AFTER_MS,
  PLAYBACK_STAGE_RETRY_AFTER_MS,
  isMediaStage,
  type PlaybackLoadingStage,
} from './loadingStage';

/**
 * Whether one continuous stretch of `stage` has lasted `after` ms. A change of stage, even back
 * to an earlier one, starts a new stretch.
 */
function useStageLasted(stage: PlaybackLoadingStage | null, after: number): boolean {
  // A new object per stage change identifies the stretch.
  const stretch = useMemo(() => ({ stage }), [stage]);
  const [lasted, setLasted] = useState<object | null>(null);
  useEffect(() => {
    if (!stretch.stage) return;
    const timer = setTimeout(() => setLasted(stretch), after);
    return () => clearTimeout(timer);
  }, [after, stretch]);
  return stretch.stage !== null && lasted === stretch;
}

/** Retry is offered once a stage has lasted PLAYBACK_STAGE_RETRY_AFTER_MS. */
export const useStageRetryOffer = (stage: PlaybackLoadingStage | null): boolean =>
  useStageLasted(stage, PLAYBACK_STAGE_RETRY_AFTER_MS);

/**
 * The stage to name: session stages at once, media stages once they last
 * PLAYBACK_MEDIA_STAGE_LABEL_AFTER_MS.
 */
export function useNamedStage(stage: PlaybackLoadingStage | null): PlaybackLoadingStage | null {
  const lasted = useStageLasted(
    stage && isMediaStage(stage) ? stage : null,
    PLAYBACK_MEDIA_STAGE_LABEL_AFTER_MS
  );
  if (!stage) return null;
  return !isMediaStage(stage) || lasted ? stage : null;
}
