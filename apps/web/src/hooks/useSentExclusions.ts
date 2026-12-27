import { useMemo } from 'react';
import { useSettings } from '../app/context/SettingsProvider';
import { sentExclusions, type SentExclusions } from '../platform/settings/entityExclusions';

/** What the viewer blocked, as the image and gallery reads send it. */
export const useSentExclusions = (): SentExclusions => {
  const { excludedEntities } = useSettings();
  return useMemo(() => sentExclusions(excludedEntities), [excludedEntities]);
};
