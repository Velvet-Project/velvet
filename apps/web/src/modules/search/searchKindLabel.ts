import { t } from '@lingui/core/macro';

import type { DiscoveryKind } from '../../platform/velvet/catalogDiscoverySdk';

export const searchKindLabel = (kind: DiscoveryKind): string => {
  const labels: Record<DiscoveryKind, string> = {
    scene: t`Scenes`,
    image: t`Images`,
    gallery: t`Galleries`,
    performer: t`Performers`,
    studio: t`Studios`,
    tag: t`Tags`,
    group: t`Groups`,
    marker: t`Markers`,
    file: t`Files`,
    folder: t`Folders`,
  };
  return labels[kind];
};
