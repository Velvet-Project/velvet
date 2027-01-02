import React, { useRef } from 'react';
import { Menu, type MenuInstance } from '@vidstack/react';
import { DefaultMenuButton } from '@vidstack/react/player/layouts/default';
import { RectangleStackIcon } from '@heroicons/react/24/outline';

import { t } from '@lingui/core/macro';

import { SCENE_VERSION_TRIGGER } from '../app/pages/sceneVersionPicker';
import type { SceneVersionMenuProps } from './SceneVersionMenu';
import { getVersionDisplayParts, versionOptionLabel } from './sceneVersionLabels';

/**
 * The version picker in the player's control bar, as a player menu: the controls stay up while
 * it is open, and it takes focus and keys like the player's other menus.
 */
const PlayerVersionMenu: React.FC<SceneVersionMenuProps & { nested?: boolean }> = ({
  nested = false,
  files,
  activeFileIndex,
  autoQuality,
  onSelectVersion,
}) => {
  const menu = useRef<MenuInstance>(null);
  if (files.length <= 1) return null;
  const activeFile = files.find((file) => file.value === activeFileIndex);
  const activeLabel = activeFile ? versionOptionLabel(activeFile, autoQuality) : '';
  const { badge } = getVersionDisplayParts(activeLabel);
  const trigger = { [SCENE_VERSION_TRIGGER]: '' };

  return (
    <Menu.Root ref={menu} className="vds-menu">
      {nested ? (
        <DefaultMenuButton label={t`Version`} hint={activeLabel} />
      ) : (
        <Menu.Button
          {...trigger}
          aria-label={activeLabel ? t`Version: ${activeLabel}` : t`Version`}
          className="vds-menu-button vds-button group !w-auto min-w-10 !rounded-full !px-2.5 text-pearl-50"
        >
          <span className="flex items-center gap-1.5">
            <RectangleStackIcon aria-hidden="true" className="h-5 w-5 text-pearl-50" />
            {badge ? (
              <span className="rounded-[2px] bg-crimson-600 px-1 py-[1px] text-[9px] font-black uppercase leading-none tracking-normal text-pearl-50">
                {badge}
              </span>
            ) : null}
          </span>
        </Menu.Button>
      )}
      <Menu.Items
        className={
          nested
            ? 'vds-menu-items'
            : 'vds-menu-items max-h-[60vh] w-[min(22rem,calc(100vw-2rem))] overflow-y-auto'
        }
        placement={nested ? null : 'top end'}
        offset={0}
        aria-label={t`Version`}
      >
        <Menu.RadioGroup
          className="vds-radio-group"
          value={String(activeFileIndex)}
          onChange={(value, event) => {
            onSelectVersion(Number(value));
            // A keyboard pick returns focus to the button (close takes the key event for that).
            const key = event?.triggers.findType('keyup') ?? event?.triggers.findType('keydown');
            menu.current?.close(key ?? event);
          }}
        >
          {files.map((file) => (
            <Menu.Radio key={file.value} className="vds-radio" value={String(file.value)}>
              <span className="vds-radio-label min-w-0 truncate">
                {versionOptionLabel(file, autoQuality)}
              </span>
            </Menu.Radio>
          ))}
        </Menu.RadioGroup>
      </Menu.Items>
    </Menu.Root>
  );
};

export default PlayerVersionMenu;
