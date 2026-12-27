// The names the app can have given the Watchlist, one per language: the list keeps the name of the
// language it was created in, and is found again after a change of language. Only add names, never
// remove one: lists made under an old name remain.
const WATCHLIST_NAMES = [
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
];

const normalize = (name: string) => name.trim().toLowerCase();
const known = new Set(WATCHLIST_NAMES.map(normalize));

export const isWatchlistName = (name: string): boolean => known.has(normalize(name));
