// The player's own icon entry ships all of its icons; these import only the paths they draw.
import React from 'react';
import { Icon } from '@vidstack/react';
import {
  seekBackward10Paths,
  seekForward10Paths,
  theatreModeExitPaths,
  theatreModePaths,
} from 'media-icons';

interface PlayerIconProps {
  className?: string;
}

// The same class as the player library's named icons.
const playerIcon = (paths: string) => {
  const PlayerIcon = ({ className }: PlayerIconProps) => (
    <Icon paths={paths} className={className ? `${className} vds-icon` : 'vds-icon'} />
  );
  return PlayerIcon;
};

export const SeekBackward10Icon = playerIcon(seekBackward10Paths);
export const SeekForward10Icon = playerIcon(seekForward10Paths);
export const TheatreModeIcon = playerIcon(theatreModePaths);
export const TheatreModeExitIcon = playerIcon(theatreModeExitPaths);
