import React from 'react';
import { I18nProvider } from '@lingui/react';
import { i18n } from '@lingui/core';
import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import DirectoryLetterRail from '../DirectoryLetterRail';
import { DIRECTORY_LETTERS, railSlots } from '../../modules/browse/directoryLetters';

// The directory's A–Z index on large screens: a vertical rail on the right edge.
const renderRail = (
  available = new Set(['A', 'B', 'M', 'N', 'Z', '#']),
  current = 'M',
  onJump = vi.fn()
) => {
  render(
    <I18nProvider i18n={i18n}>
      <DirectoryLetterRail available={available} current={current} onJump={onJump} />
    </I18nProvider>
  );
  return { onJump, rail: screen.getByRole('navigation', { name: 'A–Z' }) };
};

describe('DirectoryLetterRail', () => {
  it('lists all 27 entries in one vertical column, never a horizontal scroller', () => {
    const { rail } = renderRail();
    const buttons = within(rail).getAllByRole('button');
    expect(buttons.map((button) => button.textContent)).toEqual(DIRECTORY_LETTERS);
    const list = within(rail).getByRole('list');
    expect(list.className).toMatch(/\bflex-col\b/);
    expect(rail.outerHTML).not.toMatch(/overflow-x-auto/);
    expect(rail.className).toMatch(/\bsticky\b/);
  });

  it('dims letters with no entries and leaves them out of the tab order', () => {
    const { rail } = renderRail();
    const c = within(rail).getByRole('button', { name: 'Jump to C' });
    expect(c).toBeDisabled();
    expect(within(rail).getByRole('button', { name: 'Jump to M' })).toBeEnabled();
  });

  it('marks the current letter and makes it the one tab stop', () => {
    const { rail } = renderRail();
    const m = within(rail).getByRole('button', { name: 'Jump to M' });
    expect(m).toHaveAttribute('aria-current', 'true');
    expect(m).toHaveAttribute('tabindex', '0');
    expect(within(rail).getByRole('button', { name: 'Jump to A' })).toHaveAttribute(
      'tabindex',
      '-1'
    );
  });

  it('jumps on click and moves between available letters with the arrow keys', () => {
    const { rail, onJump } = renderRail();
    const m = within(rail).getByRole('button', { name: 'Jump to M' });
    fireEvent.click(m, { detail: 0 });
    expect(onJump).toHaveBeenLastCalledWith('M');
    m.focus();
    fireEvent.keyDown(m, { key: 'ArrowDown' });
    expect(within(rail).getByRole('button', { name: 'Jump to N' })).toHaveFocus();
    fireEvent.keyDown(document.activeElement as Element, { key: 'ArrowDown' });
    // Skips the empty letters between N and Z.
    expect(within(rail).getByRole('button', { name: 'Jump to Z' })).toHaveFocus();
    fireEvent.keyDown(document.activeElement as Element, { key: 'ArrowUp' });
    expect(within(rail).getByRole('button', { name: 'Jump to N' })).toHaveFocus();
    fireEvent.keyDown(document.activeElement as Element, { key: 'Home' });
    expect(within(rail).getByRole('button', { name: 'Jump to #' })).toHaveFocus();
    fireEvent.keyDown(document.activeElement as Element, { key: 'End' });
    expect(within(rail).getByRole('button', { name: 'Jump to Z' })).toHaveFocus();
  });

  it('jumps while dragging down the rail, to the nearest letter with entries', () => {
    const { rail, onJump } = renderRail();
    const list = within(rail).getByRole('list');
    // 27 slots of 20 px.
    list.getBoundingClientRect = () =>
      ({
        top: 100,
        bottom: 640,
        height: 540,
        left: 0,
        right: 24,
        width: 24,
        x: 0,
        y: 100,
      }) as DOMRect;
    list.setPointerCapture = vi.fn();
    fireEvent.pointerDown(list, { clientY: 125, pointerId: 1, button: 0 });
    expect(onJump).toHaveBeenLastCalledWith('A');
    // Over D (empty): the nearest letter with entries is B.
    fireEvent.pointerMove(list, { clientY: 100 + 4 * 20 + 5, pointerId: 1, buttons: 1 });
    expect(onJump).toHaveBeenLastCalledWith('B');
    // Over L (empty): M is nearer than B.
    fireEvent.pointerMove(list, { clientY: 100 + 12 * 20 + 5, pointerId: 1, buttons: 1 });
    expect(onJump).toHaveBeenLastCalledWith('M');
    const calls = onJump.mock.calls.length;
    fireEvent.pointerMove(list, { clientY: 100 + 13 * 20 + 2, pointerId: 1, buttons: 1 });
    // Staying on the same letter does not jump again.
    expect(onJump).toHaveBeenCalledTimes(calls);
    fireEvent.pointerUp(list, { pointerId: 1 });
    fireEvent.pointerMove(list, { clientY: 100 + 25 * 20 + 5, pointerId: 1, buttons: 0 });
    expect(onJump).toHaveBeenCalledTimes(calls);
  });
});

describe('DirectoryLetterRail height', () => {
  it('ends above the bottom of the viewport wherever the rail starts', async () => {
    vi.spyOn(window, 'innerHeight', 'get').mockReturnValue(900);
    let top = 213;
    const rect = vi
      .spyOn(HTMLElement.prototype, 'getBoundingClientRect')
      .mockImplementation(() => ({ top }) as DOMRect);
    const { rail } = renderRail();
    // Lower down at the top of the page: 900 - 213 - 16.
    expect(rail.style.height).toBe('671px');
    // Stuck under the page header once the page scrolls.
    top = 112;
    act(() => {
      document.dispatchEvent(new Event('scroll'));
    });
    await vi.waitFor(() => expect(rail.style.height).toBe('772px'));
    rect.mockRestore();
    vi.restoreAllMocks();
  });
});

describe('rail slots', () => {
  const available = new Set(['A', 'D', 'Z']);

  it('keeps every letter when each gets at least 14 px', () => {
    expect(railSlots(27 * 14, available)).toHaveLength(27);
    expect(railSlots(600, available)).toHaveLength(27);
  });

  it('collapses to every other letter when the viewport is too short, still reaching each', () => {
    const slots = railSlots(27 * 14 - 1, available);
    expect(slots.map((slot) => slot.label)).toEqual(['#', ...'ACEGIKMOQSUWY']);
    // C's slot covers C and D: it jumps to D, the letter there with entries.
    expect(slots.find((slot) => slot.label === 'C')).toMatchObject({ target: 'D' });
    // Y's slot covers Y and Z.
    expect(slots.find((slot) => slot.label === 'Y')).toMatchObject({ target: 'Z' });
    expect(slots.find((slot) => slot.label === 'E')).toMatchObject({ target: null });
  });
});
