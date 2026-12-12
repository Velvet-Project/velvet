import { describe, expect, it } from 'vitest';
import { filmBackdrop, sceneCoverDisplay, sceneCoverDisplayUrl } from '../sceneCoverDisplay';

const cover = '/api/v1/libraries/lib-1/generated-assets/cover-1/content';
const backup = '/api/v1/libraries/lib-1/generated-assets/sprite-1/backup-still?v=abc123';

// A ready cover wins, a held cover shows the backup still, and
// anything else is the neutral placeholder.
describe('sceneCoverDisplay', () => {
  it('shows a ready cover, even while a backup is offered', () => {
    expect(
      sceneCoverDisplay({
        artworkState: 'ready',
        artworkUrl: cover,
        artworkWaiting: { backupUrl: backup },
      })
    ).toEqual({ kind: 'cover', url: cover });
  });

  it('shows the backup still while the cover is held', () => {
    expect(
      sceneCoverDisplay({
        artworkState: 'missing',
        artworkUrl: '',
        artworkWaiting: { backupUrl: backup },
      })
    ).toEqual({ kind: 'backup', url: backup });
  });

  it('shows the placeholder while held without a sprite', () => {
    expect(
      sceneCoverDisplay({ artworkState: 'missing', artworkWaiting: { backupUrl: '' } })
    ).toEqual({ kind: 'placeholder' });
  });

  it('shows the placeholder when nothing holds the cover', () => {
    expect(sceneCoverDisplay({ artworkState: 'pending', artworkUrl: '' })).toEqual({
      kind: 'placeholder',
    });
  });

  it('never shows a backup URL that is not the server route', () => {
    for (const backupUrl of [
      'https://elsewhere.example/still.jpg',
      '//elsewhere.example/api/v1/libraries/lib-1/generated-assets/sprite-1/backup-still',
      '/api/v1/libraries/lib-1/generated-assets/sprite-1/content',
    ]) {
      expect(sceneCoverDisplayUrl({ artworkWaiting: { backupUrl } })).toBe('');
    }
  });
});

it('uses only a ready same-provider film backdrop beside an automatic poster', () => {
  const poster = {
    assetId: 'one',
    selected: true,
    source: 'plugin-tmdb',
    status: 'ready' as const,
    width: 600,
    height: 900,
    url: cover,
  };
  const wide = { ...poster, assetId: 'two', selected: false, width: 1600, url: 'wide' };
  const art = { recipeVersion: 'provider-scene-cover-v1', candidates: [poster, wide] };
  expect(filmBackdrop('film', art)).toBe('wide');
  const matched = {
    ...art,
    candidates: [
      { ...wide, selected: true },
      { ...poster, selected: false },
    ],
  };
  expect(filmBackdrop('film', matched)).toBe('wide');
  expect(filmBackdrop('film', matched, 'poster')).toBe(cover);
  expect(filmBackdrop('scene', art)).toBe('');
  expect(filmBackdrop('film', { ...art, recipeVersion: 'manual' })).toBe('');
  for (const candidate of [
    { ...wide, source: 'other' },
    { ...wide, status: 'pending' as const },
    { ...wide, height: 0 },
    { ...wide, width: 600 },
  ]) {
    expect(filmBackdrop('film', { ...art, candidates: [poster, candidate] })).toBe('');
  }
});
