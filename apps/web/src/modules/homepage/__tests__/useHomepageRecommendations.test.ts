import { renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { useHomepageRecommendations } from '../hooks/useHomepageRecommendations';

const performersData = {
  findPerformers: {
    performers: [
      { id: 'female', name: 'Female Performer', sceneCount: 1, gender: 'female' },
      {
        id: 'trans-female',
        name: 'Trans Female Performer',
        sceneCount: 1,
        gender: 'transgender_female',
      },
    ],
  },
};

const historyEntry = (id: string, tags: string[], viewedAt: number, genders: string[] = []) => ({
  id,
  title: id,
  viewedAt,
  tags: tags.map((name, index) => ({ id: `${id}-${index}`, name })),
  performers: genders.map((gender, index) => ({
    id: `${id}-p${index}`,
    name: `${id} ${index}`,
    gender,
  })),
});

describe('useHomepageRecommendations performer rail', () => {
  // Core filters the performer directory by the content category (the `category` parameter the
  // feed sends), so the rail shows the list it is given in every mode.
  it.each(['all', 'straight', 'gay', 'trans'] as const)(
    'shows the performers Core returned in %s mode',
    (contentCategory) => {
      const { result } = renderHook(() =>
        useHomepageRecommendations({
          history: [],
          contentCategory,
          vrFilter: 'all',
          recommendationMode: 'off',
          performersData,
          newContentPool: [],
        })
      );

      expect(result.current.performerList.map((performer) => performer.id)).toEqual([
        'female',
        'trans-female',
      ]);
    }
  );
});

describe('useHomepageRecommendations history', () => {
  // Viewing history never passes through Core's filter, so the browser applies the same rule
  // (v2) to it: a solo woman is Straight whatever "ts" a tag holds inside a word, a woman
  // and a man are Straight, two women are Gay, and a scene with no performers and no category tag
  // is in All only.
  it('keeps the history the category lists, by genders first and whole-word tags', async () => {
    const history = [
      historyEntry('big-tits', ['Big Tits'], 4, ['FEMALE']),
      historyEntry('couple', ['Cumming'], 3, ['FEMALE', 'MALE']),
      historyEntry('girls', ['Big Tits'], 2, ['FEMALE', 'FEMALE']),
      historyEntry('untagged', ['Big Tits'], 1),
    ];
    const { result } = renderHook(() =>
      useHomepageRecommendations({
        history,
        contentCategory: 'straight',
        vrFilter: 'all',
        recommendationMode: 'local',
        performersData,
        newContentPool: [],
      })
    );

    expect(result.current.filteredHistory).toEqual([]);
    await waitFor(() =>
      expect(result.current.filteredHistory.map((entry) => entry.id)).toEqual([
        'big-tits',
        'couple',
      ])
    );
  });
});

it('withholds unfiltered history while switching from All and reuses the loaded rules', async () => {
  const history = [historyEntry('one', ['straight'], 2), historyEntry('two', ['gay'], 1)];
  const { result, rerender } = renderHook(
    (contentCategory: 'all' | 'straight' | 'gay') =>
      useHomepageRecommendations({
        history,
        contentCategory,
        vrFilter: 'all',
        recommendationMode: 'local',
        performersData,
        newContentPool: [],
      }).filteredHistory.map((item) => item.id),
    { initialProps: 'all' as const }
  );
  expect(result.current).toEqual(['one', 'two']);
  rerender('straight');
  expect(result.current).toEqual([]);
  await waitFor(() => expect(result.current).toEqual(['one']));
  rerender('gay');
  expect(result.current).toEqual(['two']);
  rerender('all');
  expect(result.current).toEqual(['one', 'two']);
});
