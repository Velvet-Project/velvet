// @vitest-environment node
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';

import fixture from '../../../platform/velvet/fixtures/home-feed-cases.json';
import { composeHomepageFeed, type HomepageFeedResult } from '../homeFeed';
import { homeFeedCaseInput, type FixtureInput } from './homeFeedCases';

// Web's server composes the VR Hub's Home with these rules, loaded by Node's own type stripping
// (no Vite). Every case runs in a plain node process and must compose as it does here.
const ids = (items: ReadonlyArray<{ id: string }>) => items.map((item) => item.id);
const outline = (result: HomepageFeedResult) => ({
  feed: ids(result.feed),
  continueWatching: ids(result.continueWatching),
  performers: ids(result.performerList),
});

describe('homeFeed.ts in plain Node', () => {
  it('loads with its imports and composes every case as Vitest does', () => {
    const script = `
      import { readFileSync } from 'node:fs';
      const { composeHomepageFeed } = await import(${JSON.stringify(new URL('../homeFeed.ts', import.meta.url).href)});
      const { homeFeedCaseInput } = await import(${JSON.stringify(new URL('./homeFeedCases.ts', import.meta.url).href)});
      const fixture = JSON.parse(readFileSync(${JSON.stringify(
        fileURLToPath(
          new URL('../../../platform/velvet/fixtures/home-feed-cases.json', import.meta.url)
        )
      )}, 'utf8'));
      const ids = (items) => items.map((item) => item.id);
      process.stdout.write(JSON.stringify(fixture.cases.map(({ input }) => {
        const result = composeHomepageFeed(homeFeedCaseInput(input, fixture.constants.discoverySeed));
        return { feed: ids(result.feed), continueWatching: ids(result.continueWatching), performers: ids(result.performerList) };
      })));
    `;
    const output = execFileSync(process.execPath, ['--input-type=module', '-e', script], {
      encoding: 'utf8',
    });
    expect(JSON.parse(output)).toEqual(
      fixture.cases.map(({ input }) =>
        outline(
          composeHomepageFeed(
            homeFeedCaseInput(input as FixtureInput, fixture.constants.discoverySeed)
          )
        )
      )
    );
  });
});
