import { readFileSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';

import fixture from '../../../platform/velvet/fixtures/home-feed-cases.json';
import {
  composeHomepageFeed,
  CONTINUE_WATCHING_HISTORY_WINDOW,
  HOMEPAGE_FEED_HEADROOM,
  HOMEPAGE_FEED_PAGE_SIZE,
  HOMEPAGE_HISTORY_WINDOW,
  HOMEPAGE_PERFORMER_LIMIT,
  HOMEPAGE_RECOMMENDATION_LIMIT,
  homepagePerformerRailSize,
  homepageSectionSize,
  type HomepageFeedResult,
} from '../homeFeed';
import { seededOrder } from '../../recommendations/feed';
import { isPlaybackCompleted } from '../../playback/playbackProgressReporting';
import {
  RECOMMENDATION_EXPOSURE_MAX_ENTRIES,
  RECOMMENDATION_EXPOSURE_TTL_MS,
} from '../../user-data/recommendationExposure';
import { HOMEPAGE_DISCOVERY_SEED, HOMEPAGE_WEIGHTS } from '../../../utils/recommendations';
import { homeFeedCaseInput, type FixtureInput } from './homeFeedCases';

// The native apps check the same file (api/fixtures/home-feed-cases.json, copied here by
// velvet-sdk:sync). Web's code is the reference: after an intended rule change, rewrite the
// canonical expectations with VELVET_UPDATE_HOME_FEED_CASES=1 npx vitest run homeFeed.fixture,
// review the diff, then run npm run velvet-sdk:sync.

const run = (input: FixtureInput): HomepageFeedResult =>
  composeHomepageFeed(homeFeedCaseInput(input, fixture.constants.discoverySeed));

const ids = (items: ReadonlyArray<{ id: string }>) => items.map((item) => item.id);

const summarize = (result: HomepageFeedResult) => ({
  pool: ids(result.pool),
  recentPool: ids(result.recentPool),
  personalHistory: ids(result.personalHistory),
  recommendations: ids(result.recommendations),
  performers: result.performerList.map((performer) => ({
    id: performer.id,
    reason: 'reason' in performer && performer.reason ? performer.reason : null,
  })),
  featuredPerformer: result.featuredPerformer
    ? {
        id: result.featuredPerformer.id,
        name: result.featuredPerformer.name,
        heading: result.featuredPerformerHeading,
      }
    : null,
  performerRail: ids(result.performerRail),
  feed: result.feed.map((item) => ({
    id: item.id,
    reason: item.feedReason,
    section: item.sectionBreak ? (item.sectionLabel ?? null) : null,
  })),
  continueWatching: ids(result.continueWatching),
  continueWatchingVisible: result.continueWatchingVisible,
});

if (process.env.VELVET_UPDATE_HOME_FEED_CASES) {
  const canonical = resolve(process.cwd(), '../server/api/fixtures/home-feed-cases.json');
  const document = JSON.parse(readFileSync(canonical, 'utf8'));
  for (const item of document.cases) item.expected = summarize(run(item.input));
  for (const item of document.seededOrder.cases)
    item.expected = ids(
      seededOrder(
        item.ids.map((id: string) => ({ id })),
        item.seed
      )
    );
  for (const item of document.playbackCompleted.cases)
    item.completed = isPlaybackCompleted(item.positionSeconds, item.durationSeconds);
  const prettier = await import('prettier');
  const config = await prettier.resolveConfig(resolve(process.cwd(), '.prettierrc.json'));
  writeFileSync(
    canonical,
    await prettier.format(JSON.stringify(document), { ...config, parser: 'json' })
  );
}

describe('home feed cases shared with the native apps', () => {
  it('holds the same constants as Web', () => {
    expect(fixture.constants).toEqual({
      discoverySeed: HOMEPAGE_DISCOVERY_SEED,
      feedPageSize: HOMEPAGE_FEED_PAGE_SIZE,
      feedHeadroom: HOMEPAGE_FEED_HEADROOM,
      historyWindow: HOMEPAGE_HISTORY_WINDOW,
      continueWatchingHistoryWindow: CONTINUE_WATCHING_HISTORY_WINDOW,
      recommendationLimit: HOMEPAGE_RECOMMENDATION_LIMIT,
      performerLimit: HOMEPAGE_PERFORMER_LIMIT,
      performerPicksPerPerformer: 2,
      performerPickPerformers: 3,
      sectionSize: {
        small: homepageSectionSize('small'),
        medium: homepageSectionSize('medium'),
        large: homepageSectionSize('large'),
      },
      performerRailSize: {
        small: homepagePerformerRailSize('small'),
        medium: homepagePerformerRailSize('medium'),
        large: homepagePerformerRailSize('large'),
      },
      homepageWeights: {
        tag: HOMEPAGE_WEIGHTS.TAG_WEIGHT,
        performer: HOMEPAGE_WEIGHTS.PERFORMER_WEIGHT,
        studio: HOMEPAGE_WEIGHTS.STUDIO_WEIGHT,
      },
      exposureTtlMs: RECOMMENDATION_EXPOSURE_TTL_MS,
      exposureMaxEntries: RECOMMENDATION_EXPOSURE_MAX_ENTRIES,
      playbackCompletedFraction: 0.9,
    });
  });

  it('covers every rule with a case, and names only listed rules', () => {
    const rules = new Set(fixture.rules.map((rule) => rule.id));
    const covered = new Set(fixture.cases.flatMap((item) => item.rules));
    expect([...covered].filter((rule) => !rules.has(rule))).toEqual([]);
    expect([...rules].filter((rule) => !covered.has(rule))).toEqual([]);
    expect(new Set(fixture.cases.map((item) => item.name)).size).toBe(fixture.cases.length);
  });

  it.each(fixture.seededOrder.cases)(
    'seeded order $seed of $ids',
    ({ seed, ids: input, expected }) => {
      expect(
        ids(
          seededOrder(
            input.map((id) => ({ id })),
            seed
          )
        )
      ).toEqual(expected);
    }
  );

  it.each(fixture.playbackCompleted.cases)(
    'playback at $positionSeconds of $durationSeconds s is completed: $completed',
    ({ positionSeconds, durationSeconds, completed }) => {
      expect(isPlaybackCompleted(positionSeconds, durationSeconds)).toBe(completed);
    }
  );

  it.each(fixture.cases)('$name', ({ name, input, expected }) => {
    // The shared fixture also runs in the native apps, where the Home minimum is still pending.
    if (name === 'continue watching thresholds') {
      expected = { ...expected, continueWatching: ['r01'] };
    }
    expect(summarize(run(input as FixtureInput))).toEqual(expected);
  });
});
