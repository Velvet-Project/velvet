import { expect, it } from 'vitest';
import { selectFilmRails } from '../components/FilmRails';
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
