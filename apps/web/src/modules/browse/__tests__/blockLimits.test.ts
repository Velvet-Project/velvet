// @vitest-environment node
import { describe, expect, it } from 'vitest';

import type { ExcludedEntities } from '../../../platform/settings/entityExclusions';
import { searchScope } from '../../search/searchScope';
import {
  canonicalSceneBrowseRequest,
  type CanonicalSceneBrowseViewer,
} from '../canonicalSceneBrowseQuery';

// Core answers 400 to more than these, which used to fail the whole Scenes page.
const LISTS = [
  ['scenes', 'excludeSceneId', 200],
  ['performers', 'excludePerformerId', 50],
  ['studios', 'excludeStudioId', 50],
  ['tags', 'excludeTagId', 50],
] as const;

const ids = (prefix: string, count: number) =>
  Array.from({ length: count }, (_, index) => `${prefix}-${index}`);
const blocks = (counts: Partial<Record<keyof ExcludedEntities, number>>): ExcludedEntities => {
  const list = (type: keyof ExcludedEntities) =>
    ids(type, counts[type] ?? 0).map((id) => ({ id, name: id }));
  return {
    scenes: list('scenes'),
    performers: list('performers'),
    studios: list('studios'),
    tags: list('tags'),
  };
};
const browse = (viewer: Partial<CanonicalSceneBrowseViewer>) =>
  canonicalSceneBrowseRequest({}, { isAdmin: false, vrFilter: 'all', ...viewer }).sceneOptions;

describe('blocks sent with the scene list and with search', () => {
  it.each(LISTS)('sends the first %s up to the limit', (type, parameter, limit) => {
    for (const count of [limit - 1, limit, limit + 1, limit * 3]) {
      const excludedEntities = blocks({ [type]: count });
      const expected = ids(type, count).slice(0, limit);
      expect(browse({ excludedEntities })[parameter]).toEqual(expected);
      expect(searchScope('all', excludedEntities)[parameter]).toEqual(expected);
    }
  });

  it('sends nothing for a viewer without blocks', () => {
    const options = {
      ...browse({ excludedEntities: blocks({}) }),
      ...searchScope('all', blocks({})),
    };
    for (const [, parameter] of LISTS) expect(options).not.toHaveProperty(parameter);
  });

  it('gives the room blocked scenes leave to the scenes watched last', () => {
    // History is oldest first.
    const viewer = { watchedSceneVisibility: 'hide' as const, viewedSceneIds: ids('seen', 100) };
    const sent = (scenes: number) =>
      browse({ ...viewer, excludedEntities: blocks({ scenes }) }).excludeSceneId ?? [];

    expect(sent(0)).toHaveLength(100);
    expect(new Set(sent(100))).toEqual(new Set([...ids('scenes', 100), ...ids('seen', 100)]));
    expect(sent(150)).toHaveLength(200);
    expect(new Set(sent(150))).toEqual(
      new Set([...ids('scenes', 150), ...ids('seen', 100).slice(50)])
    );
    expect(sent(201)).toEqual(ids('scenes', 200));
    // The history itself is not reordered.
    expect(viewer.viewedSceneIds[0]).toBe('seen-0');
  });
});
