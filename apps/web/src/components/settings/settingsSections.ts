import { t } from '@lingui/core/macro';

/**
 * The Settings page's sections, in page order. Each id is the section's deep link:
 * `/settings#privacy` opens the page at Privacy, e.g. `<Link to="/settings" hash="privacy">`.
 */
export const SETTINGS_SECTION_IDS = [
  'playback',
  'browsing',
  'accessibility',
  'privacy',
  'language',
  'devices',
  'help',
  'about',
] as const;

export type SettingsSectionId = (typeof SETTINGS_SECTION_IDS)[number];

export const isSettingsSectionId = (value: string): value is SettingsSectionId =>
  (SETTINGS_SECTION_IDS as readonly string[]).includes(value);

export const getSettingsSectionLabel = (id: SettingsSectionId): string => {
  switch (id) {
    case 'playback':
      return t`Playback`;
    case 'browsing':
      return t`Browsing`;
    case 'accessibility':
      return t`Accessibility`;
    case 'privacy':
      return t`Privacy`;
    case 'language':
      return t`Language`;
    case 'devices':
      return t`Devices & sync`;
    case 'help':
      return t`Help`;
    case 'about':
      return t`About`;
  }
};

/**
 * The section's element id. It is deliberately not the bare hash: the router scrolls the
 * element whose id equals the hash after every navigation, Back and Forward included, which
 * would override the position it has just restored. The Settings page reveals sections itself.
 */
export const settingsSectionElementId = (id: SettingsSectionId): string => `settings-${id}`;

export const settingsSectionHeadingId = (id: SettingsSectionId): string => `settings-${id}-heading`;

/** Scrolls the panel to the top and moves keyboard focus to its heading. */
export const revealSettingsSection = (
  id: SettingsSectionId,
  options: { focus: boolean; smooth: boolean }
): void => {
  const section = document.getElementById(settingsSectionElementId(id));
  if (!section) return;
  document.getElementById('settings-panel')?.scrollIntoView?.({
    block: 'start',
    behavior: options.smooth ? 'smooth' : 'instant',
  });
  if (options.focus) {
    document.getElementById(settingsSectionHeadingId(id))?.focus({ preventScroll: true });
  }
};
