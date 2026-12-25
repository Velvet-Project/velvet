import { describe, expect, it, vi } from 'vitest';

import { installVitePreloadErrorRecovery } from '../preloadErrorRecovery';

describe('installVitePreloadErrorRecovery', () => {
  it('prevents stale Vite chunk errors and reloads once per app version', () => {
    const listeners = new Map<string, EventListener>();
    const addEventListener = vi.fn((type: string, listener: EventListener) => {
      listeners.set(type, listener);
    });
    const removeEventListener = vi.fn();
    const reload = vi.fn();
    const storage = new Map<string, string>();

    const cleanup = installVitePreloadErrorRecovery({
      appVersion: 'v1',
      addEventListener,
      removeEventListener,
      reload,
      storage: {
        getItem: (key) => storage.get(key) ?? null,
        setItem: (key, value) => storage.set(key, value),
      },
    });

    const firstEvent = new Event('vite:preloadError', { cancelable: true });
    listeners.get('vite:preloadError')?.(firstEvent);

    expect(firstEvent.defaultPrevented).toBe(true);
    expect(reload).toHaveBeenCalledTimes(1);

    const secondEvent = new Event('vite:preloadError', { cancelable: true });
    listeners.get('vite:preloadError')?.(secondEvent);

    expect(secondEvent.defaultPrevented).toBe(true);
    expect(reload).toHaveBeenCalledTimes(1);

    cleanup();
    expect(removeEventListener).toHaveBeenCalledWith(
      'vite:preloadError',
      listeners.get('vite:preloadError')
    );
  });

  // Leaving the page fails the chunks it was loading; reloading then would cancel the sign-out.
  it('never reloads while signing out, and keeps its one reload', () => {
    let leaving = true;
    const reload = vi.fn();
    const storage = { getItem: vi.fn(() => null), setItem: vi.fn() };
    const cleanup = installVitePreloadErrorRecovery({ reload, storage, leaving: () => leaving });
    const fail = () => window.dispatchEvent(new Event('vite:preloadError', { cancelable: true }));

    fail();
    expect(reload).not.toHaveBeenCalled();
    expect(storage.setItem).not.toHaveBeenCalled();

    leaving = false;
    fail();
    expect(reload).toHaveBeenCalledTimes(1);
    cleanup();
  });

  it('asks the account state whether the page is signing out', async () => {
    const { beginOfflineLogout } = await import('../../modules/user-data/accountState');
    const reload = vi.fn();
    const storage = { getItem: () => null, setItem: vi.fn() };
    const cleanup = installVitePreloadErrorRecovery({ reload, storage });
    beginOfflineLogout('account');
    window.dispatchEvent(new Event('vite:preloadError', { cancelable: true }));
    expect(reload).not.toHaveBeenCalled();
    cleanup();
  });
});
