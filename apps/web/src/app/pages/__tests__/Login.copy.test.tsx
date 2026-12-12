import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import Login from '../Login';

const loginMock = vi.hoisted(() => vi.fn());

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    isAuthenticated: false,
    login: loginMock,
    isLoading: false,
  }),
}));

vi.mock('../../../config/runtime', () => ({
  configService: {
    getConfigSync: () => ({
      VITE_APP_NAME: 'STASH',
      VITE_DISABLE_AUTH: 'false',
    }),
  },
}));

describe('Login copy', () => {
  beforeEach(() => {
    loginMock.mockClear();
    window.sessionStorage.clear();
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValue({ ok: true, json: async () => ({ administrator: false, oidc: true }) })
    );
  });

  it('offers administrator credentials beside OIDC and explains a rejected password', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce({ ok: true, json: async () => ({ administrator: true, oidc: true }) })
      .mockResolvedValueOnce({ ok: false, status: 401 });
    vi.stubGlobal('fetch', fetchMock);
    render(
      <TanStackRouterTestProvider initialEntries={['/login?returnTo=%2Fadmin']}>
        <Login />
      </TanStackRouterTestProvider>
    );
    fireEvent.change(await screen.findByLabelText('Username'), { target: { value: 'owner' } });
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'wrong-password' } });
    expect(loginMock).not.toHaveBeenCalled();
    expect(
      screen.getByRole('link', { name: 'Sign in with your identity provider' }).getAttribute('href')
    ).toBe('/auth/login?method=oidc&returnTo=%2Fadmin');
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));
    await waitFor(() =>
      expect(screen.getByRole('alert').textContent).toBe('The username or password is incorrect.')
    );
    expect(fetchMock).toHaveBeenLastCalledWith(
      '/auth/administrator',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ username: 'owner', password: 'wrong-password' }),
      })
    );
    expect((screen.getByLabelText('Password') as HTMLInputElement).value).toBe('');
  });

  it('shows a recoverable error when the gateway has no configured sign-in method', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(Response.json({ administrator: false, oidc: false }))
    );
    render(
      <TanStackRouterTestProvider initialEntries={['/login']}>
        <Login />
      </TanStackRouterTestProvider>
    );
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Sign-in is temporarily unavailable.'
    );
    expect(loginMock).not.toHaveBeenCalled();
  });

  it('does not send authentication routes back through the login redirect', async () => {
    render(
      <TanStackRouterTestProvider
        initialEntries={[
          '/login?returnTo=%2Fauth%2Flogin%3FreturnTo%3D%252Flogin%253FreturnTo%253D%25252Fadmin',
        ]}
      >
        <Login />
      </TanStackRouterTestProvider>
    );

    await screen.findByText('Signing you in');
    expect(loginMock).toHaveBeenCalledWith('/');
  });

  it('uses calm sign-in guidance while redirecting', async () => {
    render(
      <TanStackRouterTestProvider initialEntries={['/login']}>
        <Login />
      </TanStackRouterTestProvider>
    );

    expect(await screen.findByText('Signing you in')).toBeTruthy();
    expect(screen.getByText('If nothing opens, refresh this page and try again.')).toBeTruthy();
  });

  it('contains a repeated redirect and requires an explicit retry', async () => {
    window.sessionStorage.setItem(
      'velvet.auth.login-attempt',
      JSON.stringify({ returnTo: '/', attemptedAt: Date.now() })
    );

    render(
      <TanStackRouterTestProvider initialEntries={['/login']}>
        <Login />
      </TanStackRouterTestProvider>
    );

    expect(await screen.findByText('Sign-in did not open')).toBeTruthy();
    expect(loginMock).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole('button', { name: 'Retry sign-in' }));
    expect(loginMock).toHaveBeenCalledTimes(1);
    expect(loginMock).toHaveBeenCalledWith('/');
  });
});
