import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import SyncConsentSettings from '../SyncConsentSettings';
import { VelvetSdkError } from '../../../platform/velvet/velvetSdkError';
import { userDataStatusQueryOptions } from '../../../platform/velvet/userDataCapability';
import { queryKeys } from '../../../platform/query/keys';

const state = vi.hoisted(() => ({
  pin: 'a'.repeat(64),
  choice: vi.fn(),
  update: vi.fn(),
}));
vi.mock('../../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: { accountPin: state.pin } }),
}));
vi.mock('../../../platform/velvet/generated', () => ({
  getSystemInfo: async () => ({
    userData: { enabled: true, available: false, consentRequired: true, syncOffered: true },
  }),
  getUserDataConsent: () => state.choice(),
  setUserDataConsent: (input: unknown) => state.update(input),
}));
vi.mock('../../../platform/velvet/sdkTransport', async () => ({
  VelvetSdkError: (await import('../../../platform/velvet/velvetSdkError')).VelvetSdkError,
  callVelvetSdk: (call: () => unknown) => call(),
  compatibleVelvetSignal: (signal?: AbortSignal) => signal,
}));
afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});
function mount(pin = state.pin, active = false) {
  const client = new QueryClient();
  client.setQueryData(queryKeys.session(), { accountPin: state.pin });
  state.choice.mockResolvedValue({
    accountPin: pin,
    enabled: active,
    capabilities: { enabled: true, available: active },
  });
  state.update.mockRejectedValue(new Error('offline'));
  render(
    <QueryClientProvider client={client}>
      <SyncConsentSettings />
    </QueryClientProvider>
  );
  return client;
}
it('makes no implicit opt-in and binds changes to the active account', async () => {
  mount();
  const button = await screen.findByRole('button', { name: 'Enable sync' });
  expect(state.update).not.toHaveBeenCalled();
  fireEvent.click(button);
  await screen.findByRole('alert');
  expect(state.update).toHaveBeenCalledWith({
    body: { enabled: true, erase: false, expectedAccount: state.pin },
    throwOnError: true,
  });
});
it('keeps stopping sync separate from confirmed erasure', async () => {
  mount(state.pin, true);
  expect(await screen.findByRole('button', { name: 'Turn off sync' })).toBeVisible();
  fireEvent.click(screen.getByRole('button', { name: /Erase server data/ }));
  fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
  expect(state.update).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole('button', { name: /Erase server data/ }));
  fireEvent.click(screen.getByRole('button', { name: 'Turn off sync and erase' }));
  expect(await screen.findByRole('alert')).toHaveTextContent('Erasure could not be confirmed');
  expect(state.update).toHaveBeenCalledWith({
    body: { enabled: false, erase: true, expectedAccount: state.pin },
    throwOnError: true,
  });
});
it('keeps the erase button in its warning color on hover and while busy', async () => {
  mount(state.pin, true);
  fireEvent.click(await screen.findByRole('button', { name: /Erase server data/ }));
  const erase = screen.getByRole('button', { name: 'Turn off sync and erase' });
  const cancel = screen.getByRole('button', { name: 'Cancel' });
  state.update.mockReturnValue(new Promise(() => {}));
  const backgrounds = (button: HTMLElement) =>
    [...button.classList].filter((name) => /(^|:)bg-/.test(name));
  expect(backgrounds(erase)).toEqual(['bg-crimson-700', 'hover:bg-crimson-600']);
  expect(backgrounds(cancel)).toEqual(['hover:bg-noir-700']);
  fireEvent.click(erase);
  expect(erase).toBeDisabled();
  expect(backgrounds(erase)).toEqual(['bg-crimson-700', 'hover:bg-crimson-600']);
  // At half opacity its text would be too faint to read on the warning color.
  expect(erase).toHaveClass('disabled:opacity-70');
  expect(erase).not.toHaveClass('disabled:opacity-50');
});
it('discards consent returned for a different signed-in account', async () => {
  const client = mount('b'.repeat(64), true);
  await waitFor(() => expect(client.getQueryData(queryKeys.userDataStatus())).toBeNull());
  expect(screen.queryByRole('button')).toBeNull();
});

it.each([null, { authDisabled: true }, { tokenId: 'device', id: 'device-account' }])(
  'uses browser storage for a non-account session %j',
  async (user) => {
    const client = new QueryClient();
    client.setQueryData(queryKeys.session(), user);
    const status = await client.fetchQuery(userDataStatusQueryOptions());
    expect(status).toMatchObject({ enabled: true, available: false, syncOffered: false });
    expect(state.choice).not.toHaveBeenCalled();
  }
);
it.each([401, 403, 503])(
  'falls back only for an unauthorized consent request (%i)',
  async (status) => {
    const client = new QueryClient();
    client.setQueryData(queryKeys.session(), { accountPin: state.pin });
    const error = new VelvetSdkError('consent', undefined, { status, method: 'GET' });
    state.choice.mockRejectedValueOnce(error);
    const pending = client.fetchQuery(userDataStatusQueryOptions());
    if (status === 503) await expect(pending).rejects.toBe(error);
    else
      await expect(pending).resolves.toMatchObject({
        enabled: true,
        available: false,
        syncOffered: false,
      });
  }
);
