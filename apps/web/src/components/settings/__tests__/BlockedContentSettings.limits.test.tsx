import React from 'react';
import { act, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import type { ExcludedEntities } from '../../../platform/settings/entityExclusions';
import BlockedContentSettings from '../BlockedContentSettings';

const settings = vi.hoisted(() => ({
  excludedEntities: {} as ExcludedEntities,
  addExcludedEntity: vi.fn(),
}));
vi.mock('../../../app/context/SettingsProvider', () => ({
  useSettings: () => ({
    ...settings,
    removeExcludedEntity: vi.fn(),
  }),
}));
vi.mock('../../../platform/velvet/catalogViewModels', () => ({
  getDefaultVelvetLibraryId: async () => 'library-1',
}));
vi.mock('../../../platform/velvet/catalogDiscoverySdk', () => ({
  searchVelvetCatalog: async () => ({ items: [{ id: 'found', title: 'Found' }] }),
}));

const LISTS = [
  ['scenes', 'Scenes', 'Block scenes', 200],
  ['performers', 'Performers', 'Block performers', 50],
  ['studios', 'Studios', null, 50],
  ['tags', 'Tags', 'Block tags', 50],
] as const;

const block = (type: keyof ExcludedEntities, count: number) => {
  settings.excludedEntities = { scenes: [], performers: [], studios: [], tags: [] };
  settings.excludedEntities[type] = Array.from({ length: count }, (_, index) => ({
    id: `${type}-${index}`,
    name: `Name ${index + 1}`,
  }));
};
const show = (type: keyof ExcludedEntities, count: number) => {
  block(type, count);
  return render(<BlockedContentSettings />);
};
const note = (type: string) => document.getElementById(`block-limit-${type}`);

describe('a full block list', () => {
  it.each(LISTS)('says so for %s, and which blocks do not work', (type, label, input, limit) => {
    const below = show(type, limit - 1);
    // The region is there before its text, so that the text is announced.
    const region = note(type);
    expect(region).toHaveAttribute('role', 'status');
    expect(region).toBeEmptyDOMElement();
    if (input) expect(screen.getByLabelText(input)).toBeEnabled();
    block(type, limit);
    below.rerender(<BlockedContentSettings />);
    expect(note(type)).toBe(region);
    expect(region).toHaveTextContent(
      `${label}: you can block up to ${limit}. Unblock one to block another.`
    );
    if (input) {
      expect(screen.getByLabelText(input)).toBeDisabled();
      expect(screen.getByLabelText(input)).toHaveAccessibleDescription(/you can block up to/);
    }
    below.unmount();

    show(type, limit + 2);
    expect(note(type)).toHaveTextContent(
      `${label}: ${limit + 2} blocked, but only the first ${limit} work on Scenes, Images, Galleries, Performers, Studios, Categories and in search. ` +
        `Not working there: Name ${limit + 1}, Name ${limit + 2}. Unblock some you no longer need.`
    );
    if (input) expect(screen.getByLabelText(input)).toBeDisabled();
  });

  it('names ten blocks that do not work and counts the rest', () => {
    const ten = show('tags', 60);
    expect(note('tags')).toHaveTextContent(/Name 59, Name 60\. Unblock/);
    ten.unmount();
    show('tags', 300);
    expect(note('tags')).toHaveTextContent(/Name 59, Name 60… \(\+240\)\. Unblock/);
  });

  it('keeps the text and offers no result once another browser filled the list', async () => {
    const page = show('performers', 49);
    const input = screen.getByLabelText('Block performers');
    await userEvent.type(input, 'fo');
    expect(await screen.findByRole('button', { name: 'Block performer Found' })).toBeVisible();

    block('performers', 50);
    await act(async () => page.rerender(<BlockedContentSettings />));
    expect(screen.queryByRole('button', { name: 'Block performer Found' })).toBeNull();
    expect(input).toHaveValue('fo');
    expect(note('performers')).toHaveTextContent(/you can block up to 50/);
  });
});
