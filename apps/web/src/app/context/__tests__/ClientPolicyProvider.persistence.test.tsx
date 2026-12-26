import { act, render } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { queryKeys } from '../../../platform/query/keys';
import { ClientPolicyProvider } from '../ClientPolicyProvider';

// The saved cache must never be cleared while the same account's page loads: the page can be left
// before it is written again.
const calls = vi.hoisted(() => [] as string[]);
const session = vi.hoisted(() => ({ user: { id: 'alice', sub: 'alice', email: '', name: '' } }));

vi.mock('../../../platform/policy/clientPolicy', async (original) => ({
  ...(await original<typeof import('../../../platform/policy/clientPolicy')>()),
  fetchEffectiveClientPolicy: async () => ({
    expiresAt: '2999-01-01T00:00:00Z',
    cacheTtlSeconds: 300,
    revision: 1,
    rules: { offlineStorageAllowed: true, imagesAllowed: true },
  }),
}));
vi.mock('../../../platform/velvet/librarySelection', async (original) => {
  const actual = await original<typeof import('../../../platform/velvet/librarySelection')>();
  const queryFn = async () => [{ id: 'library-1', name: 'Main' }];
  return {
    ...actual,
    librariesQueryOptions: () => ({ ...actual.librariesQueryOptions(), queryFn }),
  };
});
vi.mock('../SessionAuthProvider', () => ({
  useSessionAuth: () => ({ isAuthenticated: true, isLoading: false, user: session.user }),
}));
vi.mock('../../../platform/router/appRouter', () => ({
  appRouter: { subscribe: () => () => undefined },
}));
vi.mock('../../../platform/query/persistence', () => ({
  setQueryPersistenceAllowed: async (allowed: boolean) => void calls.push(`allowed ${allowed}`),
  revokeQueryPersistence: async (subject: string) => void calls.push(`account ${subject}`),
}));

describe('ClientPolicyProvider and the saved query cache', () => {
  beforeEach(() => {
    calls.length = 0;
    session.user = { id: 'alice', sub: 'alice', email: '', name: '' };
  });

  it('allows saving once the library is known, without a denial first', async () => {
    const client = new QueryClient();
    const view = () => (
      <QueryClientProvider client={client}>
        <ClientPolicyProvider>{null}</ClientPolicyProvider>
      </QueryClientProvider>
    );
    const { rerender, unmount } = render(view());
    await vi.waitFor(() => expect(calls).toContain('allowed true'));
    expect(calls).not.toContain('allowed false');
    expect(client.getQueryData(queryKeys.libraries())).toBeDefined();

    // Another account does end the old one's saves at once.
    calls.length = 0;
    session.user = { id: 'bob', sub: 'bob', email: '', name: '' };
    act(() => rerender(view()));
    expect(calls[0]).toBe('account oidc\0\0bob');
    unmount();
  });
});
