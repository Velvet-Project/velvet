import React from 'react';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

const auth = vi.hoisted(() => ({ user: { id: 'u1' } as { id: string } | null }));
vi.mock('../../../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: auth.user }),
}));

import { useVRHubApp } from '../useVRHubApp';

const quest =
  'Mozilla/5.0 (X11; Linux x86_64; Quest 3) AppleWebKit/537.36 (KHTML, like Gecko) OculusBrowser/35.0 Chrome/126.0 VR Safari/537.36';
const desktop =
  'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15';
const hub = { slug: 'vr-hub', name: 'VR Hub', contract: 'webxr-player-v1', apiVersion: '1' };
const driver = {
  slug: 'driver',
  name: 'Driver',
  contract: 'timed-action-driver-v1',
  apiVersion: '1',
};

const wrapper = ({ children }: { children: React.ReactNode }) => (
  <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>
);

const fetchMock = vi.fn();
const setXr = (value: unknown) =>
  Object.defineProperty(navigator, 'xr', { value, configurable: true, writable: true });

beforeEach(() => {
  auth.user = { id: 'u1' };
  fetchMock.mockReset();
  vi.stubGlobal('fetch', fetchMock);
  setXr(undefined);
});
afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  localStorage.clear();
});

const respond = (items: unknown[], status = 200) =>
  fetchMock.mockResolvedValue(new Response(JSON.stringify({ items }), { status }));

it('returns the app on a headset browser', async () => {
  vi.spyOn(navigator, 'userAgent', 'get').mockReturnValue(quest);
  respond([hub]);
  const { result } = renderHook(() => useVRHubApp(), { wrapper });
  await waitFor(() => expect(result.current).toEqual(hub));
});

it('returns null and never fetches on desktop without WebXR', async () => {
  vi.spyOn(navigator, 'userAgent', 'get').mockReturnValue(desktop);
  respond([hub]);
  const { result } = renderHook(() => useVRHubApp(), { wrapper });
  await new Promise((resolve) => setTimeout(resolve, 20));
  expect(result.current).toBeNull();
  expect(fetchMock).not.toHaveBeenCalled();
});

it('returns the app on a desktop browser that supports immersive-vr', async () => {
  vi.spyOn(navigator, 'userAgent', 'get').mockReturnValue(desktop);
  setXr({ isSessionSupported: vi.fn().mockResolvedValue(true) });
  respond([hub]);
  const { result } = renderHook(() => useVRHubApp(), { wrapper });
  await waitFor(() => expect(result.current).toEqual(hub));
});

it('returns null when only a timed-action-driver app is enabled', async () => {
  vi.spyOn(navigator, 'userAgent', 'get').mockReturnValue(quest);
  respond([driver]);
  const { result } = renderHook(() => useVRHubApp(), { wrapper });
  await waitFor(() => expect(fetchMock).toHaveBeenCalled());
  expect(result.current).toBeNull();
});

it('returns null when the apps request is unavailable', async () => {
  vi.spyOn(navigator, 'userAgent', 'get').mockReturnValue(quest);
  respond([], 503);
  const { result } = renderHook(() => useVRHubApp(), { wrapper });
  await waitFor(() => expect(fetchMock).toHaveBeenCalled());
  expect(result.current).toBeNull();
});

it('returns null and never fetches when signed out', async () => {
  auth.user = null;
  vi.spyOn(navigator, 'userAgent', 'get').mockReturnValue(quest);
  respond([hub]);
  const { result } = renderHook(() => useVRHubApp(), { wrapper });
  await new Promise((resolve) => setTimeout(resolve, 20));
  expect(result.current).toBeNull();
  expect(fetchMock).not.toHaveBeenCalled();
});
