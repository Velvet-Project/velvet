import { afterEach, describe, expect, it } from 'vitest';
import { plural } from '@lingui/core/macro';

import { dynamicActivate } from '../runtime';
import { formatRemainingTime } from '../../hooks/formatRemainingTime';

// The macro below produces the same message id as the scene count in CanonicalScenes
// (`{total, plural, one {# scene} other {# scenes}}`), so these assertions read the
// shipped catalogs rather than a test fixture.
const sceneCount = (total: number) => plural(total, { one: '# scene', other: '# scenes' });

describe('translated plurals', () => {
  afterEach(async () => {
    await dynamicActivate('en');
  });

  it('uses every Russian plural form for scene counts', async () => {
    await dynamicActivate('ru');

    expect(sceneCount(1)).toBe('1 сцена');
    expect(sceneCount(3)).toBe('3 сцены');
    expect(sceneCount(5)).toBe('5 сцен');
    expect(sceneCount(21)).toBe('21 сцена');
    // Russian groups thousands with a no-break space.
    expect(sceneCount(1500)).toBe(`${new Intl.NumberFormat('ru').format(1500)} сцен`);
  });

  it('uses the Arabic dual and Hebrew two forms', async () => {
    await dynamicActivate('ar');
    expect(sceneCount(2)).toBe('مشهدان');

    await dynamicActivate('he');
    expect(sceneCount(2)).toBe('שתי סצנות');
  });

  it('keeps English singular and plural', () => {
    expect(sceneCount(1)).toBe('1 scene');
    expect(sceneCount(1500)).toBe('1,500 scenes');
  });

  it('translates remaining playback time', async () => {
    await dynamicActivate('ru');

    expect(formatRemainingTime(65 * 60)).toBe('Осталось 1 ч 5 мин');
    expect(formatRemainingTime(12 * 60)).toBe('Осталось 12 мин');
  });
});
