import React from 'react';
import { t } from '@lingui/core/macro';
import { DefaultMenuItem } from '@vidstack/react/player/layouts/default';

import type { DirectPlayFailureReason } from '../platform/velvet/browserPlayback';

interface PlayConvertedMenuItemProps {
  onPlayConverted: (reason: DirectPlayFailureReason) => void;
  /** Also offer the HDR color fix (HDR sent to the browser as is). */
  colorFix?: boolean;
  /** Offer "Not playing well?" (only for a copied plan; the server refuses it otherwise). */
  notPlayingWell?: boolean;
}

/**
 * The direct-play escape hatches in the player's settings menu, for a
 * stream the browser plays as is:
 * - "Not playing well?" plays the server's conversion for this session
 *   (`stalled_unverified`, never remembered): the way out when the
 *   automatic check cannot see the picture.
 * - "Colors look wrong?" plays the tone-mapped conversion; the server
 *   remembers it for this device and format (`hdr_display`).
 */
const PlayConvertedMenuItem: React.FC<PlayConvertedMenuItemProps> = ({
  onPlayConverted,
  colorFix = false,
  notPlayingWell = true,
}) => (
  <DefaultMenuItem label={t`Play converted`}>
    <div className="flex flex-col gap-1 p-2 text-sm text-pearl-100">
      {notPlayingWell ? (
        <button
          type="button"
          onClick={() => onPlayConverted('stalled_unverified')}
          className="vds-button w-full justify-start"
        >
          {t`Not playing well? Play converted`}
        </button>
      ) : null}
      {colorFix ? (
        <button
          type="button"
          onClick={() => onPlayConverted('hdr_display')}
          className="vds-button w-full justify-start"
        >
          {t`Colors look wrong? Play converted`}
        </button>
      ) : null}
    </div>
  </DefaultMenuItem>
);

export default PlayConvertedMenuItem;
