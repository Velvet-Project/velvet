// Synchronous composition for Node and the shared conformance fixtures. The browser
// imports the same rules directly and loads the category matcher only when selected.
import { filterContent } from '../../utils/contentCategory.ts';
import * as core from './homeFeedCore.ts';
export * from './homeFeedCore.ts';

export const composeHomepageFeed = (input: core.HomepageFeedInput) =>
  core.composeHomepageFeed(input, filterContent);
export const homepagePersonalHistory = (
  input: Parameters<typeof core.homepagePersonalHistory>[0]
) => core.homepagePersonalHistory(input, filterContent);
export const homepageContinueWatching = (
  input: Parameters<typeof core.homepageContinueWatching>[0]
) => core.homepageContinueWatching(input, filterContent);
