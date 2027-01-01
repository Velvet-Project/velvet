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
  const phone = selectTitleRails({ ...input, pageSize: 6 });
  expect(phone.recommended.map((item) => item.id)).toEqual(['2', '3', '4', '5', '6', '7']);
  expect(phone.railIds.has('8')).toBe(false);
  expect(selectTitleRails(input).recommended).toHaveLength(12);
});

it.each(['film', 'scene'] as const)(
  'keeps a single %s pick and fills only the other row with new titles',
  (type) => {
    const other = type === 'film' ? 'scene' : 'film';
    const item = (id: string, contentType: 'film' | 'scene' = other): Scene => ({
      id,
      title: id,
      libraryId: 'lib',
      contentType,
      created_at: '2026-01-' + id,
    });
    const candidates: Scene[] = [
      item('01'),
      item('03'),
      item('02'),
      item('04', type),
      item('05'),
      { ...item('06'), recommendationSources: ['exploration'] },
    ];
    const result = selectTitleRails({
      recommendations: [item('pick', type), item('05')],
      candidates,
      continuing: [{ id: '03' }],
      excluded: new Set(['05']),
    });
    expect(type === 'film' ? result.newFilms : result.newScenes).toEqual([]);
    expect((type === 'film' ? result.newScenes : result.newFilms).map((s) => s.id)).toEqual([
      '02',
      '01',
    ]);
    expect(result.railIds.has('04')).toBe(false);
    expect(result.railIds.has('06')).toBe(false);
  }
);

it('falls back to both new rows without history and leaves overflow for discovery', () => {
  const candidates: Scene[] = Array.from({ length: 14 }, (_, i) => ({
    id: String(i),
    title: String(i),
    libraryId: 'lib',
    contentType: i % 2 ? 'film' : 'scene',
  }));
  const result = selectTitleRails({
    pageSize: 6,
    recommendations: [],
    candidates,
    continuing: [],
    excluded: new Set(),
  });
  expect(result.newFilms).toHaveLength(6);
  expect(result.newScenes).toHaveLength(6);
  expect(candidates.filter((item) => !result.railIds.has(item.id))).toHaveLength(2);
});

it.each(['film', 'scene'] as const)(
  'uses a full new %s row instead of a sparse pick when possible',
  (contentType) => {
    const candidates = Array.from({ length: 4 }, (_, i) => ({
      id: String(i),
      title: String(i),
      contentType,
    }));
    const result = selectTitleRails({
      recommendations: [{ id: 'pick', title: 'pick', contentType }],
      candidates,
      continuing: [],
      excluded: new Set(),
    });
    expect(contentType === 'film' ? result.newFilms : result.newScenes).toEqual(candidates);
    expect([...result.recommended, ...result.scenes]).toHaveLength(0);
    expect(result.railIds.has('pick')).toBe(false);
  }
);

it.each(['film', 'scene'] as const)(
  'fills a second %s row with distinct recent titles and reserves both rows',
  (contentType) => {
    const items = Array.from({ length: 10 }, (_, i) => ({
      id: String(i),
      title: String(i),
      contentType,
      created_at: '2026-01-' + String(i + 1).padStart(2, '0'),
    }));
    const result = selectTitleRails({
      pageSize: 6,
      recommendations: items.slice(7),
      candidates: [...items, items[5]],
      continuing: [items[6]],
      excluded: new Set(['4']),
    });
    expect([...result.recommended, ...result.scenes]).toEqual(items.slice(7));
    expect([...result.newFilms, ...result.newScenes].map((s) => s.id)).toEqual([
      '5',
      '3',
      '2',
      '1',
      '0',
    ]);
    expect(result.railIds).toEqual(new Set(items.map((item) => item.id)));
  }
);
