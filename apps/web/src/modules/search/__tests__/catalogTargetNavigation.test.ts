// @vitest-environment node
import { describe, expect, it } from 'vitest';

import { catalogTargetHref } from '../catalogTargetNavigation';

describe('catalog discovery navigation', () => {
  it('opens film hits on their detail route with an escaped identity', () => {
    expect(
      catalogTargetHref(
        { type: 'detail', entityKind: 'scene', entityId: 'film/1' },
        'library-1',
        'film'
      )
    ).toBe('/film/film%2F1');
  });

  it.each([
    ['scene', '/scene/item-1'],
    ['image', '/images?image=item-1&library=library-1'],
    ['gallery', '/galleries?gallery=item-1&library=library-1'],
    ['performer', '/performer/item-1'],
    ['studio', '/studio/item-1'],
    ['tag', '/scenes?tags=item-1&library=library-1'],
    ['group', '/search?tab=group&targetId=item-1&library=library-1'],
    ['marker', '/search?tab=marker&targetId=item-1&library=library-1'],
    ['file', '/search?tab=file&targetId=item-1&library=library-1'],
    ['folder', '/search?tab=folder&targetId=item-1&library=library-1'],
  ] as const)('maps %s through the shared target contract', (entityKind, href) => {
    expect(catalogTargetHref({ type: 'detail', entityKind, entityId: 'item-1' }, 'library-1')).toBe(
      href
    );
  });
});
