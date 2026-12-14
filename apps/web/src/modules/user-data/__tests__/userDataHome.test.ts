import { beforeEach, describe, expect, it, vi } from 'vitest';

import { VelvetSdkError } from '../../../platform/velvet/sdkTransport';

const session = vi.hoisted(() => ({
  user: null as { id: string; sub?: string } | null,
  capability: true as boolean | null,
}));

vi.mock('../../../platform/query/sessionAuthQueryOptions', () => ({
  getAuthenticatedSessionUser: async () => session.user,
}));
vi.mock('../../../platform/velvet/userDataCapability', () => ({
  readUserDataCapability: async () => session.capability,
}));

import { captureAccount, observeOfflineAccount, retireOfflineAccount } from '../accountState';
import { accountSubject } from '../../../platform/query/accountSubject';
import { accountStorageKey, lastAccountDigest } from '../accountBuckets';
import {
  inUserDataHome,
  lastUserDataHome,
  resetUserDataHome,
  resolveUserDataHome,
} from '../userDataHome';

const coreError = (code: string, status = 503) =>
  new VelvetSdkError('No user data.', code, { status, method: 'GET' });

describe('user data home', () => {
  beforeEach(() => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    session.capability = true;
    resetUserDataHome();
  });

  it('refuses both stores when the cookie no longer matches the captured account', async () => {
    observeOfflineAccount(accountSubject({ id: 'alice', email: '', name: 'Alice' }));
    const account = captureAccount();
    const read = vi.fn();
    session.user = { id: 'bob' };
    try {
      await expect(inUserDataHome(read, read, { account })).rejects.toThrow();
      expect(read).not.toHaveBeenCalled();
    } finally {
      retireOfflineAccount();
    }
  });

  it('keeps signed-out data in the browser without asking Core', async () => {
    session.user = null;
    const core = vi.fn(async () => 'core');

    expect(await inUserDataHome(core, () => 'browser')).toBe('browser');
    expect(core).not.toHaveBeenCalled();
    expect(lastAccountDigest()).toBeNull();
    expect(accountStorageKey('favorites')).toBe('favorites');
  });

  it('uses Core only when server storage is explicitly available', async () => {
    expect(
      await inUserDataHome(
        async () => 'core',
        () => 'browser'
      )
    ).toBe('core');
    expect(await resolveUserDataHome()).toBe('core');
    session.capability = null;
    const core = vi.fn(async () => 'core');
    expect(await inUserDataHome(core, () => 'browser')).toBe('browser');
    expect(core).not.toHaveBeenCalled();
    session.capability = false;
    expect(
      await inUserDataHome(
        async () => 'core',
        () => 'browser'
      )
    ).toBe('browser');
  });

  it('names each account’s browser bucket by a digest, never by its subject', async () => {
    await inUserDataHome(
      async () => undefined,
      () => undefined
    );
    const alice = accountStorageKey('favorites');
    session.user = { id: 'bob', sub: 'bob-sub' };
    await inUserDataHome(
      async () => undefined,
      () => undefined
    );
    const bob = accountStorageKey('favorites');

    expect(alice).toMatch(/^favorites\.account\.[0-9a-f]{32}$/);
    expect(bob).toMatch(/^favorites\.account\.[0-9a-f]{32}$/);
    expect(alice).not.toBe(bob);
    expect(`${alice}${bob}`).not.toContain('alice');
  });

  it('falls back to the browser when Core holds no user data for this sign-in', async () => {
    await resolveUserDataHome();
    for (const error of [coreError('user_data_unavailable'), coreError('command_forbidden', 403)]) {
      const result = await inUserDataHome(
        async () => {
          throw error;
        },
        () => 'browser'
      );
      expect(result).toBe('browser');
      expect(lastUserDataHome()).toBe('core');
    }
  });

  it('stops asking for the collection that requires a plugin upgrade', async () => {
    const core = vi.fn(async () => {
      throw coreError('user_data_upgrade_required');
    });

    const history = { collection: 'history' } as const;
    expect(await inUserDataHome(core, () => 'browser', history)).toBe('browser');
    expect(await inUserDataHome(core, () => 'browser', history)).toBe('browser');
    expect(
      await inUserDataHome(
        () => 'core',
        () => 'browser'
      )
    ).toBe('core');
    expect(core).toHaveBeenCalledTimes(1);
  });

  it('rejects other Core failures instead of hiding them in the browser', async () => {
    const browser = vi.fn(() => 'browser');
    await expect(
      inUserDataHome(async () => {
        throw new Error('Velvet Server could not be reached.');
      }, browser)
    ).rejects.toThrow('could not be reached');
    expect(browser).not.toHaveBeenCalled();
  });
});
