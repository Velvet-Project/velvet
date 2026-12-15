import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { cleanup, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import { getSystemInfo } from '../generated';
import { userDataStatusQueryOptions } from '../userDataCapability';
import { queryKeys } from '../../query/keys';
import { serverNameQueryOptions, useServerDisplayName } from '../serverName';
import { setDiscreetMode } from '../../../modules/discreet/discreetMode';

const systemInfo = vi.hoisted(() => ({ serverName: undefined as string | undefined }));
vi.mock('../generated', () => ({
  getSystemInfo: vi.fn(async () => ({ name: 'Velvet Server', serverName: systemInfo.serverName })),
}));
vi.mock('../sdkTransport', () => ({
  callVelvetSdk: (call: () => unknown) => call(),
  compatibleVelvetSignal: (signal?: AbortSignal) => signal,
}));

afterEach(() => {
  cleanup();
  systemInfo.serverName = undefined;
  setDiscreetMode(false);
});

const Name = ({ signedIn }: { signedIn: boolean }) => (
  <span data-testid="name">{useServerDisplayName('Velvet', signedIn)}</span>
);

const renderName = (signedIn = true) =>
  render(
    <QueryClientProvider client={new QueryClient()}>
      <Name signedIn={signedIn} />
    </QueryClientProvider>
  );

it('shows the server name once a signed-in read answers it', async () => {
  systemInfo.serverName = 'Living room';
  renderName();
  await waitFor(() => expect(screen.getByTestId('name')).toHaveTextContent('Living room'));
});

it('keeps the brand when no server name is set', async () => {
  renderName();
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(screen.getByTestId('name')).toHaveTextContent('Velvet');
});

it('keeps the brand before sign-in', async () => {
  systemInfo.serverName = 'Living room';
  renderName(false);
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(screen.getByTestId('name')).toHaveTextContent('Velvet');
});

it('keeps the brand in discreet mode, since a server name can identify its owner', async () => {
  setDiscreetMode(true);
  systemInfo.serverName = 'Living room';
  renderName();
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(screen.getByTestId('name')).toHaveTextContent('Velvet');
});

it('reuses startup system info without overwriting a later server name edit', async () => {
  const client = new QueryClient();
  systemInfo.serverName = '  Studio  ';
  vi.mocked(getSystemInfo).mockClear();
  await client.fetchQuery(userDataStatusQueryOptions());
  expect(await client.fetchQuery(serverNameQueryOptions())).toBe('Studio');
  expect(getSystemInfo).toHaveBeenCalledTimes(1);
  client.setQueryData(queryKeys.serverName(), 'Edited');
  await client.fetchQuery(userDataStatusQueryOptions(0));
  expect(client.getQueryData(queryKeys.serverName())).toBe('Edited');
  client.clear();
});
