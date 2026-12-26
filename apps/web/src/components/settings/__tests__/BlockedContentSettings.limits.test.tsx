import React from 'react';
import { render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import type { ExcludedEntities } from '../../../platform/settings/entityExclusions';
import BlockedContentSettings from '../BlockedContentSettings';

const settings = vi.hoisted(() => ({ excludedEntities: {} as ExcludedEntities }));
vi.mock('../../../app/context/SettingsProvider', () => ({
  useSettings: () => ({
    ...settings,
    addExcludedEntity: vi.fn(),
    removeExcludedEntity: vi.fn(),
  }),
}));

const LISTS = [
  ['scenes', 'Scenes', 'Block scenes', 200],
  ['performers', 'Performers', 'Block performers', 50],
  ['studios', 'Studios', null, 50],
  ['tags', 'Tags', 'Block tags', 50],
] as const;

const show = (type: keyof ExcludedEntities, count: number) => {
  settings.excludedEntities = { scenes: [], performers: [], studios: [], tags: [] };
  settings.excludedEntities[type] = Array.from({ length: count }, (_, index) => ({
    id: `${type}-${index}`,
    name: `Name ${index + 1}`,
  }));
  return render(<BlockedContentSettings />);
};

describe('a full block list', () => {
  it.each(LISTS)('says so for %s, and which blocks do not work', (type, label, input, limit) => {
    const below = show(type, limit - 1);
    expect(screen.queryByRole('status')).toBeNull();
    if (input) expect(screen.getByLabelText(input)).toBeEnabled();
    below.unmount();

    const full = show(type, limit);
    expect(screen.getByRole('status')).toHaveTextContent(
      `${label}: you can block up to ${limit}. Unblock one to block another.`
    );
    if (input) expect(screen.getByLabelText(input)).toBeDisabled();
    full.unmount();

    show(type, limit + 2);
    expect(screen.getByRole('status')).toHaveTextContent(
      `${label}: ${limit + 2} blocked, but only the first ${limit} work on Scenes and in search. ` +
        `Not working: Name ${limit + 1}, Name ${limit + 2}. Unblock some you no longer need.`
    );
    if (input) expect(screen.getByLabelText(input)).toBeDisabled();
  });
});
