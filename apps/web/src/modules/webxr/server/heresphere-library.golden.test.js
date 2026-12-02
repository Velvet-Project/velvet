// @vitest-environment node
// Frozen HereSphere library and scan output. A diff here is a regression: fix the code, never the golden.
import { describe, expect, it } from 'vitest';

import { createHeadsetLibrary } from './headset-library.js';
import {
  FIXTURE_BASE,
  createFixtureCatalog,
  createFixtureOwner,
} from './headset-catalog.fixture.js';
import {
  heresphereListable,
  heresphereSections,
  toHereSphereLibrary,
  toHereSphereScan,
} from './heresphere-transform.js';

const library = ({ owner = 'account', video = '' } = {}) =>
  createHeadsetLibrary({
    catalog: createFixtureCatalog(),
    owner: owner ? createFixtureOwner({ mode: owner }) : null,
    video,
    listable: heresphereListable,
  });

const golden = (name) => `./__golden__/heresphere/${name}.json`;
const json = (value) => `${JSON.stringify(value, null, 2)}\n`;

describe('HereSphere library golden output', () => {
  it.each([
    ['library-owner', {}],
    ['library-no-owner', { owner: null }],
    ['library-vr', { video: 'vr' }],
  ])('%s', async (name, options) => {
    const sections = await heresphereSections(library(options));
    await expect(
      json(toHereSphereLibrary(sections, { baseUrl: FIXTURE_BASE }))
    ).toMatchFileSnapshot(golden(name));
  });

  it('scan-owner', async () => {
    const lib = library();
    const scan = toHereSphereScan(await heresphereSections(lib), {
      baseUrl: FIXTURE_BASE,
      favorites: await lib.favoriteIds(),
      ratings: await lib.ratings(),
    });
    await expect(json(scan)).toMatchFileSnapshot(golden('scan-owner'));
  });
});
