import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const state = vi.hoisted(() => ({
  calls: [] as string[],
  begins: 0,
  loaded: vi.fn(),
}));

vi.mock('../../../modules/user-data/accountState', () => ({
  beginOfflineLogout: () => {
    state.calls.push('retire');
    state.begins += 1;
    return state.begins === 1;
  },
  finishOfflineAccountRetirement: async () => {
    state.calls.push('finish retirement');
  },
}));
vi.mock('../../../modules/user-data/accountBuckets', () => ({
  publishAccountChange: () => state.calls.push('publish account change'),
}));
vi.mock('../logout', () => ({ submitLogout: () => state.calls.push('submit sign-out') }));
vi.mock('../../velvet/playbackSessions', () => {
  state.loaded();
  throw new Error('The guard must not load the player');
});

const expired = () =>
  new Response(null, { status: 401, headers: { 'X-Velvet-Session-Expired': 'true' } });

describe('an expired session', () => {
  const originalFetch = globalThis.fetch;

  beforeEach(() => {
    vi.resetModules();
    state.calls = [];
    state.begins = 0;
    state.loaded.mockClear();
  });

  afterEach(() => {
    globalThis.fetch = originalFetch;
  });

  const install = async () => {
    globalThis.fetch = vi.fn().mockImplementation(async () => expired());
    const { installSessionExpiryFetchGuard } = await import('../sessionExpiry');
    installSessionExpiryFetchGuard();
  };

  it('retires a loaded player synchronously and signs out just once', async () => {
    const { registerPlaybackCleanup } = await import('../../velvet/playbackCleanup');
    registerPlaybackCleanup(() => state.calls.push('clear playback sessions'));
    await install();
    await globalThis.fetch('/api/v1/libraries');
    expect(state.calls.slice(0, 2)).toEqual(['retire', 'clear playback sessions']);
    await globalThis.fetch('/api/v1/scenes');
    await vi.waitFor(() => expect(state.calls).toContain('submit sign-out'));
    expect(state.calls).toEqual([
      'retire',
      'clear playback sessions',
      'publish account change',
      'finish retirement',
      'submit sign-out',
    ]);
    expect(state.loaded).not.toHaveBeenCalled();
  });

  it.each([false, true])(
    'signs out without loading the player when cleanup throws: %s',
    async (fail) => {
      if (fail) {
        const { registerPlaybackCleanup } = await import('../../velvet/playbackCleanup');
        registerPlaybackCleanup(() => {
          throw new Error('cleanup failed');
        });
      }
      await install();
      await globalThis.fetch('/api/v1/libraries');
      await vi.waitFor(() => expect(state.calls).toContain('submit sign-out'));
      expect(state.loaded).not.toHaveBeenCalled();
      expect(state.calls).toEqual([
        'retire',
        'publish account change',
        'finish retirement',
        'submit sign-out',
      ]);
    }
  );

  it('submits nothing when a sign-out of the page already began', async () => {
    state.begins = 1; // the sign-out button went first
    const { expireSession } = await import('../sessionExpiry');
    await expireSession();
    expect(state.calls).toEqual(['retire']);
  });
});
