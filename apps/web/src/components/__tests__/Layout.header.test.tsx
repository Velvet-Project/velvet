import React from 'react';
import { render, screen, within } from '@testing-library/react';
import { TanStackRouterTestProvider } from '../../test/TanStackRouterTestProvider';
import { describe, expect, it, vi } from 'vitest';
import Layout from '../Layout';

const runtimeConfig = vi.hoisted(() => ({ current: {} as Record<string, unknown> }));
const serverName = vi.hoisted(() => ({ current: '' }));

vi.mock('../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    isAuthenticated: true,
    logout: vi.fn(),
  }),
}));

vi.mock('../../app/context/SettingsProvider', () => ({
  useSettings: () => ({
    vrFilter: 'all',
    setVRFilter: vi.fn(),
  }),
}));

vi.mock('../PillNav', () => ({ default: () => <div data-testid="pill-nav" /> }));
vi.mock('../ContentCategoryDropdown', () => ({
  default: () => (
    <button type="button" aria-label="Gender">
      Gender
    </button>
  ),
}));
vi.mock('../QuickSettingsDropdown', () => ({
  default: () => (
    <button type="button" aria-label="Settings">
      Settings
    </button>
  ),
}));
vi.mock('../MobileTabBar', () => ({ default: () => <div data-testid="mobile-tab-bar" /> }));
vi.mock('../UnifiedSearch', () => ({
  default: () => (
    <button type="button" aria-label="Search">
      Search
    </button>
  ),
}));
vi.mock('../PersistentMiniPlayerOverlay', () => ({ default: () => null }));
vi.mock('../../platform/velvet/catalogVisibility', async (original) => ({
  ...(await original<typeof import('../../platform/velvet/catalogVisibility')>()),
  useCatalogVisibility: () => ({ scenes: true, films: true }),
}));
vi.mock('../../platform/velvet/serverName', () => ({
  useServerDisplayName: (brandName: string, signedIn: boolean) =>
    signedIn && serverName.current ? serverName.current : brandName,
}));
vi.mock('../../config/runtime', () => ({
  configService: {
    getConfigSync: () => runtimeConfig.current,
  },
}));

const LOGO_URL = '/branding/logo?v=0123456789abcdef';

const renderHeader = (overrides: Record<string, unknown>) => {
  runtimeConfig.current = {
    VITE_APP_NAME: 'Velvet',
    VITE_CUSTOM_APP_NAME: '',
    VITE_CUSTOM_LOGO_URL: '',
    VITE_DISABLE_AUTH: 'false',
    VITE_HIDE_LOGOUT_BUTTON: false,
    ...overrides,
  };
  render(
    <TanStackRouterTestProvider layout={<Layout />}>
      <div>Home</div>
    </TanStackRouterTestProvider>
  );
  return screen.findByRole('banner');
};

describe('Layout header branding', () => {
  it('names the server in place of the app name when an administrator named it', async () => {
    serverName.current = 'Living room';
    try {
      const banner = await renderHeader({ VITE_CUSTOM_APP_NAME: 'Custom' });
      expect(within(banner).getByText('Living room')).toBeTruthy();
      expect(within(banner).getByRole('link', { name: 'Living room' })).toBeTruthy();
      expect(within(banner).queryByText('Custom')).toBeNull();
    } finally {
      serverName.current = '';
    }
  });

  it('falls back to Velvet instead of the legacy STASH name', async () => {
    const banner = await renderHeader({ VITE_APP_NAME: '' });

    expect(within(banner).getByText('Velvet')).toBeTruthy();
    expect(within(banner).queryByText('STASH')).toBeNull();
  });

  it('shows the custom app name', async () => {
    const banner = await renderHeader({ VITE_CUSTOM_APP_NAME: 'Example Media' });

    expect(within(banner).getByText('Example Media')).toBeTruthy();
  });

  it('keeps the Velvet mark when no logo is configured', async () => {
    const banner = await renderHeader({});

    expect(banner.querySelector('img[src="/velvet-logo.svg"]')).not.toBeNull();
  });

  it('replaces the Velvet mark with the configured logo', async () => {
    const banner = await renderHeader({ VITE_CUSTOM_LOGO_URL: LOGO_URL });

    expect(banner.querySelector(`img[src="${LOGO_URL}"]`)).not.toBeNull();
    expect(banner.querySelector('img[src="/velvet-logo.svg"]')).toBeNull();
  });

  it('names the home logo link with the app name even when the visible name is hidden', async () => {
    const banner = await renderHeader({
      VITE_CUSTOM_APP_NAME: 'Example Media',
      VITE_CUSTOM_LOGO_URL: LOGO_URL,
    });

    // Below the xs breakpoint the visible name is display:none, so the label carries the name.
    const link = within(banner).getByRole('link', { name: 'Example Media' });
    expect(link).toHaveAttribute('aria-label', 'Example Media');
    expect(link.querySelector('img')).toHaveAttribute('alt', '');
  });
});

describe('Layout header actions', () => {
  it('keeps right-side actions ordered as search, gender, video type, settings, logout', async () => {
    const actionNames = within(await renderHeader({}))
      .getAllByRole('button')
      .map((button) => button.getAttribute('aria-label') || button.textContent?.trim() || '');

    const searchIndex = actionNames.lastIndexOf('Search');
    const genderIndex = actionNames.indexOf('Gender');
    const videoTypeIndex = actionNames.indexOf('Video type: All');
    const settingsIndex = actionNames.indexOf('Settings');
    const logoutIndex = actionNames.indexOf('Log out');

    expect(searchIndex).toBeGreaterThanOrEqual(0);
    expect(searchIndex).toBeLessThan(genderIndex);
    expect(genderIndex).toBeLessThan(videoTypeIndex);
    expect(videoTypeIndex).toBeLessThan(settingsIndex);
    expect(settingsIndex).toBeLessThan(logoutIndex);
  });

  it('marks the single responsive search placement for Guided Help', async () => {
    expect((await renderHeader({})).querySelectorAll('[data-help-tour="search"]')).toHaveLength(1);
  });
});
