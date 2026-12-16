import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import ContentCategoryDropdown from '../ContentCategoryDropdown';
import type { ContentFilter } from '../../types/filters';

const settingsMock = vi.hoisted(() => ({
  contentCategory: 'gay' as ContentFilter,
  setContentCategory: vi.fn(),
}));

const localeMock = vi.hoisted(() => ({
  locale: 'en',
}));

vi.mock('../../app/context/SettingsProvider', () => ({
  useSettings: () => ({
    contentCategory: settingsMock.contentCategory,
    setContentCategory: settingsMock.setContentCategory,
  }),
}));

vi.mock('../../i18n/LinguiAppProvider', () => ({
  useAppLocale: () => ({
    locale: localeMock.locale,
  }),
}));

describe('ContentCategoryDropdown', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    settingsMock.contentCategory = 'gay';
    localeMock.locale = 'en';
  });

  it.each(['all', 'straight', 'gay', 'trans'] as const)(
    'reflects %s on the toolbar',
    (category) => {
      settingsMock.contentCategory = category;
      const { container } = render(<ContentCategoryDropdown />);
      expect(container.querySelector('[data-category]')).toHaveAttribute('data-category', category);
    }
  );

  it('uses the rainbow icon for the gay category outside Arabic', () => {
    const { container } = render(<ContentCategoryDropdown />);

    expect(container.querySelector('[data-category="gay"]')).toBeTruthy();
    expect(container.querySelector('rect[fill="#E40303"]')).toBeTruthy();
  });

  it('keeps the toolbar neutral in discreet mode', () => {
    localStorage.setItem('velvet.discreetMode', 'on');
    try {
      const { container } = render(<ContentCategoryDropdown />);
      expect(container.querySelector('[data-category]')).toBeNull();
    } finally {
      localStorage.removeItem('velvet.discreetMode');
    }
  });

  it('uses a neutral gay category icon in Arabic', () => {
    localeMock.locale = 'ar';

    const { container } = render(<ContentCategoryDropdown />);

    expect(container.querySelector('rect[fill="#E40303"]')).toBeNull();

    fireEvent.click(screen.getByRole('button', { name: 'Content type: Gay' }));

    expect(screen.getByRole('listbox', { name: 'Content type' })).toBeTruthy();
    expect(container.querySelector('rect[fill="#E40303"]')).toBeNull();
  });
});
