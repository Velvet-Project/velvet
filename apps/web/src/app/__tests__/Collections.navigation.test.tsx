import React, { Suspense } from 'react';
import { QueryClientProvider } from '@tanstack/react-query';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, onTestFinished, vi } from 'vitest';

// About collections on a deployment without a personalization PIN, where the device-local lock
// (tested in personalizationLock.test.ts) shows the stored mode.
vi.mock('../../utils/personalizationLock', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../utils/personalizationLock')>()),
  shownMode: (_digest: string | null, stored: string) => stored,
}));
import { useSettings } from '../context/SettingsProvider';
import { AppProviders } from '../AppProviders';
import MobileMoreSheet from '../../components/MobileMoreSheet';
import PillNav from '../../components/PillNav';
import { appRouter } from '../../platform/router/appRouter';
import { queryClient } from '../../platform/query/client';
import { queryKeys } from '../../platform/query/keys';
import { TanStackRouterTestProvider } from '../../test/TanStackRouterTestProvider';
import {
  AccountChangedError,
  observeOfflineAccount,
  retireOfflineAccount,
} from '../../modules/user-data/accountSync';
import { accountSubject } from '../../platform/query/accountSubject';

const user = { id: 'collection-user', sub: 'collection-user', profile: { sub: 'collection-user' } };
vi.mock('../context/SessionAuthProvider', () => ({
  SessionAuthProvider: ({ children }: { children: React.ReactNode }) => children,
  useSessionAuth: () => ({ user, isAuthenticated: true, isLoading: false }),
}));
vi.mock('@tanstack/react-query-persist-client', () => ({
  PersistQueryClientProvider: QueryClientProvider,
}));
vi.mock('../../hooks/useSessionHistory', () => ({ useSessionHistory: () => ({ history: [] }) }));

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  queryClient.clear();
});
afterEach(() => {
  queryClient.clear();
  vi.restoreAllMocks();
});

it.each([true, false])(
  'uses user-data availability for collection navigation with personalization off (available=%s)',
  async (available) => {
    observeOfflineAccount(accountSubject(user), 'c'.repeat(64));
    onTestFinished(() => retireOfflineAccount());
    let finish!: (value: Response) => void;
    const discovery = new Promise<Response>((resolve) => {
      finish = resolve;
    });
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = new URL(input instanceof Request ? input.url : String(input), location.origin);
      if (url.pathname.includes('/system')) return discovery;
      if (url.pathname === '/auth/user') return Response.json({ authenticated: true, user });
      if (url.pathname === '/api/config') return Response.json({ VITE_ENABLE_COLLECTIONS: false });
      if (url.pathname.includes('/settings/')) return new Response(null, { status: 404 });
      return Response.json({ items: [], nextCursor: null });
    });
    const Collection = appRouter.routesByPath['/collection'].options.component!;
    render(
      <AppProviders>
        <TanStackRouterTestProvider initialEntries={['/collection']}>
          <PillNav />
          <Suspense fallback={<p>Opening collection</p>}>
            <Collection />
          </Suspense>
        </TanStackRouterTestProvider>
      </AppProviders>
    );
    await act(async () => {
      finish(Response.json({ userData: { available } }));
    });
    if (available) {
      const collection = await screen.findByRole('link', { name: 'My Collection' });
      expect(collection).toHaveAttribute('href', '/collection');
      expect(collection.parentElement).toBe(screen.getByRole('navigation', { name: 'Main navigation' }));
      expect(await screen.findByRole('heading', { name: /Collection$/ })).toBeVisible();
      act(() => {
        queryClient.setQueryData(queryKeys.userDataCapability(), false);
      });
    }
    expect(await screen.findByText('Collections are unavailable on this server.')).toBeVisible();
    await waitFor(() =>
      expect(screen.queryAllByRole('link', { name: 'My Collection' })).toHaveLength(0)
    );
  }
);

function PreferencesProbe() {
  const settings = useSettings();
  return (
    <>
      <output>{settings.recommendationMode}</output>
      <button onClick={() => settings.setRecommendationMode('account')}>
        Enable recommendations
      </button>
      <button onClick={() => settings.setRecommendationMode('off')}>Disable recommendations</button>
      <button onClick={() => void settings.clearUserData()}>Clear user data</button>
    </>
  );
}

it('preserves the account collection when recommendations stop; erases it only on explicit clear', async () => {
  // The session provider is stubbed: observe its account as it would, with the gateway's pin.
  observeOfflineAccount(accountSubject(user), 'c'.repeat(64));
  onTestFinished(() => retireOfflineAccount());
  const deletes: string[] = [];
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const url = new URL(input instanceof Request ? input.url : String(input), location.origin);
    const method = init?.method ?? (input instanceof Request ? input.method : 'GET');
    if (method === 'DELETE') {
      deletes.push(url.pathname);
      return new Response(null, { status: 204 });
    }
    if (url.pathname.includes('/system')) return Response.json({ userData: { available: true } });
    if (url.pathname === '/auth/user') return Response.json({ authenticated: true, user });
    if (url.pathname === '/api/config') return Response.json({});
    if (url.pathname.includes('/settings/') && method === 'GET')
      return new Response(null, { status: 404 });
    return Response.json({ items: [], nextCursor: null });
  });
  render(
    <AppProviders>
      <TanStackRouterTestProvider>
        <PillNav />
        <PreferencesProbe />
      </TanStackRouterTestProvider>
    </AppProviders>
  );
  await screen.findAllByRole('link', { name: 'My Collection' });
  fireEvent.click(screen.getByRole('button', { name: 'Enable recommendations' }));
  await screen.findByText('account');
  fireEvent.click(screen.getByRole('button', { name: 'Disable recommendations' }));
  await screen.findByText('off');
  expect(screen.getAllByRole('link', { name: 'My Collection' }).length).toBeGreaterThan(0);
  expect(
    deletes.filter((path) => path === '/api/v1/user-data' || /favorites|playlists/.test(path))
  ).toEqual([]);
  fireEvent.click(screen.getByRole('button', { name: 'Clear user data' }));
  await waitFor(() => expect(deletes).toContain('/api/v1/user-data'));
});

it('never switches off another account when the signed-in account changes during a clear', async () => {
  observeOfflineAccount(accountSubject(user), 'c'.repeat(64));
  onTestFinished(() => retireOfflineAccount());
  let releaseErase!: () => void;
  const erasing = new Promise<void>((resolve) => {
    releaseErase = resolve;
  });
  let switched = false;
  const writesAfterSwitch: string[] = [];
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const url = new URL(input instanceof Request ? input.url : String(input), location.origin);
    const method = init?.method ?? (input instanceof Request ? input.method : 'GET');
    const body = async () =>
      input instanceof Request ? input.clone().text() : String(init?.body ?? '');
    if (method === 'DELETE' && url.pathname === '/api/v1/user-data') {
      await erasing;
      return new Response(null, { status: 204 });
    }
    if (switched && method !== 'GET' && method !== 'HEAD')
      writesAfterSwitch.push(`${method} ${url.pathname} ${await body()}`);
    if (method === 'DELETE') return new Response(null, { status: 204 });
    if (url.pathname.includes('/system')) return Response.json({ userData: { available: true } });
    if (url.pathname === '/auth/user') return Response.json({ authenticated: true, user });
    if (url.pathname === '/api/config') return Response.json({});
    if (url.pathname.includes('/settings/') && method === 'GET')
      return new Response(null, { status: 404 });
    return Response.json({ items: [], nextCursor: null });
  });
  let cleared: Promise<void> | undefined;
  function ClearProbe() {
    const settings = useSettings();
    return (
      <button
        onClick={() => {
          cleared = settings.clearUserData();
          cleared.catch(() => undefined);
        }}
      >
        Clear user data
      </button>
    );
  }
  render(
    <AppProviders>
      <TanStackRouterTestProvider>
        <PillNav />
        <ClearProbe />
      </TanStackRouterTestProvider>
    </AppProviders>
  );
  await screen.findAllByRole('link', { name: 'My Collection' });
  fireEvent.click(screen.getByRole('button', { name: 'Clear user data' }));
  await waitFor(() => expect(cleared).toBeDefined());

  // Another account signs in while the erase is still pending.
  switched = true;
  observeOfflineAccount('oidc\0https://issuer.example\0someone-else', 'd'.repeat(64));
  releaseErase();

  await expect(cleared).rejects.toBeInstanceOf(AccountChangedError);
  expect(writesAfterSwitch.filter((write) => write.includes('recommendationMode'))).toEqual([]);
  expect(Object.keys(localStorage).filter((key) => key.startsWith('userPreferences'))).toEqual([]);
});

it('offers Galleries instead of an Images wall on desktop and mobile without the old gallery flag', async () => {
  vi.spyOn(globalThis, 'fetch').mockImplementation(async () =>
    Response.json({ items: [], nextCursor: null })
  );
  render(
    <AppProviders>
      <TanStackRouterTestProvider initialEntries={['/galleries']}>
        <PillNav />
        <MobileMoreSheet isOpen onClose={() => {}} />
      </TanStackRouterTestProvider>
    </AppProviders>
  );
  await waitFor(() =>
    expect(screen.getAllByRole('link', { name: 'Galleries' }).length).toBeGreaterThan(0)
  );
  expect(
    screen
      .getAllByRole('link', { name: 'Galleries' })
      .every((link) => link.getAttribute('href') === '/galleries')
  ).toBe(true);
  expect(screen.queryByRole('link', { name: 'Images' })).toBeNull();
});

it.each([429, 503])(
  'keeps collection navigation through HTTP %i and retries without a reload',
  async (status) => {
    observeOfflineAccount(accountSubject(user), 'c'.repeat(64));
    onTestFinished(() => retireOfflineAccount());
    let online = false;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = new URL(input instanceof Request ? input.url : String(input), location.origin);
      if (url.pathname.includes('/system'))
        return online
          ? Response.json({ userData: { enabled: true, available: true } })
          : new Response(null, { status, headers: status === 429 ? { 'Retry-After': '1' } : {} });
      if (url.pathname === '/auth/user') return Response.json({ authenticated: true, user });
      if (url.pathname.includes('/settings/')) return new Response(null, { status: 404 });
      return Response.json({ items: [], nextCursor: null });
    });
    const Collection = appRouter.routesByPath['/collection'].options.component!;
    render(
      <AppProviders>
        <TanStackRouterTestProvider initialEntries={['/collection']}>
          <PillNav />
          <Suspense fallback={null}>
            <Collection />
          </Suspense>
        </TanStackRouterTestProvider>
      </AppProviders>
    );
    expect(await screen.findByText('Could not load collections.')).toBeVisible();
    expect(screen.queryByText('Collections are unavailable on this server.')).toBeNull();
    expect(screen.getAllByRole('link', { name: 'My Collection' }).length).toBeGreaterThan(0);
    const retry = screen.getByRole('button', { name: 'Try Again' });
    if (status === 429) {
      expect(screen.getByText(/Too many requests/)).toBeVisible();
      expect(retry).toBeDisabled();
      await waitFor(() => expect(retry).toBeEnabled(), { timeout: 2200 });
    } else expect(screen.getByText(/Collection access could not be verified/)).toBeVisible();
    online = true;
    fireEvent.click(screen.getByRole('button', { name: 'Try Again' }));
    expect(await screen.findByRole('heading', { name: /Collection$/ })).toBeVisible();
  }
);
