import { describe, expect, it } from 'vitest';

import { canonicalSceneBrowseRequest } from '../canonicalSceneBrowseQuery';

// The page and the route loader both build their request here, so admin-only filters are
// gated once for both.
describe('canonicalSceneBrowseRequest admin filters', () => {
  const search = { organization: 'unorganized', fingerprint: 'missing' };

  it('sends provider-match and fingerprint filters for administrators', () => {
    const request = canonicalSceneBrowseRequest(search, { isAdmin: true, vrFilter: 'all' });
    expect(request.sceneOptions).toMatchObject({
      organization: 'unorganized',
      fingerprint: 'missing',
    });
  });

  it('drops them for everyone else', () => {
    const request = canonicalSceneBrowseRequest(search, { isAdmin: false, vrFilter: 'all' });
    expect(request.sceneOptions).not.toHaveProperty('organization');
    expect(request.sceneOptions).not.toHaveProperty('fingerprint');
  });

  it('sends the content category so Core filters the page, and nothing for All', () => {
    expect(
      canonicalSceneBrowseRequest({}, { isAdmin: false, vrFilter: 'all', contentCategory: 'gay' })
        .sceneOptions
    ).toMatchObject({ category: 'gay', limit: 50 });
    expect(
      canonicalSceneBrowseRequest({}, { isAdmin: false, vrFilter: 'all', contentCategory: 'all' })
        .sceneOptions
    ).not.toHaveProperty('category');
  });

  it('ignores unknown fingerprint values', () => {
    const request = canonicalSceneBrowseRequest(
      { fingerprint: 'present' },
      { isAdmin: true, vrFilter: 'all' }
    );
    expect(request.sceneOptions).not.toHaveProperty('fingerprint');
  });
});

it('combines saved location IDs and film filters without exposing admin filters to viewers', () => {
  const a = '00000000-0000-4000-8000-000000000001';
  const b = '00000000-0000-4000-8000-000000000002';
  const search = { sourceId: [a, b, a, 'bad'].join(','), contentType: 'film' };
  expect(
    canonicalSceneBrowseRequest(search, { isAdmin: true, vrFilter: 'vr-only' }).sceneOptions
  ).toMatchObject({ sourceId: [a, b], contentType: 'film', video: 'vr' });
  const viewer = canonicalSceneBrowseRequest(search, {
    isAdmin: false,
    vrFilter: 'all',
  }).sceneOptions;
  expect(viewer).not.toHaveProperty('sourceId');
  expect(viewer.contentType).toBe('film');
});

it('uses a calendar release year independently of the date added on Films', () => {
  const request = (releaseYear: unknown, contentType = 'film') =>
    canonicalSceneBrowseRequest({ releaseYear, contentType }, { isAdmin: false, vrFilter: 'all' })
      .sceneOptions;
  expect(request('1997')).toMatchObject({ releaseYear: 1997 });
  expect(request(1997)).not.toHaveProperty('createdAfter');
  for (const value of ['', 0, '199', '1997extra', ['1997']])
    expect(request(value)).not.toHaveProperty('releaseYear');
  expect(request(1997, 'scene')).not.toHaveProperty('releaseYear');
});

it('requests portrait classification before pagination for flat scenes only', () => {
  const search = { orientation: 'portrait' };
  const viewer = { isAdmin: false, vrFilter: 'all' } as const;
  expect(canonicalSceneBrowseRequest(search, viewer).sceneOptions).toMatchObject({
    orientation: 'portrait',
    contentType: 'scene',
    limit: 50,
  });
  expect(
    canonicalSceneBrowseRequest({ ...search, contentType: 'film' }, viewer).sceneOptions.orientation
  ).toBeUndefined();
  expect(
    canonicalSceneBrowseRequest(search, { ...viewer, vrFilter: 'vr-only' }).sceneOptions
  ).toMatchObject({ orientation: 'portrait', video: 'flat' });
});

it('scopes the saved Clips mode to flat portrait scenes and leaves films available', () => {
  const viewer = { isAdmin: false, vrFilter: 'clips' } as const;
  expect(canonicalSceneBrowseRequest({}, viewer).sceneOptions).toMatchObject({
    video: 'flat',
    orientation: 'portrait',
  });
  const films = canonicalSceneBrowseRequest({ contentType: 'film' }, viewer).sceneOptions;
  expect(films.video).toBeUndefined();
  expect(films.orientation).toBeUndefined();
});
