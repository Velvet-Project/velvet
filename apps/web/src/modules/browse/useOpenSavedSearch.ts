import { useNavigate } from '@tanstack/react-router';

import { useSettings } from '../../app/context/SettingsProvider';
import type { SavedSearch } from '../../platform/velvet/savedSearchesSdk';
import { restoreSavedSearch } from './savedSearchState';

/** Reopens a saved search: applies the settings its page reads, then goes to the page (Scenes,
 * Performers or Search). */
export const useOpenSavedSearch = () => {
  const navigate = useNavigate();
  const { setContentCategory, setVRFilter, setWatchedSceneVisibility } = useSettings();
  return (search: SavedSearch) => {
    const restored = restoreSavedSearch(search);
    if (restored.settings.contentCategory) setContentCategory(restored.settings.contentCategory);
    if (restored.settings.vrFilter) setVRFilter(restored.settings.vrFilter);
    if (restored.settings.watchedSceneVisibility)
      setWatchedSceneVisibility(restored.settings.watchedSceneVisibility);
    void navigate({ to: restored.to, search: restored.search });
  };
};
