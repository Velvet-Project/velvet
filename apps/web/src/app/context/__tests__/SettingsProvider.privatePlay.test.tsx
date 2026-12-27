import { act, cleanup, render } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

// Whether a play is private is decided by the account's own setting, not by what signed-out use or
// another account left in the browser. The real settings, account and mode code, a simulated server.
const auth = vi.hoisted(() => ({ value: { isAuthenticated: false, user: null as unknown } }));
vi.mock('../SessionAuthProvider', () => ({ useSessionAuth: () => auth.value }));

type Setting = 'account' | 'off' | 'error' | 'unavailable';
interface Person {
  sub: string;
  setting: Setting;
  pin?: 'error';
  /** What the server says about user data: refused by a request limit, or that it has none. */
  capability?: 'limit' | 'none' | 'consent' | 'consent refused';
}
let person: Person | null = null;
let answer: () => void = () => undefined;
const pinOf = (sub: string) => sub.charCodeAt(0).toString(16).padStart(64, '0');
const serve = async (input: RequestInfo | URL, init?: RequestInit) => {
  const request =
    input instanceof Request ? input : new Request(new URL(String(input), location.origin), init);
  const { pathname } = new URL(request.url);
  const asked = person;
  const json = (body: unknown, status = 200) =>
    new Response(JSON.stringify(body), {
      status,
      headers: {
        'content-type': 'application/json',
        'Velvet-Account': asked ? pinOf(asked.sub) : '',
      },
    });
  if (pathname === '/auth/user')
    return json(
      asked
        ? {
            authenticated: true,
            user: {
              id: asked.sub,
              sub: asked.sub,
              issuer: 'https://id.example',
              accountPin: pinOf(asked.sub),
            },
          }
        : { authenticated: false }
    );
  if (pathname === '/api/v1/system/info' && asked?.capability === 'limit')
    return json({ error: { code: 'rate_limited' } }, 429);
  if (pathname === '/api/v1/system/info' && asked?.capability === 'none')
    return json({ serverName: '', userData: { enabled: false, available: false } });
  if (pathname === '/api/v1/user-data/consent')
    return asked?.capability === 'consent refused'
      ? json({ error: { code: 'unauthenticated' } }, 401)
      : json({
          enabled: true,
          accountPin: pinOf(asked!.sub),
          capabilities: { enabled: true, available: true, syncAvailable: true },
        });
  if (pathname === '/api/v1/system/info' && asked?.capability?.startsWith('consent'))
    return json({
      serverName: '',
      userData: { enabled: true, available: true, consentRequired: true, syncOffered: true },
    });
  if (pathname === '/api/v1/system/info')
    return json({
      serverName: '',
      userData: {
        enabled: true,
        available: true,
        syncAvailable: true,
        measuredHistoryAvailable: true,
      },
    });
  if (pathname.includes('personalization-pin'))
    return asked?.pin === 'error' ? json({}, 503) : json({ required: false });
  if (pathname.includes('account-sync') || pathname.includes('preferences')) {
    await new Promise<void>((go) => (answer = go));
    if (asked?.setting === 'unavailable')
      return json({ error: { code: 'user_data_unavailable' } }, 503);
    if (asked?.setting === 'error') return json({ error: { code: 'internal_error' } }, 500);
    const value = {
      value: { recommendationMode: asked?.setting },
      updatedAt: '2026-12-27T08:00:00Z',
    };
    return json(
      pathname.includes('account-sync')
        ? {
            status: 'read',
            revision: 'a'.repeat(100),
            value,
            clearGenerations: { settings: 1 },
          }
        : value
    );
  }
  return json({});
};
const wait = (ms = 40) => act(() => new Promise<void>((resolve) => setTimeout(resolve, ms)));

const load = async () => {
  const { SettingsProvider } = await import('../SettingsProvider');
  const state = await import('../../../modules/user-data/accountState');
  const { accountSubject } = await import('../../../platform/query/accountSubject');
  const { fetchSessionUser } = await import('../../../platform/query/sessionAuthQueryOptions');
  const { subjectDigest } = await import('../../../modules/user-data/accountBuckets');
  const mode = await import('../../../modules/user-data/sessionMode');
  const play = await import('../../../modules/playback/privatePlay');
  const preferences = await import('../../../utils/userPreferences');
  let reading: Promise<unknown> = Promise.resolve();
  let view: ReturnType<typeof render> | undefined;
  const { queryClient } = await import('../../../platform/query/client');
  return {
    /** The same person, and their setting is asked for once more. */
    readAgain: async (who: Person) => {
      person = who;
      await act(async () => queryClient.invalidateQueries());
      reading = preferences.loadPreferencesFromCore();
      await wait();
    },
    /** The tab comes to know who is signed in, and starts to read that account's setting. */
    signIn: async (who: Person | null) => {
      person = who;
      const user = await fetchSessionUser();
      // The start of the app has this ready before it renders.
      if (user) await subjectDigest(accountSubject(user)!);
      auth.value = {
        isAuthenticated: !!user,
        user: user && { profile: { sub: who!.sub }, ...user },
      };
      const app = (
        <SettingsProvider>
          <i />
        </SettingsProvider>
      );
      await act(async () => {
        state.observeOfflineAccount(accountSubject(user), user ? pinOf(who!.sub) : null);
        if (view) view.rerender(app);
        else view = render(app);
      });
      if (user) reading = preferences.loadPreferencesFromCore();
      await wait();
    },
    /** The server answers what was asked so far. */
    answered: async () => {
      let done = false;
      void reading.then(() => (done = true));
      for (let tries = 0; !done && tries < 20; tries++) {
        answer();
        await wait(20);
      }
      expect(done).toBe(true);
      await wait();
    },
    openPlay: () => {
      const mark = play.privacyMark();
      return () => play.isPrivatePlay(mark);
    },
    setSessionMode: mode.setSessionMode,
  };
};

beforeEach(() => {
  vi.resetModules();
  vi.stubGlobal('fetch', vi.fn(serve));
  vi.spyOn(console, 'warn').mockImplementation(() => undefined);
  localStorage.clear();
  sessionStorage.clear();
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const ANA = { sub: 'ana' };
const BEN = { sub: 'ben' };
/** The page before the sign-in, which leaves "off" in the browser. */
const signedOutPage = async () => {
  await (await load()).signIn(null);
  expect(localStorage.getItem('sessionMode')).toBe('ghost');
  cleanup();
  vi.resetModules();
  return load();
};

it('records a play that was opened after the sign-in, before the setting was read', async () => {
  const page = await signedOutPage();
  await page.signIn({ ...ANA, setting: 'account' });
  const isPrivate = page.openPlay();
  expect(isPrivate()).toBe(true);
  await page.answered();
  expect(isPrivate()).toBe(false);
});

it('keeps such a play private from its opening when the setting is off', async () => {
  localStorage.setItem('sessionMode', 'local');
  const page = await load();
  await page.signIn({ ...ANA, setting: 'off' });
  const isPrivate = page.openPlay();
  expect(isPrivate()).toBe(true);
  await page.answered();
  page.setSessionMode('local');
  expect(isPrivate()).toBe(true);
  expect(page.openPlay()()).toBe(false);
});

it('goes by the stored mode when the setting cannot be read', async () => {
  localStorage.setItem('sessionMode', 'local');
  const page = await load();
  await page.signIn({ ...ANA, setting: 'error' });
  const isPrivate = page.openPlay();
  expect(isPrivate()).toBe(true);
  await page.answered();
  expect(localStorage.getItem('sessionMode')).toBe('local');
  expect(isPrivate()).toBe(false);
});

it('does not take a PIN status that is not known for "off"', async () => {
  const page = await signedOutPage();
  await page.signIn({ ...ANA, setting: 'account', pin: 'error' });
  const isPrivate = page.openPlay();
  await page.answered();
  // Personalization is shown off here, so nothing is saved; but nobody has turned it off.
  expect(isPrivate()).toBe(true);
  page.setSessionMode('local', false);
  expect(isPrivate()).toBe(false);
});

// The lock only ever turns "on" into "off", so a stored "off" is certain without the PIN status.
it.each(['on another device', 'in another tab'])(
  'keeps a play private that is off without a PIN status, and is turned on %s',
  async (where) => {
    const page = await signedOutPage();
    await page.signIn({ ...ANA, setting: 'off', pin: 'error' });
    const isPrivate = page.openPlay();
    await page.answered();
    if (where === 'in another tab') {
      localStorage.setItem('sessionMode', 'local');
      window.dispatchEvent(new StorageEvent('storage', { key: 'sessionMode', newValue: 'local' }));
    }
    await page.readAgain({ ...ANA, setting: 'account' });
    await page.answered();
    page.setSessionMode('local', false);
    expect(page.openPlay()()).toBe(false);
    expect(isPrivate()).toBe(true);
  }
);

it('does not take a refused sync choice for a server without user data', async () => {
  const page = await load();
  await page.signIn({ ...ANA, setting: 'account', capability: 'consent' });
  await page.answered();
  const isPrivate = page.openPlay();
  expect(isPrivate()).toBe(false);
  await page.readAgain({ ...ANA, setting: 'account', capability: 'consent refused' });
  await page.answered();
  await page.readAgain({ ...ANA, setting: 'account', capability: 'consent' });
  await page.answered();
  expect(isPrivate()).toBe(false);
});

it('is private from its opening when a refusal ends with off', async () => {
  const page = await signedOutPage();
  await page.signIn({ ...ANA, setting: 'unavailable' });
  const isPrivate = page.openPlay();
  await page.answered();
  await page.readAgain({ ...ANA, setting: 'off' });
  await page.answered();
  page.setSessionMode('local', false);
  expect(isPrivate()).toBe(true);
});

it('saves by the browser on a server without user data, also when it did not answer at first', async () => {
  localStorage.setItem('userPreferences', JSON.stringify({ recommendationMode: 'account' }));
  const page = await load();
  await page.signIn({ ...ANA, setting: 'unavailable', capability: 'limit' });
  await page.answered();
  const isPrivate = page.openPlay();
  expect(isPrivate()).toBe(false);
  await page.readAgain({ ...ANA, setting: 'unavailable', capability: 'none' });
  await page.answered();
  expect(isPrivate()).toBe(false);
  expect(page.openPlay()()).toBe(false);
  // The same person signs in again.
  await page.signIn(null);
  await page.signIn({ ...ANA, setting: 'unavailable', capability: 'none' });
  await page.answered();
  expect(page.openPlay()()).toBe(false);
});

// The browser's own preferences stand in then, and those are "off" until someone turns it on.
it.each([
  ['the setting', { setting: 'unavailable' }],
  ['what the server holds', { setting: 'account', capability: 'limit' }],
] as const)('does not take a refused answer about %s for "off"', async (_name, refused) => {
  const page = await signedOutPage();
  await page.signIn({ ...ANA, ...refused });
  const isPrivate = page.openPlay();
  await page.answered();
  expect(isPrivate()).toBe(true);
  await page.readAgain({ ...ANA, setting: 'account' });
  await page.answered();
  expect(isPrivate()).toBe(false);
  // Refused again in the middle of the play.
  await page.readAgain({ ...ANA, setting: 'unavailable' });
  await page.answered();
  await page.readAgain({ ...ANA, setting: 'account' });
  await page.answered();
  expect(isPrivate()).toBe(false);
});

it('is private when it is off in the browser and the server holds no user data', async () => {
  const page = await signedOutPage();
  await page.signIn({ ...ANA, setting: 'account', capability: 'none' });
  const isPrivate = page.openPlay();
  await page.answered();
  page.setSessionMode('local', false);
  expect(isPrivate()).toBe(true);
});

it.each([
  ['off', 'account', false],
  ['account', 'off', true],
] as const)(
  'decides by the second account after a change from %s to %s',
  async (first, second, expected) => {
    const page = await load();
    await page.signIn({ ...ANA, setting: first });
    await page.answered();
    expect(page.openPlay()()).toBe(first === 'off');
    await page.signIn({ ...BEN, setting: second });
    const isPrivate = page.openPlay();
    expect(isPrivate()).toBe(true);
    await page.answered();
    expect(isPrivate()).toBe(expected);
    page.setSessionMode('local');
    expect(isPrivate()).toBe(expected);
  }
);
