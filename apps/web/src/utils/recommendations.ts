// The browser's recommendations: the pure rules (recommendationScoring.ts) with this browser's
// favorites as the default signals, and the session mode.
import * as scoring from './recommendationScoring';
import { readRecommendationSignals } from './recommendationSignals';

export * from './recommendationScoring';
export { readRecommendationSignals };
export {
  SESSION_MODES,
  getSessionMode,
  setSessionMode,
  type SessionMode,
} from '../modules/user-data/sessionMode';

// A call that leaves the signals out gets this browser's favorites, as before the split.
const withBrowserSignals = <T extends unknown[]>(args: T, at: number): T => {
  const filled: unknown[] = [...args];
  if (filled[at] === undefined) filled[at] = readRecommendationSignals();
  return filled as T;
};

export function calculateRecommendationScore(
  ...args: Parameters<typeof scoring.calculateRecommendationScore>
) {
  return scoring.calculateRecommendationScore(...withBrowserSignals(args, 3));
}

export function generateRecommendations(
  ...args: Parameters<typeof scoring.generateRecommendations>
) {
  return scoring.generateRecommendations(...withBrowserSignals(args, 4));
}

export function assignFeedReason(...args: Parameters<typeof scoring.assignFeedReason>) {
  return scoring.assignFeedReason(...withBrowserSignals(args, 3));
}

export function buildHomepageFeed(...args: Parameters<typeof scoring.buildHomepageFeed>) {
  return scoring.buildHomepageFeed(...withBrowserSignals(args, 6));
}
