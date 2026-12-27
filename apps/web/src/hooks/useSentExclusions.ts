import { useMemo } from 'react';
import { useSettings } from '../app/context/SettingsProvider';
import { sentExclusions, type SentExclusions } from '../platform/settings/entityExclusions';

/** What the viewer blocked, as the image and gallery reads send it. The same object until the list changes. */
export const useSentExclusions = (): SentExclusions => {
  const { excludedEntities } = useSettings();
  const sent = JSON.stringify(sentExclusions(excludedEntities));
  return useMemo(() => JSON.parse(sent) as SentExclusions, [sent]);
};
