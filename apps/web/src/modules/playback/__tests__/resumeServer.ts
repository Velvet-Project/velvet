import { createHash } from 'node:crypto';
import { afterEach, beforeEach, expect, vi } from 'vitest';

// A small Core with the user-data plugin's rules: one row per scene, removed when finished,
// server times, clear generations, and revisions that ignore the Continue visibility.
export interface Row {
  positionMs: number;
  durationMs: number;
  updatedAt: string;
  hiddenAt?: string;
}
export type Failure = 'network' | 'unavailable' | number | undefined;
export const LIBRARY = 'library-1';
export const SCENE = 'scene-1';
export const DURATION = 180;

export const core = {
  // Runs with the page's timers; setting it moves the server's time alone.
  offset: 0,
  // The newest position of a scene that was merged into this one.
  merged: undefined as Row | undefined,
  get now() {
    return core.offset + performance.now();
  },
  set now(value: number) {
    core.offset = value - performance.now();
  },
  rows: new Map<string, Row>(),
  generation: 0,
  history: 0,
  user: 'alice' as string | null,
  consent: true,
  fail: undefined as Failure,
  failLookup: undefined as Failure,
  retryAfter: undefined as string | undefined,
  // False: answers teach this page no generation, as before it knows its account.
  teaches: true,
  requests: [] as string[],
  beforeApply: undefined as (() => void) | undefined,
  row: (user = 'alice', scene = SCENE) => core.rows.get(`${user}/${scene}`),
  // A save as the plugin stores it, from any device.
  put(user: string, seconds: number, scene = SCENE) {
    const key = `${user}/${scene}`;
    const [positionMs, durationMs] = [seconds * 1000, DURATION * 1000];
    if (durationMs - positionMs < 5000) core.rows.delete(key);
    else
      core.rows.set(key, { positionMs, durationMs, updatedAt: new Date(core.now).toISOString() });
  },
  revision(user: string, scene: string) {
    const row = core.row(user, scene);
    return JSON.stringify([row?.positionMs, row?.durationMs, row?.updatedAt, core.generation]);
  },
};
export const pinOf = (user: string | null) =>
  user ? user.charCodeAt(0).toString(16).padStart(64, '0') : '';

const answer = (status: number, body: unknown, extra: Record<string, string> = {}) =>
  new Response(status === 204 ? null : JSON.stringify(body), {
    status,
    headers: {
      'content-type': 'application/json',
      // Whole seconds, as HTTP dates are.
      Date: new Date(core.now).toUTCString(),
      ...(core.teaches
        ? { 'Velvet-Clear-Generations': `resume=${core.generation}, history=${core.history}` }
        : {}),
      'Velvet-Account': pinOf(core.user),
      ...extra,
    },
  });
export const refuse = (failure: Failure) => {
  if (failure === 'network') throw new TypeError('Failed to fetch');
  if (failure === 'unavailable')
    return answer(503, { error: { code: 'user_data_unavailable', message: 'Unavailable' } });
  return answer(
    failure!,
    { error: { code: failure === 400 ? 'request_body_missing' : 'refused', message: 'Refused' } },
    core.retryAfter ? { 'Retry-After': core.retryAfter } : {}
  );
};

export const serve = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
  const request =
    input instanceof Request ? input : new Request(new URL(String(input), location.origin), init);
  const { pathname, searchParams } = new URL(request.url);
  const user = core.user;
  core.requests.push(`${request.method} ${pathname}`);
  if (pathname === '/auth/user') {
    if (core.failLookup) return refuse(core.failLookup);
    return answer(200, {
      authenticated: Boolean(user),
      user: user && { id: user, sub: user, issuer: 'https://id.example', accountPin: pinOf(user) },
    });
  }
  if (core.fail) return refuse(core.fail);
  const generations = { resume: core.generation, history: core.history };
  if (pathname === '/api/v1/system/info')
    return answer(200, {
      serverName: '',
      userData: { enabled: true, available: core.consent, syncAvailable: core.consent },
    });
  if (pathname === '/api/v1/user-data') return answer(200, { clearGenerations: generations });
  const cleared = (generation: unknown) =>
    Number(generation) === core.generation
      ? null
      : answer(409, {
          error: {
            code: 'user_data_erased',
            message: 'Cleared',
            details: { category: 'resume', clearGenerations: generations },
          },
        });
  // Core refuses a request made for another account than the session's.
  const misdirected = (expected: unknown) =>
    expected && expected !== pinOf(user)
      ? answer(409, { error: { code: 'account_mismatch', message: 'Another account' } })
      : null;
  const scene = /scenes\/([^/]+)\/resume$/.exec(pathname)?.[1];
  const hidden = /continue\/([^/]+)$/.exec(pathname)?.[1];
  if (hidden && request.method === 'DELETE') {
    const row = core.row(user!, hidden);
    if (row) row.hiddenAt = new Date(core.now).toISOString();
    return answer(204, null);
  }
  if (scene && request.method === 'GET') {
    const row = core.merged ?? core.row(user!, scene);
    return row
      ? answer(200, { ...row, hiddenAt: undefined })
      : answer(404, { error: { code: 'resume_not_found', message: 'None' } });
  }
  if (scene) {
    const { positionMs } = (await request.json()) as Row;
    const refusal =
      misdirected(searchParams.get('expectedAccount')) ??
      cleared(searchParams.get('clearGeneration'));
    if (refusal) return refusal;
    core.put(user!, positionMs / 1000, scene);
    return answer(204, null);
  }
  if (pathname.startsWith('/api/v1/account-sync/')) {
    const body = (await request.json()) as {
      target: { id: string };
      expectedRevision: string;
      clearGeneration: number;
      expectedAccount?: string;
      value: Row;
    };
    const refused = misdirected(body.expectedAccount);
    if (refused) return refused;
    const id = body.target.id;
    const read = (status: string) =>
      answer(200, {
        status,
        revision: core.revision(user!, id),
        value: core.row(user!, id) ?? null,
        clearGenerations: generations,
      });
    if (pathname.endsWith('/read')) return read('read');
    core.beforeApply?.();
    const refusal = cleared(body.clearGeneration);
    if (refusal) return refusal;
    if (body.expectedRevision !== core.revision(user!, id)) return read('conflict');
    core.put(user!, body.value.positionMs / 1000, id);
    return answer(200, {
      status: 'applied',
      revision: core.revision(user!, id),
      clearGenerations: generations,
    });
  }
  return answer(200, {});
};

// One page load: fresh modules, this browser's storage kept.
export const openPage = async ({ direct = false, keeps = true } = {}) => {
  vi.resetModules();
  const { observeOfflineAccount, captureAccount } = await import('../../user-data/accountState');
  // The app's shell registers what the end of any session removes.
  await import('../../../platform/query/persistence');
  const { accountSubject } = await import('../../../platform/query/accountSubject');
  const { fetchSessionUser } = await import('../../../platform/query/sessionAuthQueryOptions');
  const { queryClient } = await import('../../../platform/query/client');
  const { queryKeys } = await import('../../../platform/query/keys');
  const progress = await import('../playbackProgressReporting');
  const { readSceneResume } = await import('../scenePlayback');
  const unsent = await import('../unsentResume');
  // As in a browser that keeps nothing.
  if (!keeps) progress.registerUnsentResume(() => () => undefined);
  const buckets = await import('../../user-data/accountBuckets');
  const { getSessionMode, setSessionMode } = await import('../../user-data/sessionMode');
  const { privacyMark } = await import('../privatePlay');
  const local = await import('../../user-data/localPlaybackProgress');
  const generations = await import('../../user-data/clearGenerations');
  const sdk = await import('../../../platform/velvet/accountStateSdk');
  const observe = async () => {
    const user = await fetchSessionUser();
    queryClient.setQueryData(queryKeys.session(), user);
    observeOfflineAccount(accountSubject(user), user ? pinOf(core.user) : null);
    // A page opened directly on a scene reads the position beside its other first requests.
    if (!direct) await generations.learnClearGenerationsAtSignIn();
  };
  await observe();
  // The stored mode is the account's own setting.
  setSessionMode(getSessionMode(), false);
  // Each opening is a play of its own.
  const context = { libraryId: LIBRARY, privacyMark: privacyMark() };
  return {
    observe,
    unsent,
    setSessionMode,
    generations,
    /** Opens a scene and starts it, as the player does; returns the start in seconds. */
    open: async (scene = SCENE) => {
      context.privacyMark = privacyMark();
      const resume = await readSceneResume({
        libraryId: LIBRARY,
        sceneId: scene,
        signal: new AbortController().signal,
        account: direct ? undefined : captureAccount(),
      });
      return resume.kind === 'saved' ? resume.seconds : resume.kind;
    },
    /** The same with this page's own modules, also when another page was loaded after it. */
    openOwn: async (scene = SCENE) => {
      const account = captureAccount();
      const resume = await sdk
        .getSceneResume(LIBRARY, scene, undefined, account)
        .catch(() => 'no' as const);
      if (resume === 'no') {
        // The server does not say: this browser's own copy, as readSceneResume does.
        const own = await local.loadLocalPlaybackProgress('', account);
        const seconds = own.find((item) => item.sceneId === scene)?.positionSeconds;
        return { ownCopy: seconds ?? ('none' as const) };
      }
      const waits = kept().length > 0;
      const compared = unsent.newerUnsentResume(account, LIBRARY, scene, resume, () => !waits);
      const newer = waits ? await compared : undefined;
      return newer ?? (resume ? resume.positionMs / 1000 : 'none');
    },
    save: async (seconds: number, scene = SCENE) => {
      await progress.savePlaybackProgress(scene, seconds, DURATION, context);
    },
    leave: (seconds: number, scene = SCENE) =>
      progress.flushPlaybackProgressOnHide(scene, seconds, DURATION, context),
    /** "Clear all" in this browser. */
    clearHere: async () =>
      local.clearBrowserPlaybackProgressOf(await buckets.resolveAccountBucket(captureAccount())),
    /** As the sign-out button does (SessionAuthProvider.tsx). */
    signOut: () => {
      observeOfflineAccount(null);
      buckets.publishAccountChange();
      buckets.forgetUnsentResume();
    },
  };
};
export const pass = (ms: number) => vi.advanceTimersByTimeAsync(ms);
export const unsentKey = () =>
  Object.keys(localStorage).find((key) => key.startsWith('unsentResume')) ?? '';
export const kept = () =>
  Object.keys(localStorage)
    .filter((key) => key.startsWith('unsentResume'))
    .flatMap((key) => Object.keys(JSON.parse(localStorage.getItem(key)!)));
export const watched = async () => {
  const page = await openPage();
  core.put('alice', 2);
  expect(await page.open()).toBe(2);
  await pass(10_000);
  await page.save(10);
  await pass(15_000);
  return page;
};

/** Everything the app does by itself now, without any time passing. */
const settle = async () => {
  for (let turn = 0; turn < 10; turn++) await new Promise((resolve) => setImmediate(resolve));
};
/**
 * For `useResumeServer({ ownTime: true })`: time goes from one timer to the next, and only once the
 * app has nothing left to do before it, however slow the machine is.
 */
export const passUntil = async <T>(work: Promise<T>): Promise<T> => {
  let over = false;
  const end = () => {
    over = true;
  };
  work.then(end, end);
  for (await settle(); !over; await settle()) vi.advanceTimersToNextTimer();
  return work;
};
export const passAlone = (ms: number) =>
  passUntil(new Promise<void>((resolve) => setTimeout(resolve, ms)));

/**
 * Resets the server, this browser and the clock before each test of a file. With `ownTime`, no
 * real time and no real chance reaches the app.
 */
export const useResumeServer = ({ ownTime = false } = {}): void => {
  beforeEach(() => {
    // Short waits inside the app (session checks) pass by themselves.
    vi.useFakeTimers({
      toFake: ['setTimeout', 'clearTimeout', 'Date', 'performance'],
      shouldAdvanceTime: !ownTime,
    });
    localStorage.clear();
    sessionStorage.clear();
    Object.assign(core, {
      now: Date.parse('2026-12-26T12:00:00.400Z'),
      rows: new Map(),
      generation: 0,
      history: 0,
      user: 'alice',
      consent: true,
      fail: undefined,
      failLookup: undefined,
      retryAfter: undefined,
      teaches: true,
      requests: [],
      beforeApply: undefined,
      merged: undefined,
    });
    vi.setSystemTime(core.now);
    vi.stubGlobal('fetch', vi.fn(serve));
    if (ownTime) {
      // Waits before a retry are drawn by chance, and a digest is made on another thread.
      vi.spyOn(Math, 'random').mockReturnValue(0.5);
      vi.spyOn(crypto.subtle, 'digest').mockImplementation(async (_, data) => {
        const bytes = createHash('sha256')
          .update(new Uint8Array(data as ArrayBuffer))
          .digest();
        return new Uint8Array(bytes).buffer;
      });
    }
    vi.spyOn(console, 'warn').mockImplementation(() => undefined);
    vi.spyOn(console, 'debug').mockImplementation(() => undefined);
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });
};
