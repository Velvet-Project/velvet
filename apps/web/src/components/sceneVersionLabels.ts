import { t } from '@lingui/core/macro';

import type { SceneVersionOption } from './sceneVersionOptions';

// Shared by the version menus: the player's and the VR player's.

const RESOLUTION_PATTERN = /^(\d{3,4})p$/i;

export const getVersionDisplayParts = (label: string) => {
  const tokens = label.split(/\s+/).filter(Boolean);
  const resolution = tokens.find((token) => RESOLUTION_PATTERN.test(token));
  const resolutionMatch = resolution?.match(RESOLUTION_PATTERN);
  const resolutionValue = resolutionMatch ? Number(resolutionMatch[1]) : 0;
  const labeled4K = tokens.some((token) => /^4k$/i.test(token));

  return {
    badge: resolutionValue >= 2160 || labeled4K ? '4K' : resolutionValue >= 720 ? 'HD' : undefined,
  };
};

/** An option's name; the Auto entry names the quality playing now. */
export const versionOptionLabel = (file: SceneVersionOption, autoQuality?: string) =>
  file.auto ? (autoQuality ? t`Auto · ${autoQuality}` : t`Auto`) : file.label;
