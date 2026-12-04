// @vitest-environment node
import { describe, expect, it } from 'vitest';

import fixture from '../../../platform/velvet/fixtures/content-category-cases.json';
import {
  filterScenesByExcludedEntities,
  normalizeExcludedEntities,
} from '../../../platform/settings/entityExclusions';
import { isSceneInContentCategory, tagContentCategories } from '../../../utils/contentCategory';
import {
  headsetBlockedFilters,
  headsetExcludedEntities,
  headsetSceneBlocked,
  headsetSceneInCategory,
  headsetTagCategories,
} from './headset-account-filters.js';

const CATEGORIES = ['all', 'straight', 'gay', 'trans'];
const scene = (id, performers, tags, extra = {}) => ({
  id,
  performers: performers.map((gender, index) => ({ id: `p${index}`, name: `P${index}`, gender })),
  tags: tags.map((name, index) => ({ id: `t${index}`, name })),
  ...extra,
});

// Representative scenes: list items (no genders), and Core's fixture scenes with genders.
const SCENES = [
  scene('s1', [undefined, undefined], []),
  scene('s2', [undefined], ['Gay', 'Outdoor']),
  scene('s3', [], ['Trans', 'Shemales']),
  scene('s4', [], ['Big Tits', 'Cumming']),
  scene('s5', [undefined], ['Boy-Girl']),
  scene('s6', [], []),
  scene('s7', [undefined], ['TS  ', 'Ｇａｙ']),
  scene('s8', [undefined], ['M/M', 'Straight & Gay']),
  ...fixture.scenes.map((entry, index) => scene(`f${index}`, entry.performers, entry.tags)),
];

describe('the headset copy of Web’s content category rule', () => {
  it.each(fixture.tags)(
    'tag $name names $categories, as Core and Web say',
    ({ name, categories }) => {
      expect(headsetTagCategories(name)).toEqual(categories);
      expect(headsetTagCategories(name)).toEqual(tagContentCategories(name));
    }
  );

  it.each(fixture.keys)('name $name names what Web’s rule says', ({ name }) => {
    expect(headsetTagCategories(name)).toEqual(tagContentCategories(name));
  });

  it('lists every representative scene as Web does under each category', () => {
    for (const category of CATEGORIES) {
      for (const item of SCENES) {
        expect(headsetSceneInCategory(item, category), `${item.id} ${category}`).toBe(
          isSceneInContentCategory(item, category)
        );
      }
    }
  });
});

describe('the headset copy of Web’s blocked content', () => {
  const blocked = {
    scenes: [
      { id: 's1', name: 'One' },
      { id: '  ', name: 'Blank' },
    ],
    studios: [{ id: 'st1', name: 'Studio' }],
    performers: [
      { id: 'p1', name: 'P1' },
      { id: 'p1', name: 'Again' },
    ],
    tags: [{ id: 't1', name: 'Tag' }, { id: 't9' }],
  };
  const items = [
    scene('s1', [], []),
    scene('s2', [undefined, undefined], []),
    scene('s3', [], ['a', 'b']),
    scene('s4', [], [], { studios: [{ id: 'st1', name: 'Studio' }] }),
    scene('s5', [], [], { studio: { id: 'st1', name: 'Studio' } }),
    scene('s6', [undefined], ['a']),
  ];

  it('normalizes the setting as Web does', () => {
    expect(headsetExcludedEntities(blocked)).toEqual(normalizeExcludedEntities(blocked));
    expect(headsetExcludedEntities(null)).toEqual(normalizeExcludedEntities(null));
  });

  it('blocks the scenes Web blocks', () => {
    const excluded = headsetExcludedEntities(blocked);
    const kept = filterScenesByExcludedEntities(items, blocked).map((item) => item.id);
    expect(
      items.filter((item) => !headsetSceneBlocked(item, excluded)).map((item) => item.id)
    ).toEqual(kept);
    expect(kept).toEqual(['s6']);
  });

  it('sends Core the blocked IDs within its bounds, as Web’s browse does', () => {
    const uuid = (index) => `00000000-0000-4000-8000-${String(index).padStart(12, '0')}`;
    const many = (count, offset) =>
      Array.from({ length: count }, (_, index) => ({ id: uuid(offset + index), name: 'x' }));
    const filters = headsetBlockedFilters(
      headsetExcludedEntities({
        scenes: many(210, 0),
        performers: [...many(60, 1000), { id: 'stash-7', name: 'Old' }],
        studios: many(2, 2000),
        tags: [],
      })
    );
    expect(filters.excludeSceneId).toHaveLength(200);
    expect(filters.excludePerformerId).toHaveLength(50);
    expect(filters.excludePerformerId).not.toContain('stash-7');
    expect(filters.excludeStudioId).toEqual([uuid(2000), uuid(2001)]);
    expect(filters).not.toHaveProperty('excludeTagId');
    expect(headsetBlockedFilters(headsetExcludedEntities(null))).toEqual({});
  });
});

describe('headset blocked filters with version 7 ids', () => {
  it('keeps a version 7 blocked ID for Core', () => {
    const id = '0195f3a2-1111-7000-8000-000000000001';
    expect(headsetBlockedFilters({ scenes: [{ id }], tags: [{ id }] })).toEqual({
      excludeSceneId: [id],
      excludeTagId: [id],
    });
  });
});
