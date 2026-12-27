import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

// One order-independent rule: this device shows the account's
// mode, except "off" while the account's mode is on, a PIN is required (or not known to be
// unneeded) and this device is not unlocked. Only the personalization switch unlocks, once its "on"
// write is stored; ANY observed "off" of the account relocks. The account's document is never
// rewritten by the lock.

const session = vi.hoisted(() => ({
  user: null as { id: string; sub: string; issuer: string; accountPin: string } | null,
}));

vi.mock('../../platform/query/sessionAuthQueryOptions', () => ({
  getAuthenticatedSessionUser: async () => session.user,
}));
vi.mock('../../platform/velvet/userDataCapability', () => ({
  readUserDataCapability: async () => true,
}));
vi.mock(
  '../../platform/velvet/accountCollectionsSdk',
  () => import('../../test/accountCollectionsFake')
);

import * as core from '../../test/accountCollectionsFake';
import { resetUserDataHome, resolveUserDataHome } from '../../modules/user-data/userDataHome';
import { AccountChangedError, observeOfflineAccount } from '../../modules/user-data/accountSync';
import { accountPin, accountSubject } from '../../platform/query/accountSubject';
import {
  capturePersonalizationAccount,
  getUserPreferences,
  learnPersonalizationPinRequired,
  loadPreferencesFromCore,
  readKnownPreferences,
  setUserPreferences,
} from '../userPreferences';

const signIn = async (name = 'alice', pinDigit = 'a') => {
  session.user = {
    id: name,
    sub: `${name}-sub`,
    issuer: 'https://issuer.example',
    accountPin: pinDigit.repeat(64),
  };
  observeOfflineAccount(accountSubject(session.user), accountPin(session.user));
  await resolveUserDataHome();
};

// Core's answer to the PIN status read, through the generated SDK.
let pinRequired: boolean;
const learn = (required: boolean) => {
  pinRequired = required;
  return learnPersonalizationPinRequired();
};

// Holds this device's next PIN status request until the test answers or fails it.
const holdPinRead = () => {
  let respond: ((required: boolean) => void) | undefined;
  let refuse: ((error: Error) => void) | undefined;
  vi.mocked(fetch).mockImplementationOnce(
    () =>
      new Promise<Response>((resolve, reject) => {
        respond = (required) => resolve(Response.json({ required }));
        refuse = reject;
      })
  );
  return {
    issued: () => vi.waitFor(() => expect(respond).toBeDefined()),
    answer: (required: boolean) => respond!(required),
    fail: (error: Error) => refuse!(error),
  };
};
// Lets a late answer run through the SDK and the status record.
const settle = () => new Promise((resolve) => setTimeout(resolve, 20));

// Another device (or a restore) writes the account's document in Core, stamped with its own
// clock as every preference write is; this device reads it.
let remoteClock = 1_000;
const remoteWrite = (mode: 'off' | 'local' | 'account', updatedAt = ++remoteClock) =>
  core.putUserSettings('preferences', {
    ...(core.coreCollections.state.settings.preferences?.value as object | undefined),
    recommendationMode: mode,
    updatedAt,
  });
const remoteMode = async (mode: 'off' | 'local' | 'account', updatedAt?: number) => {
  await remoteWrite(mode, updatedAt);
  return (await loadPreferencesFromCore()).recommendationMode;
};
const unlocked = () =>
  Object.keys(localStorage).some((key) => key.startsWith('personalizationUnlocked'));
// Holds this device's next read of the account in flight until `answer` is called; the read is
// answered with what Core holds at that moment.
const holdNextRead = () => {
  const read = core.getUserSettings.getMockImplementation()!;
  let release: (() => void) | undefined;
  core.getUserSettings.mockImplementationOnce(async (document) => {
    await new Promise<void>((resolve) => {
      release = resolve;
    });
    return read(document);
  });
  const pending = loadPreferencesFromCore();
  return {
    issued: () => vi.waitFor(() => expect(release).toBeDefined()),
    answer: async () => {
      release!();
      return pending;
    },
  };
};
const storedMode = () =>
  (core.coreCollections.state.settings.preferences?.value as { recommendationMode?: string })
    ?.recommendationMode;
const shown = () => getUserPreferences().recommendationMode;

// What usePersonalizationToggle does after valid: true, for the account the check began for: the
// "on" write, with the unlock once it is stored.
const switchOnWithThePin = (account = capturePersonalizationAccount()) =>
  setUserPreferences({ recommendationMode: 'account' }, account, { unlockPersonalization: true });

describe('the device-local personalization lock', () => {
  beforeEach(async () => {
    localStorage.clear();
    sessionStorage.clear();
    core.coreCollections.reset();
    resetUserDataHome();
    vi.clearAllMocks();
    session.user = null;
    observeOfflineAccount(null);
    await resolveUserDataHome();
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => Response.json({ required: pinRequired }))
    );
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('keeps a device off when another device turns personalization on, without rewriting the account', async () => {
    await signIn();
    await learn(true);
    expect(await remoteMode('off')).toBe('off');

    expect(await remoteMode('account')).toBe('off');
    // A change of another field never writes the shown "off" back.
    setUserPreferences({ analyticsOptIn: true });
    await vi.waitFor(() =>
      expect(core.coreCollections.state.settings.preferences?.value).toMatchObject({
        analyticsOptIn: true,
      })
    );
    expect(storedMode()).toBe('account');
    expect(shown()).toBe('off');
    // The PIN status is known, so this is no passing state.
    expect(readKnownPreferences()?.provisional).toBe(false);
  });

  it('stays on after the PIN unlocks it and the account is read back', async () => {
    await signIn();
    await learn(true);
    await remoteMode('off');

    switchOnWithThePin();

    // The unlock exists only once the "on" write is stored.
    await vi.waitFor(() => expect(unlocked()).toBe(true));
    expect(storedMode()).toBe('account');
    expect(shown()).toBe('account');
    expect((await loadPreferencesFromCore()).recommendationMode).toBe('account');
    // A reload of the page keeps the unlock.
    sessionStorage.clear();
    resetUserDataHome();
    await signIn();
    expect((await loadPreferencesFromCore()).recommendationMode).toBe('account');
  });

  it('ignores a stale "off" read this tab issued before the unlock (queue ordering)', async () => {
    await signIn();
    await learn(true);
    await remoteMode('off');
    // A read of the account is issued while the account still says "off".
    const stale = holdNextRead();
    await stale.issued();

    switchOnWithThePin();
    // The "on" write waits behind the read in the account's queue, and the unlock comes only
    // after the write: the read answers "off" before any unlock exists, so it relocks nothing.
    expect(unlocked()).toBe(false);
    await stale.answer();
    await vi.waitFor(() => expect(unlocked()).toBe(true));

    expect(storedMode()).toBe('account');
    expect(shown()).toBe('account');
    expect((await loadPreferencesFromCore()).recommendationMode).toBe('account');
  });

  it('relocks on a stale "off" answered after the unlock (another tab, an extra PIN prompt)', async () => {
    await signIn();
    await learn(true);
    await remoteMode('off');
    switchOnWithThePin();
    await vi.waitFor(() => expect(unlocked()).toBe(true));

    // Another tab's read, issued before the unlock, answers now with the old "off". Any observed
    // "off" relocks: the cost is one more PIN prompt, never personalization shown without it.
    await core.putUserSettings('preferences', {
      ...(core.coreCollections.state.settings.preferences?.value as object),
      recommendationMode: 'off',
    });
    await loadPreferencesFromCore();
    expect(unlocked()).toBe(false);
  });

  it('relocks on a replayed "off" document', async () => {
    await signIn();
    await learn(true);
    await remoteWrite('off', 42);
    await loadPreferencesFromCore();
    const replayed = { ...(core.coreCollections.state.settings.preferences?.value as object) };
    switchOnWithThePin();
    await vi.waitFor(() => expect(unlocked()).toBe(true));

    // Exactly the "off" document seen before the unlock, client timestamp included, is synced.
    await core.putUserSettings('preferences', replayed);
    expect((await loadPreferencesFromCore()).recommendationMode).toBe('off');
    expect(unlocked()).toBe(false);
    // A later synced "on" no longer shows without the PIN.
    expect(await remoteMode('account')).toBe('off');
  });

  it('relocks on a later "off" whatever its clock says', async () => {
    vi.spyOn(Date, 'now').mockReturnValue(1_700_000_000_000);
    await signIn();
    await learn(true);
    await remoteMode('off');
    switchOnWithThePin();
    await vi.waitFor(() => expect(unlocked()).toBe(true));

    // The other device's clock was rolled back: its "off" carries an older time.
    expect(await remoteMode('off', 5)).toBe('off');
    expect(unlocked()).toBe(false);
    expect(await remoteMode('account', 6)).toBe('off');
  });

  it('unlocks and writes only for the account the check began for', async () => {
    await signIn('alice', 'a');
    await learn(true);
    await remoteMode('off');
    const alice = capturePersonalizationAccount();
    // The PIN answer arrives after signing out.
    observeOfflineAccount(null);
    await resolveUserDataHome();

    expect(() =>
      setUserPreferences({ recommendationMode: 'account' }, alice, {
        unlockPersonalization: true,
      })
    ).toThrow(AccountChangedError);
    expect(unlocked()).toBe(false);
    expect(getUserPreferences().recommendationMode).toBe('off');
  });

  it('does not unlock when the account changes before its "on" write is stored', async () => {
    await signIn('alice', 'a');
    await learn(true);
    await remoteMode('off');
    const stale = holdNextRead();
    await stale.issued();
    switchOnWithThePin();
    // Alice signs out while her "on" write still waits in her queue.
    observeOfflineAccount(null);
    await stale.answer().catch(() => undefined);
    await new Promise((resolve) => setTimeout(resolve, 20));

    expect(unlocked()).toBe(false);
  });

  it('fails closed on a fresh device until the PIN status is known', async () => {
    await signIn();
    // Nothing known on this device yet: a synced "on" shows off.
    await core.putUserSettings('preferences', { recommendationMode: 'account' });
    expect((await loadPreferencesFromCore()).recommendationMode).toBe('off');
    // Learning that a PIN is required keeps it off; nothing was unlocked meanwhile.
    await learn(true);
    expect(shown()).toBe('off');
    expect(storedMode()).toBe('account');
    // Were the PIN removed, sync would win.
    await learn(false);
    expect(shown()).toBe('account');
  });

  it('relocks when a synced "off" arrives', async () => {
    await signIn();
    await learn(true);
    await remoteMode('off');
    switchOnWithThePin();
    await vi.waitFor(() => expect(storedMode()).toBe('account'));

    expect(await remoteMode('off')).toBe('off');
    expect(await remoteMode('account')).toBe('off');
  });

  it('relocks when personalization is switched off on this device, which still syncs', async () => {
    await signIn();
    await learn(true);
    await remoteMode('off');
    switchOnWithThePin();
    await vi.waitFor(() => expect(storedMode()).toBe('account'));

    setUserPreferences({ recommendationMode: 'off' });
    await vi.waitFor(() => expect(storedMode()).toBe('off'));
    expect(await remoteMode('account')).toBe('off');
  });

  it('stays locked when an older "not required" status answers after a newer "required" one', async () => {
    await signIn();
    await learn(true);
    await core.putUserSettings('preferences', { recommendationMode: 'account' });
    expect((await loadPreferencesFromCore()).recommendationMode).toBe('off');

    // The older status read is held while Core still says no PIN is needed...
    const olderRead = holdPinRead();
    const older = learnPersonalizationPinRequired();
    await olderRead.issued();
    // ...and a newer one, started after it, lands first: a PIN is required.
    expect(await learn(true)).toBe(true);
    olderRead.answer(false);

    // The older answer is not applied, and its caller gets the newer answer, so nothing switches
    // personalization on without the PIN.
    expect(await older).toBe(true);
    await settle();
    expect(shown()).toBe('off');
    expect(storedMode()).toBe('account');
    expect(unlocked()).toBe(false);
  });

  it('answers a caller whose own status read stalls once a newer read answers', async () => {
    await signIn();
    await learn(true);
    await core.putUserSettings('preferences', { recommendationMode: 'account' });
    await loadPreferencesFromCore();

    const olderRead = holdPinRead();
    const older = learnPersonalizationPinRequired();
    await olderRead.issued();
    // The older request never answers; the newer one says a PIN is required.
    expect(await learn(true)).toBe(true);

    expect(await older).toBe(true);
    expect(shown()).toBe('off');
  });

  it('keeps the newer answer when an older status read fails after it', async () => {
    await signIn();
    await learn(true);
    await core.putUserSettings('preferences', { recommendationMode: 'account' });
    await loadPreferencesFromCore();

    const olderRead = holdPinRead();
    const older = learnPersonalizationPinRequired();
    await olderRead.issued();
    expect(await learn(true)).toBe(true);
    olderRead.fail(new TypeError('network'));

    // The older caller has the newer answer, not its own request's failure.
    expect(await older).toBe(true);
    await settle();
    expect(shown()).toBe('off');
  });

  it('fails every waiting caller with a newer read that fails, and records no older answer', async () => {
    await signIn();
    await learn(true);
    await core.putUserSettings('preferences', { recommendationMode: 'account' });
    await loadPreferencesFromCore();

    const olderRead = holdPinRead();
    const older = learnPersonalizationPinRequired();
    await olderRead.issued();
    const newerRead = holdPinRead();
    const newer = learnPersonalizationPinRequired();
    await newerRead.issued();
    const olderOutcome = older.then(
      (required) => ({ required }),
      (error: unknown) => ({ error })
    );
    newerRead.fail(new TypeError('network'));
    await expect(newer).rejects.toThrow();
    expect(await olderOutcome).toHaveProperty('error');

    // The older read's "not required", arriving after the newer failure, is not recorded.
    olderRead.answer(false);
    await settle();
    expect(shown()).toBe('off');
    expect(unlocked()).toBe(false);
  });

  it('lets sync win when no PIN is configured', async () => {
    await signIn();
    await learn(false);
    expect(await remoteMode('off')).toBe('off');
    expect(await remoteMode('account')).toBe('account');
    expect(await remoteMode('off')).toBe('off');
  });

  it('keeps each account to its own unlock and PIN status', async () => {
    await signIn('alice', 'a');
    await learn(true);
    await remoteMode('off');
    switchOnWithThePin();
    await vi.waitFor(() => expect(storedMode()).toBe('account'));
    expect(shown()).toBe('account');

    // Another account signs in on this device: its own "on" is not unlocked here.
    core.coreCollections.reset();
    await signIn('bob', 'b');
    await core.putUserSettings('preferences', { recommendationMode: 'account' });
    expect((await loadPreferencesFromCore()).recommendationMode).toBe('off');
  });
});
