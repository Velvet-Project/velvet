import React from 'react';
import { render, screen } from '@testing-library/react';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import Login from '../Login';

const runtimeConfig = vi.hoisted(() => ({ current: {} as Record<string, unknown> }));

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    isAuthenticated: false,
    login: vi.fn(),
    isLoading: false,
  }),
}));

vi.mock('../../../config/runtime', () => ({
  configService: {
    getConfigSync: () => runtimeConfig.current,
  },
}));

const LOGO_URL = '/branding/logo?v=0123456789abcdef';

const renderLogin = (overrides: Record<string, unknown>) => {
  runtimeConfig.current = {
    VITE_APP_NAME: 'Velvet',
    VITE_CUSTOM_APP_NAME: '',
    VITE_CUSTOM_LOGO_URL: '',
    VITE_DISABLE_AUTH: 'false',
    ...overrides,
  };
  return render(
    <TanStackRouterTestProvider initialEntries={['/login']}>
      <Login />
    </TanStackRouterTestProvider>
  );
};

describe('Login branding', () => {
  beforeEach(() => {
    window.sessionStorage.clear();
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValue({ ok: true, json: async () => ({ administrator: false, oidc: true }) })
    );
  });

  it('keeps the stock Velvet login unchanged when neither setting is present', async () => {
    const { container } = renderLogin({});

    expect(await screen.findByText('Signing you in')).toBeTruthy();
    expect(screen.getByText('Velvet')).toBeTruthy();
    expect(container.querySelector('img')).toBeNull();
    expect(screen.queryByText('Powered by Velvet')).toBeNull();
  });

  it('shows the custom name with a Powered by Velvet line', async () => {
    renderLogin({ VITE_CUSTOM_APP_NAME: 'Example Media' });

    expect(await screen.findByText('Example Media')).toBeTruthy();
    expect(screen.getByText('Powered by Velvet')).toBeTruthy();
  });

  it('replaces the mark with the configured logo and shows Powered by Velvet', async () => {
    const { container } = renderLogin({ VITE_CUSTOM_LOGO_URL: LOGO_URL });

    await screen.findByText('Signing you in');
    expect(container.querySelector(`img[src="${LOGO_URL}"]`)).not.toBeNull();
    expect(screen.getByText('Velvet')).toBeTruthy();
    expect(screen.getByText('Powered by Velvet')).toBeTruthy();
  });
});
