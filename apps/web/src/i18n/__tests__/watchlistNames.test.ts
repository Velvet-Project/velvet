// @vitest-environment node
import { msg } from '@lingui/core/macro';
import { expect, it } from 'vitest';

import { isWatchlistName } from '../../components/watchlistNames';

const catalogs = import.meta.glob<Record<string, string | string[]>>(
  '../../locales/*/messages.po',
  { eager: true, import: 'messages' }
);

// A list created under a name the app does not know would be offered for creation once more.
it.each(Object.entries(catalogs))('knows the Watchlist by its name in %s', (_path, messages) => {
  const name = [messages[msg`Watchlist`.id!]].flat().join('');
  expect(name).not.toBe('');
  expect(isWatchlistName(name), name).toBe(true);
});

// Lists created under these names exist, so a corrected translation must not replace one.
it.each([
  'Watchlist',
  'Ver más tarde',
  'À regarder',
  'Merkliste',
  '後で見る',
  'Посмотреть позже',
  'برای تماشا',
  'Da guardare',
  'Para assistir',
  'للمشاهدة لاحقا',
  'לצפייה בהמשך',
])('still knows the Watchlist as %s', (name) => {
  expect(isWatchlistName(name)).toBe(true);
});
