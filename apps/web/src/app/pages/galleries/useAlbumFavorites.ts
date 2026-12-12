import { useState } from 'react';
import { useAccountKey } from '../../../platform/query/accountQueries';
import { accountSettingsCacheKey } from '../../../modules/user-data/accountState';

// The user-data plugin has no gallery favorite type. Keep only scoped IDs in
// this tab, never names, images or access tokens. Sign-out retires the key.
function read(key: string) {
  try {
    const value: unknown = JSON.parse(sessionStorage.getItem(key) ?? '[]');
    if (Array.isArray(value))
      return new Set(value.filter((id): id is string => typeof id === 'string'));
  } catch {
    /* Private storage may be unavailable. */
  }
  return new Set<string>();
}

export function useAlbumFavorites(libraryId: string, enabled: boolean) {
  const account = useAccountKey();
  const key =
    enabled && account.settled && account.subject && libraryId
      ? accountSettingsCacheKey('albumFavorites')
      : null;
  const [state, setState] = useState<{ key: string | null; ids: Set<string>; failed: boolean }>(
    () => ({ key, ids: key ? read(key) : new Set(), failed: false })
  );
  if (state.key !== key) setState({ key, ids: key ? read(key) : new Set(), failed: false });
  const token = (id: string) => JSON.stringify([libraryId, id]);
  const has = (id: string) => !!key && key === state.key && state.ids.has(token(id));
  const toggle = (id: string) => {
    if (!key || !id || key !== accountSettingsCacheKey('albumFavorites')) return;
    const ids = new Set(state.ids);
    if (has(id)) ids.delete(token(id));
    else ids.add(token(id));
    try {
      sessionStorage.setItem(key, JSON.stringify([...ids]));
      setState({ key, ids, failed: false });
    } catch {
      setState({ ...state, failed: true });
    }
  };
  return { available: !!key, has, toggle, failed: state.failed };
}
