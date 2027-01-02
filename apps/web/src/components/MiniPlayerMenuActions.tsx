import React from 'react';
import { t } from '@lingui/core/macro';
import {
  AirPlayButton,
  FullscreenButton,
  GoogleCastButton,
  PIPButton,
  SeekButton,
  useMediaState,
} from '@vidstack/react';
import {
  defaultLayoutIcons as Icons,
  useDefaultLayoutWord,
} from '@vidstack/react/player/layouts/default';

import { SeekBackward10Icon, SeekForward10Icon } from './playerIcons';

// Mounted only while the dock's settings menu is open. Vidstack keeps unsupported
// outputs hidden and routes these requests to the same player as the main controls.
export default function MiniPlayerMenuActions() {
  const pip = useMediaState('pictureInPicture');
  return (
    <>
      <FullscreenButton role="menuitem" className="vds-menu-item">
        <Icons.FullscreenButton.Enter className="vds-icon" />
        {useDefaultLayoutWord('Enter Fullscreen')}
      </FullscreenButton>
      <SeekButton
        seconds={-10}
        role="menuitem"
        className="vds-menu-item"
        aria-label={t`Back 10 seconds`}
      >
        <SeekBackward10Icon className="vds-icon" />
        {t`Back 10 seconds`}
      </SeekButton>
      <SeekButton
        seconds={10}
        role="menuitem"
        className="vds-menu-item"
        aria-label={t`Forward 10 seconds`}
      >
        <SeekForward10Icon className="vds-icon" />
        {t`Forward 10 seconds`}
      </SeekButton>
      <AirPlayButton role="menuitem" className="vds-menu-item">
        <Icons.AirPlayButton.Default className="vds-icon" />
        {useDefaultLayoutWord('AirPlay')}
      </AirPlayButton>
      <GoogleCastButton role="menuitem" className="vds-menu-item">
        <Icons.GoogleCastButton.Default className="vds-icon" />
        {useDefaultLayoutWord('Google Cast')}
      </GoogleCastButton>
      <PIPButton role="menuitem" className="vds-menu-item">
        {pip ? (
          <Icons.PIPButton.Exit className="vds-icon" />
        ) : (
          <Icons.PIPButton.Enter className="vds-icon" />
        )}
        {useDefaultLayoutWord(pip ? 'Exit PiP' : 'Enter PiP')}
      </PIPButton>
    </>
  );
}
