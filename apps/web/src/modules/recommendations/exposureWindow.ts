// Which exposure entries still count (repeat control). Pure, so Web's server loads it too.
export const RECOMMENDATION_EXPOSURE_MAX_ENTRIES = 1000;
export const RECOMMENDATION_EXPOSURE_TTL_MS = 2 * 60 * 60 * 1000;

/** The entries still in force at `now`: seen in the last two hours, newest 1,000 kept. */
export function liveRecommendationExposure(
  value: Readonly<Record<string, unknown>>,
  now: number
): Record<string, number> {
  return Object.fromEntries(
    Object.entries(value)
      .filter(
        (entry): entry is [string, number] =>
          entry[0].length <= 150 &&
          typeof entry[1] === 'number' &&
          entry[1] <= now &&
          now - entry[1] < RECOMMENDATION_EXPOSURE_TTL_MS
      )
      .slice(-RECOMMENDATION_EXPOSURE_MAX_ENTRIES)
  );
}
