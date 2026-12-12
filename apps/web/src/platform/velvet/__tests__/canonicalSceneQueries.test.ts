import { QueryClient } from '@tanstack/react-query';
import { expect, it, vi } from 'vitest';
import { findCachedSceneListItem } from '../canonicalSceneQueries';

it('stops at the first usable cached scene without flattening later pages', () => {
  const client = new QueryClient();
  const item = { id: 's', libraryId: 'lib', artworkUrl: '' };
  const later = vi.fn(() => [item]);
  client.setQueryData(['velvet', 'grid'], {
    pages: [
      { items: [{ id: 's' }] },
      { items: [item] },
      {
        get items() {
          return later();
        },
      },
    ],
  });
  later.mockClear();
  expect(findCachedSceneListItem(client, 's')).toBe(item);
  expect(later).not.toHaveBeenCalled();
  expect(findCachedSceneListItem(client, 'missing')).toBeUndefined();
  client.clear();
});
