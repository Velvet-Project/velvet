import React, { useMemo } from 'react';
import { Menu } from '@vidstack/react';
import {
  DefaultMenuButton,
  DefaultMenuRadioGroup,
  useDefaultLayoutContext,
} from '@vidstack/react/player/layouts/default';
import { t } from '@lingui/core/macro';
import { i18n } from '@lingui/core';

import { audioStreamLabels, type PlaybackAudioStream } from './audioStreamLabels';

interface AudioTrackMenuProps {
  streams: PlaybackAudioStream[];
  /** The stream the session delivers. */
  activeIndex: number;
  onSelect: (index: number) => void;
}

/**
 * The audio-track submenu in the player's settings menu, for a file with two or more audio
 * streams. A pick replaces the session at the playhead with that stream.
 */
const AudioTrackMenu: React.FC<AudioTrackMenuProps> = ({ streams, activeIndex, onSelect }) => {
  const { icons } = useDefaultLayoutContext();
  const locale = i18n.locale;
  const labels = useMemo(() => audioStreamLabels(streams, locale), [streams, locale]);
  if (streams.length < 2) return null;
  const options = streams.map((stream, position) => ({
    label: labels[position],
    value: String(stream.index),
  }));
  const active = streams.findIndex((stream) => stream.index === activeIndex);
  return (
    <Menu.Root className="vds-menu velvet-audio-track-menu">
      <DefaultMenuButton
        label={t`Audio track`}
        hint={active >= 0 ? labels[active] : ''}
        Icon={icons.Menu.Audio}
      />
      <Menu.Items className="vds-menu-items">
        <DefaultMenuRadioGroup
          value={String(activeIndex)}
          options={options}
          onChange={(value) => onSelect(Number(value))}
        />
      </Menu.Items>
    </Menu.Root>
  );
};

export default AudioTrackMenu;
