import { describe, expect, it } from 'vitest';

import { deovrSectionName } from './deovr-library-tabs.js';
import { headsetSectionName } from './headset-section-names.js';

describe('headsetSectionName', () => {
  it.each([
    [{ key: 'recent' }, 'Recently Added'],
    [{ key: 'latest' }, 'Latest Releases'],
    [{ key: 'flat', page: 2 }, '2D (page 2)'],
    [{ key: 'favorites' }, 'Favorites'],
    [{ key: 'continue' }, 'Continue Watching'],
    [{ key: 'history' }, 'Recently Watched'],
    [{ key: 'mostplayed' }, 'Most Played'],
    [{ key: 'all' }, 'All Scenes'],
    [{ key: 'group', group: 'studio', name: 'Studio One' }, 'Studio: Studio One'],
    [{ key: 'group', group: 'category', name: 'Outdoor' }, 'Category: Outdoor'],
    [{ key: 'entity', name: 'Named', page: 3 }, 'Named (page 3)'],
    [{ key: 'playlist', name: 'Mine' }, 'Mine'],
  ])('%j', (section, expected) => {
    expect(headsetSectionName(section)).toBe(expected);
  });

  it('is the name DeoVR shows', () => {
    expect(deovrSectionName).toBe(headsetSectionName);
  });
});
