import { expect, it } from 'vitest';
import { selectTitleRails } from '../components/FilmRails';
import type { Scene } from '../../../utils/recommendations';

it('reserves a single rail per film without resurfacing excluded or resuming titles', () => {
  const film = (id: string): Scene => ({ id, title: id, libraryId: 'lib', contentType: 'film' });
  const result = selectTitleRails({
    recommendations: [
      film('resume'),
      film('excluded'),
      film('pick'),
      film('pick'),
      { ...film('scene'), contentType: 'scene' },
    ],
    continuing: [{ id: 'resume' }],
    excluded: new Set(['excluded']),
  });
  expect(result.recommended.map((s) => s.id)).toEqual(['pick']);
  expect(result.scenes.map((s) => s.id)).toEqual(['scene']);
  expect([...result.railIds]).toEqual(['excluded', 'resume', 'pick', 'scene']);
});

it('caps phone sections after exclusions and reserves only the films shown', () => {
  const films = Array.from({ length: 20 }, (_, i): Scene => ({
    id: String(i),
    title: String(i),
    libraryId: 'lib',
    contentType: 'film',
  }));
  const input = {
    recommendations: films,
    continuing: [films[0]],
    excluded: new Set(['1']),
  };
  const phone = selectTitleRails({ ...input, mobile: true });
  expect(phone.recommended.map((item) => item.id)).toEqual(['2', '3', '4', '5', '6', '7']);
  expect(phone.railIds.has('8')).toBe(false);
  expect(selectTitleRails(input).recommended).toHaveLength(8);
});
