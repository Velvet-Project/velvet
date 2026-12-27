import { act, cleanup, render } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

// Whether a play is private is decided by the account's own setting, not by what signed-out use or
// another account left in the browser. The real settings, account and mode code, a simulated server.
const auth = vi.hoisted(() => ({ value: { isAuthenticated: false, user: null as unknown } }));
vi.mock('../SessionAuthProvider', () => ({ useSessionAuth: () => auth.value }));

type Setting = 'account' | 'off' | 'error' | 'unavailable' | 'limit';
interface Person {
  sub: string;
  setting: Setting;
  pin?: 'error';
  /** What the server says about user data: refused by a request limit, or that it has none. */
  capability?: 'limit' | 'none' | 'consent' | 'consent refused';
}
let person: Person | null = null;
let answer: () => void = () => undefined;
/** The server answers at once, not only when the test lets it. */
let atOnce = false;
const requests: string[] = [];
const changes: string[] = [];
let changesRefused = false;
/** Set: what the server holds is answered only when the test lets it. */
let holdBack: Promise<void> | null = null;
const pinOf = (sub: string) => sub.charCodeAt(0).toString(16).padStart(64, '0');
const serve = async (input: RequestInfo | URL, init?: RequestInit) => {
  const request =
    input instanceof Request ? input : new Request(new URL(String(input), location.origin), init);
  const { pathname } = new URL(request.url);
  const asked = person;
  if (request.method === 'GET') requests.push(pathname);
  else if (pathname.endsWith('/preferences') || pathname.endsWith('/account-sync')) {
    // A change of the setting: kept for the account, or refused.
    changes.push(await request.clone().text());
    if (changesRefused) return new Response('{}', { status: 503 });
  }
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
  if (pathname === '/api/v1/system/info') await holdBack;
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
  if (pathname === '/api/v1/user-data')
    return json({ clearGenerations: { settings: 1, history: 1, resume: 1 } });
  if (pathname.includes('personalization-pin'))
    return asked?.pin === 'error' ? json({}, 503) : json({ required: false });
  if (pathname.includes('account-sync') || pathname.includes('preferences')) {
    if (!atOnce) await new Promise<void>((go) => (answer = go));
    if (asked?.setting === 'limit')
      return new Response(JSON.stringify({ error: { code: 'rate_limited' } }), {
        status: 429,
        headers: { 'content-type': 'application/json', 'Retry-After': '30' },
      });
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
  const { SettingsProvider, useSettings } = await import('../SettingsProvider');
  const state = await import('../../../modules/user-data/accountState');
  const { accountSubject } = await import('../../../platform/query/accountSubject');
  const { fetchSessionUser } = await import('../../../platform/query/sessionAuthQueryOptions');
  const { subjectDigest } = await import('../../../modules/user-data/accountBuckets');
  const mode = await import('../../../modules/user-data/sessionMode');
  const play = await import('../../../modules/playback/privatePlay');
  const { awaitSetting } = await import('../../../modules/playback/askForSetting');
  const preferences = await import('../../../utils/userPreferences');
  let reading: Promise<unknown> = Promise.resolve();
  let view: ReturnType<typeof render> | undefined;
  let settings: ReturnType<typeof useSettings>;
  const Switch = () => {
    settings = useSettings();
    return null;
  };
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
          <Switch />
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
    /** A player is open from now on; returns how it is closed. */
    openPlayer: () => awaitSetting(() => undefined),
    preferences,
    openPlay: () => {
      const mark = play.privacyMark();
      return () => play.isPrivatePlay(mark);
    },
    setSessionMode: mode.setSessionMode,
    mode: mode.getSessionMode,
    shown: () => settings.recommendationMode,
    /** The person uses the switch in the settings. */
    turn: (to: 'account' | 'off') => act(() => settings.setRecommendationMode(to)),
  };
};

beforeEach(() => {
  atOnce = false;
  requests.length = 0;
  changes.length = 0;
  changesRefused = false;
  holdBack = null;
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

/** What the switch shows, and what is saved: never one without the other. */
const showsAndDoes = (page: Awaited<ReturnType<typeof load>>, to: 'account' | 'off') => {
  expect(page.shown()).toBe(to);
  expect(page.mode()).toBe(to === 'off' ? 'ghost' : 'local');
  expect(page.openPlay()()).toBe(to === 'off');
};
const other = (to: 'account' | 'off') => (to === 'off' ? 'account' : 'off');
/** Another tab stores something: what is shown is read again. */
const heardFromAnotherTab = async () => {
  window.dispatchEvent(new StorageEvent('storage', { key: 'other', newValue: 'x' }));
  await wait();
};

it.each(['account', 'off'] as const)(
  'goes on showing and doing %s when a later read is refused and the browser says otherwise',
  async (setting) => {
    localStorage.setItem('userPreferences', JSON.stringify({ recommendationMode: other(setting) }));
    const page = await load();
    await page.signIn({ ...ANA, setting });
    await page.answered();
    const isPrivate = page.openPlay();
    await page.readAgain({ ...ANA, setting: 'unavailable' });
    await page.answered();
    showsAndDoes(page, setting);
    await heardFromAnotherTab();
    showsAndDoes(page, setting);
    expect(isPrivate()).toBe(setting === 'off');
    await page.readAgain({ ...ANA, setting: other(setting) });
    await page.answered();
    showsAndDoes(page, other(setting));
    expect(isPrivate()).toBe(true);
  }
);

it.each(['account', 'off'] as const)(
  'shows and does what the person switches to (%s) during a refusal, until the server answers',
  async (to) => {
    localStorage.setItem('userPreferences', JSON.stringify({ recommendationMode: other(to) }));
    const page = await load();
    await page.signIn({ ...ANA, setting: 'unavailable' });
    await page.answered();
    const isPrivate = page.openPlay();
    await page.turn(to);
    showsAndDoes(page, to);
    await page.readAgain({ ...ANA, setting: 'unavailable' });
    await page.answered();
    showsAndDoes(page, to);
    await heardFromAnotherTab();
    showsAndDoes(page, to);
    await page.readAgain({ ...ANA, setting: other(to) });
    await page.answered();
    showsAndDoes(page, other(to));
    // Off at some moment of it.
    expect(isPrivate()).toBe(true);
    await page.signIn({ ...BEN, setting: to });
    await page.answered();
    showsAndDoes(page, to);
  }
);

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

describe('asks again while it is not certain and a player is open', () => {
  const settingReads = () => requests.filter((path) => path.endsWith('/preferences')).length;
  let ahead = 0;
  const later = (ms: number) => (ahead += ms);
  /** The next look, which comes every second, and what it leads to. */
  const look = async () => {
    vi.advanceTimersByTime(1_000);
    await wait(150);
  };
  type Page = Awaited<ReturnType<typeof load>>;
  /** From now on: whether an answer other than the person's switch had any effect. */
  const watchEffects = (to: 'account' | 'off') => {
    let loaded = 0;
    const count = (event: Event) => {
      if ((event as CustomEvent).detail === 'loaded') loaded += 1;
    };
    window.addEventListener('userPreferencesChanged', count);
    // Unlocked by the PIN; an "off" from the account would lock this device again.
    const lock = Object.keys(localStorage)
      .find((key) => key.startsWith('personalizationPinRequired.'))!
      .replace('personalizationPinRequired', 'personalizationUnlocked');
    localStorage.setItem(lock, 'unlocked');
    return () => {
      window.removeEventListener('userPreferencesChanged', count);
      expect(loaded).toBe(0);
      expect(Object.values(sessionStorage).join()).not.toContain(
        `"recommendationMode":"${other(to)}"`
      );
      if (to === 'account') expect(localStorage.getItem(lock)).toBe('unlocked');
    };
  };
  const refused = async (who: Omit<Person, 'sub'>, page?: Page) => {
    page ??= await signedOutPage();
    await page.signIn({ ...ANA, ...who });
    await page.answered();
    atOnce = true;
    requests.length = 0;
    return page;
  };
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    ahead = 0;
    const now = Date.now;
    vi.spyOn(Date, 'now').mockImplementation(() => now() + ahead);
  });
  afterEach(() => vi.useRealTimers());

  it.each([
    ['the setting', { setting: 'unavailable' }],
    ['what the server holds', { setting: 'account', capability: 'limit' }],
    ['the sync choice', { setting: 'account', capability: 'consent refused' }],
    ['the PIN status', { setting: 'account', pin: 'error' }],
    ['the setting, by a request limit', { setting: 'limit' }],
  ] as const)('after a refused answer about %s', async (_name, who) => {
    const page = await refused(who);
    const isPrivate = page.openPlay();
    page.openPlayer();
    expect(isPrivate()).toBe(true);
    person = { ...ANA, setting: 'account' };
    later(31_000);
    await look();
    expect(settingReads()).toBe(1);
    expect(isPrivate()).toBe(false);
    // Certain: nobody asks any more.
    later(120_000);
    await look();
    expect(settingReads()).toBe(1);
  });

  it('and the play is private from its opening when the answer is off', async () => {
    const page = await refused({ setting: 'unavailable' });
    const isPrivate = page.openPlay();
    page.openPlayer();
    person = { ...ANA, setting: 'off' };
    later(3_000);
    await look();
    page.setSessionMode('local', false);
    expect(isPrivate()).toBe(true);
  });

  it('and goes by the browser when the server holds no user data', async () => {
    localStorage.setItem('userPreferences', JSON.stringify({ recommendationMode: 'account' }));
    const page = await refused({ setting: 'unavailable', capability: 'limit' }, await load());
    const isPrivate = page.openPlay();
    page.openPlayer();
    person = { ...ANA, setting: 'unavailable', capability: 'none' };
    later(3_000);
    await look();
    expect(isPrivate()).toBe(false);
    requests.length = 0;
    later(120_000);
    await look();
    expect(requests).toEqual([]);
  });

  it('with growing gaps, also in a hidden tab, but not while offline', async () => {
    const page = await refused({ setting: 'unavailable' });
    page.openPlayer();
    page.openPlayer();
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
    const online = vi.spyOn(navigator, 'onLine', 'get').mockReturnValue(false);
    later(10_000);
    await look();
    expect(settingReads()).toBe(0);
    online.mockReturnValue(true);
    await look();
    expect(settingReads()).toBe(1);
    later(2_500);
    await look();
    expect(settingReads()).toBe(1);
    later(2_500);
    await look();
    expect(settingReads()).toBe(2);
    later(6_000);
    await look();
    expect(settingReads()).toBe(2);
  });

  it('not before the server allows it', async () => {
    const page = await refused({ setting: 'limit' });
    page.openPlayer();
    later(20_000);
    await look();
    expect(settingReads()).toBe(0);
    later(10_000);
    await look();
    expect(settingReads()).toBe(1);
  });

  it('one question at a time', async () => {
    const page = await refused({ setting: 'unavailable' });
    page.openPlayer();
    atOnce = false;
    later(3_000);
    await look();
    later(300_000);
    await look();
    expect(settingReads()).toBe(1);
    // An open question does not hold up the next account.
    atOnce = true;
    await page.signIn({ ...BEN, setting: 'unavailable' });
    await wait(200);
    requests.length = 0;
    page.openPlayer();
    later(3_000);
    await look();
    expect(settingReads()).toBeGreaterThan(0);
  });

  it('only while a player is open', async () => {
    const page = await refused({ setting: 'unavailable' });
    page.openPlayer()();
    later(60_000);
    await look();
    expect(requests).toEqual([]);
  });

  it.each([
    ['off', 'account', 'ghost'],
    ['account', 'off', 'local'],
  ] as const)(
    'until the person switches it %s, which an older answer does not undo',
    async (to, inTheAccount, mode) => {
      localStorage.setItem(
        'userPreferences',
        JSON.stringify({ recommendationMode: to === 'off' ? 'account' : 'off' })
      );
      const page = await refused({ setting: 'unavailable' }, await load());
      const isPrivate = page.openPlay();
      page.openPlayer();
      await page.turn(to);
      expect(page.mode()).toBe(mode);
      person = { ...ANA, setting: inTheAccount };
      later(60_000);
      await look();
      expect(page.mode()).toBe(mode);
      expect(page.shown()).toBe(to);
      expect(settingReads()).toBe(0);
      // Off at some moment of it, before or after the switch.
      expect(isPrivate()).toBe(true);
    }
  );

  it.each([
    ['account', 'sent'],
    ['off', 'sent'],
    ['account', 'refused'],
    ['off', 'refused'],
  ] as const)(
    'and an answer on its way does not undo a switch to %s made meanwhile, which is %s',
    async (to, how) => {
      localStorage.setItem('userPreferences', JSON.stringify({ recommendationMode: other(to) }));
      const page = await refused({ setting: 'unavailable' }, await load());
      const isPrivate = page.openPlay();
      page.openPlayer();
      atOnce = false;
      changesRefused = how === 'refused';
      person = { ...ANA, setting: other(to) };
      later(3_000);
      await look();
      expect(settingReads()).toBe(1);
      const noEffect = watchEffects(to);
      await page.turn(to);
      showsAndDoes(page, to);
      answer();
      await wait(100);
      showsAndDoes(page, to);
      // The switch is sent once the question is answered: read, then changed.
      atOnce = true;
      answer();
      await wait(200);
      expect(changes).toEqual([expect.stringContaining(`"recommendationMode":"${to}"`)]);
      noEffect();
      showsAndDoes(page, to);
      await heardFromAnotherTab();
      showsAndDoes(page, to);
      requests.length = 0;
      later(120_000);
      await look();
      expect(requests).toEqual([]);
      expect(isPrivate()).toBe(true);
      // A read of its own, as after sync became possible.
      atOnce = true;
      await page.readAgain({ ...ANA, setting: other(to) });
      await page.answered();
      showsAndDoes(page, other(to));
    }
  );

  it.each([
    ['account', 'sent'],
    ['off', 'sent'],
    ['account', 'refused'],
    ['off', 'refused'],
  ] as const)(
    'nor a switch to %s made while it still asks what the server holds, which is %s',
    async (to, how) => {
      localStorage.setItem('userPreferences', JSON.stringify({ recommendationMode: other(to) }));
      const page = await refused({ setting: 'account', capability: 'limit' }, await load());
      const isPrivate = page.openPlay();
      page.openPlayer();
      changesRefused = how === 'refused';
      person = { ...ANA, setting: other(to) };
      let letGo = () => undefined as void;
      holdBack = new Promise((resolve) => (letGo = resolve));
      later(3_000);
      await look();
      expect(requests).toContain('/api/v1/system/info');
      expect(settingReads()).toBe(0);
      const noEffect = watchEffects(to);
      await page.turn(to);
      showsAndDoes(page, to);
      letGo();
      await wait(300);
      expect(settingReads()).toBeGreaterThan(0);
      expect(changes).toEqual([expect.stringContaining(`"recommendationMode":"${to}"`)]);
      noEffect();
      showsAndDoes(page, to);
      await heardFromAnotherTab();
      showsAndDoes(page, to);
      requests.length = 0;
      later(120_000);
      await look();
      expect(requests).toEqual([]);
      expect(isPrivate()).toBe(true);
    }
  );

  it('for the next account, if a player stays open', async () => {
    const page = await refused({ setting: 'account' });
    page.openPlayer();
    await look();
    expect(requests).toEqual([]);
    await page.signIn({ ...BEN, setting: 'unavailable' });
    await wait(200);
    const isPrivate = page.openPlay();
    expect(isPrivate()).toBe(true);
    person = { ...BEN, setting: 'account' };
    later(3_000);
    await look();
    expect(isPrivate()).toBe(false);
  });

  it('never when all works', async () => {
    const page = await refused({ setting: 'account' });
    page.openPlayer();
    await look();
    later(120_000);
    await look();
    expect(requests).toEqual([]);
  });

  it('without keeping saves waiting, and without ending the wait of a real read', async () => {
    const page = await refused({ setting: 'error' }, await load());
    const isPrivate = page.openPlay();
    page.openPlayer();
    expect(isPrivate()).toBe(false);
    atOnce = false;
    later(3_000);
    await look();
    expect(settingReads()).toBe(1);
    expect(isPrivate()).toBe(false);
    answer();
    await wait();
    atOnce = true;
    const mode = await import('../../../modules/user-data/sessionMode');
    mode.awaitSessionMode(10_000);
    await page.preferences.loadPreferencesFromCore(false);
    expect(isPrivate()).toBe(true);
  });

  it('and drops only a refusal of what the server holds', async () => {
    const page = await refused({ setting: 'unavailable' });
    const { queryClient } = await import('../../../platform/query/client');
    const drop = vi.spyOn(queryClient, 'invalidateQueries');
    page.openPlayer();
    later(3_000);
    await look();
    expect(settingReads()).toBe(1);
    expect(drop).not.toHaveBeenCalled();
  });

  // Signed-out use left "on" here. That is not the account's own setting.
  it('and does not carry "on in this browser" over to an account that is off', async () => {
    localStorage.setItem('userPreferences', JSON.stringify({ recommendationMode: 'local' }));
    const page = await refused({ setting: 'unavailable' }, await load());
    const isPrivate = page.openPlay();
    page.openPlayer();
    person = { ...ANA, setting: 'off' };
    later(3_000);
    await look();
    expect(settingReads()).toBe(1);
    expect(localStorage.getItem('sessionMode')).toBe('ghost');
    page.setSessionMode('local', false);
    expect(isPrivate()).toBe(true);
  });
});
