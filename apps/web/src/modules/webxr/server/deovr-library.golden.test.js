// @vitest-environment node
// Frozen DeoVR library output. A diff here is a DeoVR regression: fix the code, never the golden.
import { describe, expect, it } from 'vitest';

import { createDeoVRLibrary, createDeoVRPageCursors } from './deovr-library-tabs.js';
import { createDeoVRUrlAccess } from './deovr-transform.js';
import {
  FIXTURE_BASE,
  createFixtureCatalog,
  createFixtureOwner,
  fixtureUuid,
} from './headset-catalog.fixture.js';

const library = ({ owner = 'account', video = '', featured = true } = {}) =>
  createDeoVRLibrary({
    catalog: createFixtureCatalog({ featured }),
    owner: owner ? createFixtureOwner({ mode: owner }) : null,
    access: createDeoVRUrlAccess({ baseUrl: FIXTURE_BASE }),
    baseUrl: FIXTURE_BASE,
    video,
    cursors: createDeoVRPageCursors(),
  });

const golden = (name) => `./__golden__/deovr/${name}.json`;
const json = (value) => `${JSON.stringify(value, null, 2)}\n`;

describe('DeoVR library golden output', () => {
  it.each([
    ['home-owner', {}],
    ['home-owner-personalization-off', { owner: 'off' }],
    ['home-no-owner', { owner: null }],
    ['home-vr', { video: 'vr' }],
    ['home-flat', { video: 'flat' }],
    ['home-no-featured', { featured: false }],
  ])('%s', async (name, options) => {
    await expect(json(await library(options).home())).toMatchFileSnapshot(golden(name));
  });

  it.each([
    ['recent', 1],
    ['recent', 2],
    ['recent', 3],
    ['latest', 1],
    ['flat', 1],
    ['favorites', 1],
    ['favorites', 2],
    ['continue', 1],
    ['history', 1],
    ['history', 2],
    ['mostplayed', 1],
    ['unknown', 1],
  ])('list %s page %i', async (key, page) => {
    await expect(json(await library().listPage(key, page))).toMatchFileSnapshot(
      golden(`list-${key}-${page}`)
    );
  });

  it.each([['studio'], ['performer'], ['tag']])('%s scenes', async (kind) => {
    const lib = library();
    const pages = [
      await lib.entityScenes(kind, fixtureUuid(900), 'Named', 1),
      await lib.entityScenes(kind, fixtureUuid(900), 'Named', 2),
    ];
    await expect(json(pages)).toMatchFileSnapshot(golden(`entity-${kind}`));
  });

  it('playlist pages', async () => {
    const lib = library();
    const pages = [
      await lib.playlist('list-1', '', 1),
      await lib.playlist('list-1', 'Given name', 1),
      await lib.playlist('list-1', '', 2),
      await lib.playlist('missing', '', 1),
    ];
    await expect(json(pages)).toMatchFileSnapshot(golden('playlist'));
  });

  it('answers null for an unknown entity kind', async () => {
    expect(await library().entityScenes('genre', fixtureUuid(900), 'x', 1)).toBeNull();
  });
});
