import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { cleanup, render, screen, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import ModuleAvailabilitySettings from '../ModuleAvailabilitySettings';

const mockReadUserDataStatus = vi.fn();
let mockUser: Record<string, unknown> | null = null;

// Core's user-data capabilities, as system info `userData` answers them.
vi.mock('../../../platform/velvet/userDataCapability', () => ({
  userDataStatusQueryOptions: () => ({
    queryKey: ['velvet', 'user-data-status'],
    queryFn: () => mockReadUserDataStatus(),
    retry: false,
  }),
}));

vi.mock('../../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ isAuthenticated: true, user: mockUser }),
}));

const disabledLegacyRuntime = {
  enabled: false,
  state: 'disabled',
  plugins: [],
  modules: { userData: { status: 'disabled', provider: 'plugin' } },
};

const enabledLegacyRuntime = {
  enabled: true,
  state: 'active',
  plugins: [
    {
      id: 'velvet-user-data',
      name: '@velvet-project/velvet-user-data',
      version: '0.1.4',
      status: 'active',
      modules: ['user-data'],
    },
  ],
  modules: {
    userData: {
      status: 'active',
      provider: 'plugin',
      pluginId: 'velvet-user-data',
      clientEntry: '/api/plugins/velvet-user-data/client.js',
    },
  },
};

const coreUserData = {
  available: true,
  enabled: true,
  measuredHistoryAvailable: true,
  savedSearchesAvailable: true,
  clipsAvailable: true,
};

const renderPanel = async ({ legacyRuntime = disabledLegacyRuntime } = {}) => {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      if (String(input) === '/api/plugins') {
        return { ok: true, json: async () => legacyRuntime } as Response;
      }
      throw new Error(`Unexpected request ${String(input)}`);
    })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  render(
    <QueryClientProvider client={queryClient}>
      <TanStackRouterTestProvider initialEntries={['/settings']}>
        <ModuleAvailabilitySettings />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );

  await screen.findByRole('heading', { name: 'Modules' });
  await screen.findByText('User data');
  await queryClient.refetchQueries();
};

describe('ModuleAvailabilitySettings', () => {
  beforeEach(() => {
    mockUser = null;
    mockReadUserDataStatus.mockReset();
  });

  afterEach(() => vi.unstubAllGlobals());

  it("shows Core's user data as active while the legacy Web runtime is off", async () => {
    mockReadUserDataStatus.mockResolvedValue(coreUserData);
    await renderPanel();

    expect(screen.getByText('Active')).toBeTruthy();
    const features = screen.getByRole('list');
    expect(
      within(features)
        .getAllByRole('listitem')
        .map((item) => item.textContent)
    ).toEqual([
      'Watch history and resume positions',
      'Favorites',
      'Saved searches',
      'Saved moments',
    ]);
    expect(screen.queryByText('Unavailable')).toBeNull();
    expect(screen.queryByText('Disabled')).toBeNull();
    expect(screen.queryByText(/Plugin runtime|Legacy Web server plugins/)).toBeNull();
  });

  it('lists only the user-data features Core serves', async () => {
    mockReadUserDataStatus.mockResolvedValue({
      ...coreUserData,
      savedSearchesAvailable: false,
      clipsAvailable: undefined,
    });
    await renderPanel();

    const features = screen.getByRole('list');
    expect(
      within(features)
        .getAllByRole('listitem')
        .map((item) => item.textContent)
    ).toEqual(['Watch history and resume positions', 'Favorites']);
  });

  it('says user data is unavailable when an administrator has not turned it on', async () => {
    mockReadUserDataStatus.mockResolvedValue({ available: false, enabled: false });
    await renderPanel();

    expect(screen.getByText('Unavailable')).toBeTruthy();
    expect(screen.getByText("An administrator hasn't turned on user data.")).toBeTruthy();
    expect(screen.queryByRole('list')).toBeNull();
  });

  it('says user data is unavailable when it is on but the server is not storing it', async () => {
    mockReadUserDataStatus.mockResolvedValue({ available: false, enabled: true });
    await renderPanel();

    expect(screen.getByText('Unavailable')).toBeTruthy();
    expect(
      screen.getByText("User data is turned on, but the server isn't storing it.")
    ).toBeTruthy();
  });

  it('says user data could not be checked when Core does not answer', async () => {
    mockReadUserDataStatus.mockRejectedValue(new Error('offline'));
    await renderPanel();

    expect(
      await screen.findByText("Velvet couldn't check user data with the server.")
    ).toBeTruthy();
    expect(screen.getByText('Unavailable')).toBeTruthy();
  });

  it('shows the legacy Web server plugins only when that runtime is turned on', async () => {
    mockReadUserDataStatus.mockResolvedValue(coreUserData);
    await renderPanel({ legacyRuntime: enabledLegacyRuntime });

    const row = (await screen.findByText('Legacy Web server plugins')).parentElement!;
    expect(within(row).getByText('Active')).toBeTruthy();
  });

  it('links administrators, and only administrators, to Admin plugins', async () => {
    mockReadUserDataStatus.mockResolvedValue(coreUserData);
    await renderPanel();
    expect(screen.queryByRole('link', { name: /Manage plugins/ })).toBeNull();
    cleanup();

    mockUser = { authDisabled: true };
    await renderPanel();
    expect(screen.getByRole('link', { name: /Manage plugins in Administration/ })).toHaveAttribute(
      'href',
      '/admin#plugins'
    );
  });
});
