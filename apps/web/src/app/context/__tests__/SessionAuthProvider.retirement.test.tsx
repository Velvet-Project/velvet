import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createFakeCore, fakeSubject, fakeUser } from '../../../test/fakeCoreSettings';

await vi.hoisted(async () => {
  const { installPendingWork } = await import('../../../test/pendingWork');
  installPendingWork();
});

// A retirement (Core answered 401, or another tab changed account) is a session fact: the
// session is verified again before anything treats it as signed in or out. Protected routes
// wait meanwhile; a lookup that fails then answers signed-out, and one that answers a user
// (the same one included) keeps it and observes that account again. An explicit sign-out
// keeps the account retired until it completes.

const navigate = vi.hoisted(() => vi.fn());
vi.mock('@tanstack/react-router', () => ({
  useLocation: () => ({ pathname: '/scenes', searchStr: '' }),
  useNavigate: () => navigate,
}));
vi.mock('../../../components/HomeRedirect', () => ({ default: () => null }));
vi.mock('../../../platform/auth/logout', () => ({ submitLogout: vi.fn() }));
vi.mock('../../../platform/velvet/playbackSessions', () => ({ clearPlaybackSessions: vi.fn() }));
vi.mock('../../../utils/favorites', () => ({
  hydrateFavoritesCache: vi.fn(async () => ({})),
  moveBrowserFavoritesToCore: vi.fn(async () => false),
}));
vi.mock('../../../utils/userPreferences', () => ({
  loadPreferencesFromCore: vi.fn(async () => ({ recommendationMode: 'account' })),
  migratePreferencesToCore: vi.fn(async () => undefined),
}));
vi.mock('../../../modules/user-data/viewingHistory', () => ({
  hydrateViewingHistory: vi.fn(async () => undefined),
  moveBrowserHistoryToCore: vi.fn(async () => false),
}));
vi.mock('../../../platform/query/playlistQueryOptions', () => ({
  moveBrowserPlaylistsToCore: vi.fn(async () => false),
}));
vi.mock('../../../config/runtime', () => ({
  configService: { getConfigSync: () => ({ VITE_DISABLE_AUTH: 'false' }) },
}));

const alice = {
  id: 'alice',
  email: 'alice@example.test',
  name: 'Alice',
  issuer: 'issuer',
  accountPin: 'a'.repeat(64),
};
const signedIn = () =>
  new Response(JSON.stringify({ authenticated: true, user: alice }), {
    status: 200,
    headers: { 'Content-Type': 'application/json' },
  });
let answer: () => Response | Promise<Response>;
// A held session lookup; other requests (sign-in reads included) never take its place.
let heldLookup: (() => Promise<Response>) | undefined;
const isSessionLookup = (input: unknown, init?: RequestInit) =>
  input === '/auth/user' && init?.cache !== 'no-store';

describe('SessionAuthProvider retirement', () => {
  beforeEach(() => {
    vi.resetModules();
    navigate.mockClear();
    answer = signedIn;
    heldLookup = undefined;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const held = heldLookup;
        if (!held || !isSessionLookup(input, init)) return answer();
        heldLookup = undefined;
        return held();
      })
    );
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  const mount = async (options: { answered?: boolean } = {}) => {
    const { SessionAuthProvider, useSessionAuth } = await import('../SessionAuthProvider');
    const { default: PrivateRoute } = await import('../../../components/PrivateRoute');
    const { queryClient } = await import('../../../platform/query/client');
    const sync = await import('../../../modules/user-data/accountSync');
    const Shown = () => {
      const { isAuthenticated, logout } = useSessionAuth();
      return (
        <>
          <span data-testid="signed-in">{String(isAuthenticated)}</span>
          <button type="button" onClick={logout}>
            sign out
          </button>
        </>
      );
    };
    render(
      <QueryClientProvider client={queryClient}>
        <SessionAuthProvider>
          <Shown />
          <PrivateRoute>
            <p>Private</p>
          </PrivateRoute>
        </SessionAuthProvider>
      </QueryClientProvider>
    );
    if (options.answered !== false) {
      await waitFor(() => expect(screen.getByText('Private')).toBeInTheDocument());
      await waitFor(() => expect(sync.captureAccount().subject).toBe('oidc\0issuer\0alice'));
    }
    return { sync, queryClient };
  };
  // The next session lookup waits until released; later ones answer at once.
  const holdNextLookup = () => {
    let release: (() => void) | undefined;
    heldLookup = () =>
      new Promise<Response>((resolve) => {
        release = () => resolve(signedIn());
      });
    return async () => {
      await waitFor(() => expect(release).toBeTypeOf('function'));
      act(() => release!());
    };
  };
  const checkSession = () => window.dispatchEvent(new Event('velvet-account-check'));
  const verificationRequests = () =>
    vi
      .mocked(fetch)
      .mock.calls.filter(([input, init]) => input === '/auth/user' && init?.cache !== 'no-store')
      .length;

  it('a refetch that fails after a retirement answers signed-out, not the retired account', async () => {
    const { sync, queryClient } = await mount();
    answer = () => new Response(null, { status: 503 });
    act(() => {
      window.dispatchEvent(new Event('velvet-account-denied'));
    });
    await waitFor(() => expect(screen.getByTestId('signed-in').textContent).toBe('false'));
    expect(sync.captureAccount().subject).toBeNull();
    await waitFor(() =>
      expect(navigate).toHaveBeenCalledWith(expect.objectContaining({ to: '/login' }))
    );
    queryClient.clear();
  });

  it('a refetch that answers the same user after a retirement observes the account again', async () => {
    const { sync, queryClient } = await mount();
    act(() => {
      window.dispatchEvent(new Event('velvet-account-denied'));
    });
    await waitFor(() => expect(sync.captureAccount().subject).toBe('oidc\0issuer\0alice'));
    expect(screen.getByTestId('signed-in').textContent).toBe('true');
    queryClient.clear();
  });

  it.each(['velvet-account-denied', 'velvet-account-check'])(
    'protected routes wait while the session is verified after %s, and a user answer never sends to sign-in',
    async (event) => {
      const { sync, queryClient } = await mount();
      const release = holdNextLookup();
      act(() => {
        window.dispatchEvent(new Event(event));
      });
      // The event's own verification takes the hold at once, never a later request.
      expect(heldLookup, 'the verification lookup was not the one held').toBeUndefined();
      expect(screen.getByRole('status')).toHaveTextContent('Loading…');
      expect(screen.queryByText('Private')).not.toBeInTheDocument();
      await release();
      await waitFor(() => expect(screen.getByText('Private')).toBeInTheDocument());
      expect(sync.captureAccount().subject).toBe('oidc\0issuer\0alice');
      expect(navigate).not.toHaveBeenCalled();
      queryClient.clear();
    }
  );

  it.each([
    { session: 'the new account', switchesBack: false },
    { session: 'the original account', switchesBack: true },
  ])(
    'checks again after a refused write confirms a switch and settles on $session',
    async ({ switchesBack }) => {
      const core = createFakeCore();
      const original = fakeUser('alice');
      const next = fakeUser('bob');
      core.cookie = original;
      vi.stubGlobal('fetch', vi.fn(core.fetch));
      const { sync, queryClient } = await mount();
      const { recordViewingHistory } =
        await import('../../../platform/velvet/accountCollectionsSdk');
      const { heldClearGeneration } = await import('../../../modules/user-data/clearGenerations');
      // Sign-in reads the account's generations after a module load idle() cannot see: wait for
      // them, so that read is answered for the original account and the write below is sent.
      await waitFor(() => expect(heldClearGeneration(fakeSubject(original), 'history')).toBe(0));
      await core.idle();
      const before = verificationRequests();
      const oldLookup = core.hold((request) => request.path === '/auth/user', { snapshot: true });
      const finalAccount = switchesBack ? original : next;

      try {
        act(() => checkSession());
        await oldLookup.arrived;
        core.cookie = next;
        await act(async () => {
          await expect(
            recordViewingHistory('scene', { plays: 1, watchedSeconds: 30 })
          ).rejects.toBeInstanceOf(sync.AccountChangedError);
          expect(
            core.requests.some((request) => request.method === 'PUT' && request.status === 409)
          ).toBe(true);
          for (let i = 0; i < 10; i++) checkSession();
          core.cookie = finalAccount;
          oldLookup.release();
        });

        await waitFor(() => expect(screen.getByText('Private')).toBeInTheDocument());
        expect(verificationRequests() - before).toBe(2);
        expect(sync.captureAccount().subject === fakeSubject(finalAccount)).toBe(true);
      } finally {
        core.releaseAll();
        queryClient.clear();
      }
    }
  );

  it('shares one session lookup with ten account checks when the same account answers', async () => {
    const { queryClient } = await mount();
    const before = verificationRequests();
    const verification = Promise.withResolvers<void>();
    answer = async () => {
      await verification.promise;
      return signedIn();
    };

    try {
      act(() => {
        for (let i = 0; i < 10; i++) checkSession();
      });
      await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('Loading…'));
    } finally {
      verification.resolve();
    }
    await waitFor(() => expect(screen.getByText('Private')).toBeInTheDocument());
    expect(verificationRequests() - before).toBe(1);
    queryClient.clear();
  });

  it('signing out keeps the account retired: the cached session is not observed again', async () => {
    const { sync, queryClient } = await mount();
    fireEvent.click(screen.getByRole('button', { name: 'sign out' }));
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(sync.captureAccount().subject).toBeNull();
    expect(sync.captureAccount().settled).toBe(false);
    queryClient.clear();
  });

  it('a retirement during the first session lookup is settled by a lookup made after it', async () => {
    const release = holdNextLookup();
    const { sync, queryClient } = await mount({ answered: false });
    // Core refuses a request before the cold lookup answers; the lookup in flight began before
    // the retirement, so it cannot settle it alone.
    act(() => {
      window.dispatchEvent(new Event('velvet-account-denied'));
    });
    await release();
    await waitFor(() => expect(screen.getByText('Private')).toBeInTheDocument());
    expect(sync.captureAccount().subject).toBe('oidc\0issuer\0alice');
    expect(navigate).not.toHaveBeenCalled();
    queryClient.clear();
  });

  it('a second sign-out click keeps the account being signed out retired', async () => {
    const { sync, queryClient } = await mount();
    fireEvent.click(screen.getByRole('button', { name: 'sign out' }));
    fireEvent.click(screen.getByRole('button', { name: 'sign out' }));
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(sync.captureAccount().subject).toBeNull();
    const { submitLogout } = await import('../../../platform/auth/logout');
    await waitFor(() => expect(submitLogout).toHaveBeenCalledTimes(1));
    queryClient.clear();
  });

  it('signing out while the session is being verified keeps that session account retired', async () => {
    const { sync, queryClient } = await mount();
    const release = holdNextLookup();
    act(() => {
      window.dispatchEvent(new Event('velvet-account-denied'));
    });
    fireEvent.click(screen.getByRole('button', { name: 'sign out' }));
    // The lookup then answers the account being signed out, whose session is not gone yet.
    await release();
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(sync.captureAccount().subject).toBeNull();
    queryClient.clear();
  });
});
