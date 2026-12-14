import { useEffect } from 'react';
import type React from 'react';

import { completeAppReady, completeJourney, startJourney, type JourneyName } from './journeys';

type TimedJourney = Exclude<JourneyName, 'app_ready'>;

/**
 * Ends `journey` after the commit in which `rendered` is true, re-checking whenever
 * `renderedContent` changes (e.g. cached results replacing the grid without a fetch).
 */
export const useCompleteJourneyWhen = (
  journey: TimedJourney,
  rendered: boolean,
  renderedContent?: unknown
): void => {
  useEffect(() => {
    if (rendered) completeJourney(journey);
  }, [journey, rendered, renderedContent]);
};

/** Ends app_ready (once per document) after first meaningful route content has committed. */
export const useAppReadyWhen = (rendered: boolean): void => {
  useEffect(() => {
    if (rendered) completeAppReady();
  }, [rendered]);
};

// A direct load records app_ready. In-app catalog navigation starts browse_page
// in the router, before route loaders run. Both finish after the content commits.
export const useBrowseReady = (ready: boolean, content?: unknown): void => {
  useAppReadyWhen(ready);
  useCompleteJourneyWhen('browse_page', ready, content);
};

/** Starts a journey on a plain same-tab link activation (not new-tab/window clicks). */
export const startJourneyOnLinkActivation = (
  journey: TimedJourney,
  event: React.MouseEvent<HTMLElement>
): void => {
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey)
    return;
  startJourney(journey);
};
