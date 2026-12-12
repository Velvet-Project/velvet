import { expect, it } from 'vitest';
import { distributeFilmPicks, selectFilmRails } from '../components/FilmRails';
import type { Scene } from '../../../utils/recommendations';

it('reserves a single rail per film without resurfacing dismissed or resuming titles', () => {
  const film = (id: string): Scene => ({ id, title: id, libraryId: 'lib', contentType: 'film' });
  const result = selectFilmRails({
    recent: ['resume', 'excluded', 'hidden', 'pick', 'new'].map(film),
    recommendations: [film('pick'), { ...film('scene'), contentType: 'scene' }],
    continuing: [{ id: 'resume' }],
    excluded: new Set(['excluded']),
    feedback: [
      {
        id: 'hidden',
        kind: 'scene',
        libraryId: 'lib',
        action: 'dismiss',
        updatedAt: '2026-12-11T12:00:00Z',
      },
    ],
  });
  expect(result.recommended.map((s) => s.id)).toEqual(['pick']);
  expect(result.recent.map((s) => s.id)).toEqual(['new']);
  expect([...result.railIds]).toEqual(['excluded', 'pick', 'new']);
});

it('caps phone sections after exclusions and reserves only the films shown', () => {
  const films = Array.from({ length: 20 }, (_, i): Scene => ({
    id: String(i),
    title: String(i),
    libraryId: 'lib',
    contentType: 'film',
  }));
  const input = {
    recent: films,
    recommendations: films,
    continuing: [films[0]],
    excluded: new Set(['1']),
    feedback: [],
  };
  const phone = selectFilmRails({ ...input, mobile: true });
  expect(phone.recommended.map((item) => item.id)).toEqual(['2', '3', '4', '5', '6', '7']);
  expect(phone.recent.map((item) => item.id)).toEqual(['8', '9', '10', '11', '12', '13']);
  expect(selectFilmRails(input).recommended).toHaveLength(8);
});

it('mixes sparse picks in order and keeps full rows and films-only libraries separate', () => {
  const items = Array.from({ length: 16 }, (_, i) => ({
    id: String(i),
    title: String(i),
    libraryId: 'lib',
    feedReason: { type: 'discovery' as const },
  }));
  const films = items.slice(0, 4).map((item) => ({ ...item, contentType: 'film' as const }));
  const scenes = items.slice(4);
  expect(distributeFilmPicks(scenes, [], 4).feed).toBe(scenes);
  expect(distributeFilmPicks(scenes, films, 4).picks).toBe(films);
  expect(distributeFilmPicks([], films.slice(0, 1), 4).picks).toEqual([films[0]]);
  const first = distributeFilmPicks(scenes.slice(0, 8), films.slice(0, 1), 4);
  const next = distributeFilmPicks(scenes, films.slice(0, 2), 4);
  expect(first.picks).toEqual([]);
  expect(first.feed[5]).toBe(films[0]);
  expect(next.feed.slice(0, 9)).toEqual(first.feed);
  expect(next.feed[11]).toBe(films[1]);
  expect(next.feed[0].sectionLabel).toBe('You Might Like');
});
