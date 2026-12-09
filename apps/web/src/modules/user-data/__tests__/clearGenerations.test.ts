import { webcrypto } from 'node:crypto';
import { IDBFactory } from 'fake-indexeddb';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { EffectiveClientPolicy } from '../../../platform/velvet/generated';
import {
  createFakeCore,
  fakeAccountPin,
  fakeSubject,
  fakeUser,
  type FakeCore,
} from '../../../test/fakeCoreSettings';

await vi.hoisted(async () => {
  const { installPendingWork } = await import('../../../test/pendingWork');
  installPendingWork();
});

// Clear generations on Web: the account's generations are learned from
// GET /api/v1/user-data and from every answer's Velvet-Clear-Generations header, shared with the
// browser's other tabs, sent with every write, and a category cleared elsewhere drops its queued
// changes and this page's server copies while device-only data is kept. The fake Core
// enforces them as Core does (428 without one, 409 user_data_erased for another).

const policy: EffectiveClientPolicy = {
  version: 'v1',
  environment: 'production',
  revision: 1,
  expiresAt: '2100-01-01T00:00:00Z',
  cacheTtlSeconds: 30,
  appliedScopes: [],
  rules: {
    imagesAllowed: true,
    galleriesAllowed: true,
    originalMediaAllowed: true,
    downloadsAllowed: true,
    offlineStorageAllowed: true,
    castingAllowed: false,
    externalPlaybackAllowed: false,
    immersivePlaybackAllowed: false,
    passthroughAllowed: false,
    mixedRealityAllowed: false,
    spatialSensingAllowed: false,
    interactiveDevicesAllowed: false,
    maxDownloadItems: 10,
    maxDownloadBytes: 1000000,
    downloadRetentionHours: 1,
    maxPlaybackWidth: 1920,
    maxPlaybackHeight: 1080,
    maxPlaybackBitrate: 10000000,
    allowedRenditionClasses: ['stream', 'original', 'offline'],
  },
};

const alice = fakeUser('alice');
const loadPage = async () => ({
  sync: await import('../accountSync'),
  buckets: await import('../accountBuckets'),
  generations: await import('../clearGenerations'),
  query: await import('../../../platform/query/client'),
});
type Page = Awaited<ReturnType<typeof loadPage>>;

let core: FakeCore;
let page: Page;

const signIn = (tab: Page, journal: boolean) => {
  core.cookie = alice;
  const subject = fakeSubject(alice);
  tab.sync.observeOfflineAccount(subject, fakeAccountPin(alice));
  tab.sync.observeOfflinePolicy(policy, subject);
  tab.sync.observeOfflineUserData(
    { available: true, enabled: true, syncAvailable: journal },
    subject
  );
};
const applies = () =>
  core.requests.filter((request) => request.path === '/api/v1/account-sync/apply');
const stored = async (tab: Page) => {
  const digest = await tab.buckets.subjectDigest(fakeSubject(alice));
  const raw = localStorage.getItem(tab.buckets.clearGenerationsStorageKey(digest));
  return raw ? JSON.parse(raw) : null;
};

beforeEach(async () => {
  vi.resetModules();
  localStorage.clear();
  sessionStorage.clear();
  vi.stubGlobal('indexedDB', new IDBFactory());
  vi.stubGlobal('crypto', webcrypto);
  core = createFakeCore();
  vi.stubGlobal('fetch', core.fetch);
  page = await loadPage();
});

afterEach(async () => {
  page.sync.retireOfflineAccount();
  await page.sync.finishOfflineAccountRetirement().catch(() => undefined);
  vi.unstubAllGlobals();
});

describe('learning generations', () => {
  it('learns at sign-in from GET /api/v1/user-data and from every answer header', async () => {
    signIn(page, false);
    core.clear(alice.id, ['history']);
    await page.generations.readClearGenerations();
    const subject = fakeSubject(alice);
    expect(page.generations.heldClearGeneration(subject, 'history')).toBe(1);
    expect(page.generations.heldClearGeneration(subject, 'settings')).toBe(0);

    // A settings read answers with the header: a clear made elsewhere since is learned from it.
    core.clear(alice.id, ['settings']);
    await page.sync.readAccountSettingDocument('visual');
    await page.generations.clearGenerationsLearned();
    expect(page.generations.heldClearGeneration(subject, 'settings')).toBe(1);
    expect((await stored(page)).generations).toMatchObject({ history: 1, settings: 1 });
  });

  it('shares an account’s generations with the browser’s other tabs, a refusal’s lower value included', async () => {
    signIn(page, false);
    await page.generations.readClearGenerations();
    vi.resetModules();
    const other = await loadPage();
    signIn(other, false);
    const subject = fakeSubject(alice);
    const token = page.sync.captureAccount();
    const key = page.buckets.clearGenerationsStorageKey(await page.buckets.subjectDigest(subject));
    // The other tab loads the account's generations from the shared bucket.
    await other.generations.clearGenerationFor('history', other.sync.captureAccount());
    // The other tab caches history-based recommendations in its own query client; this tab's
    // client never holds them, so only the other tab's own effects can invalidate them.
    const candidates = ['velvet', 'recommendation-candidates', 'library', 'all'] as const;
    other.query.queryClient.setQueryData(candidates, []);
    const invalidated = () => other.query.queryClient.getQueryState(candidates)?.isInvalidated;

    await page.generations.learnClearGenerations(token, { history: 5 });
    expect(invalidated()).toBe(false);
    expect(page.query.queryClient).not.toBe(other.query.queryClient);
    window.dispatchEvent(new StorageEvent('storage', { key, newValue: localStorage.getItem(key) }));
    await vi.waitFor(() =>
      expect(other.generations.heldClearGeneration(subject, 'history')).toBe(5)
    );
    // The other tab dropped its server copy of history (a change it learned from this tab).
    await vi.waitFor(() => expect(invalidated()).toBe(true));

    // A refusal adopts a lower value (the namespace was reset): the other tab follows it, and
    // drops its server copy again.
    other.query.queryClient.setQueryData(candidates, []);
    expect(invalidated()).toBe(false);
    await page.generations.learnClearGenerations(token, { history: 2 }, 'history');
    window.dispatchEvent(new StorageEvent('storage', { key, newValue: localStorage.getItem(key) }));
    await vi.waitFor(() =>
      expect(other.generations.heldClearGeneration(subject, 'history')).toBe(2)
    );
    await vi.waitFor(() => expect(invalidated()).toBe(true));
    other.sync.retireOfflineAccount();
  });
});

describe('only the account a request was made for learns from its answer', () => {
  it('a cross-tab sign-in during an in-flight read never teaches this account the other’s generations', async () => {
    signIn(page, false);
    await page.generations.readClearGenerations();
    const subject = fakeSubject(alice);
    const bob = fakeUser('bob');
    core.clear(bob.id, ['settings', 'history']);
    const checks = vi.fn();
    window.addEventListener('velvet-account-check', checks);
    // Another tab signs Bob in while this tab's status read is on its way: Core answers for Bob.
    core.beforeArrive = (_method, path) => {
      if (path === '/api/v1/user-data') core.cookie = bob;
    };

    await page.generations.readClearGenerations();
    await page.generations.clearGenerationsLearned();

    // Neither the header nor the body is learned for Alice, and the tab checks its session.
    expect(page.generations.heldClearGeneration(subject, 'settings')).toBe(0);
    expect(page.generations.heldClearGeneration(subject, 'history')).toBe(0);
    expect((await stored(page)).generations).toMatchObject({ settings: 0, history: 0 });
    expect(checks).toHaveBeenCalled();
    window.removeEventListener('velvet-account-check', checks);
  });

  it('a write whose generation Core answers for another account is dropped as an account change', async () => {
    // Signed in, but the generations are not read yet when Bob's session replaces Alice's.
    signIn(page, false);
    core.cookie = fakeUser('bob');

    await expect(
      page.sync.saveAccountSetting('preferences', { theme: 'dark' })
    ).rejects.toBeInstanceOf(page.sync.AccountChangedError);
    expect(core.requests.some((request) => request.path === '/api/v1/user-data')).toBe(true);
    expect(core.requests.some((request) => request.method === 'PUT')).toBe(false);
    expect(page.generations.heldClearGeneration(fakeSubject(alice), 'settings')).toBeUndefined();
  });

  it('a register another tab wrote is adopted with its effects before its generation is used', async () => {
    signIn(page, false);
    await page.generations.readClearGenerations();
    vi.resetModules();
    const other = await loadPage();
    signIn(other, false);
    const subject = fakeSubject(alice);
    const otherToken = other.sync.captureAccount();
    await other.generations.clearGenerationFor('recommendation_feedback', otherToken);
    // The other tab caches a server copy of the feedback, in its own query client.
    const key = ['velvet', 'recommendation-feedback', subject] as const;
    other.query.queryClient.setQueryData(key, { items: [] });

    // This tab learns a clear of feedback; no storage event reaches the other tab.
    await page.generations.learnClearGenerations(page.sync.captureAccount(), {
      recommendation_feedback: 1,
    });
    expect(other.query.queryClient.getQueryState(key)?.isInvalidated).toBe(false);

    // Before the other tab uses the merged generation, it drops its server copy.
    expect(await other.generations.clearGenerationFor('recommendation_feedback', otherToken)).toBe(
      1
    );
    expect(other.query.queryClient.getQueryState(key)?.isInvalidated).toBe(true);
    other.sync.retireOfflineAccount();
  });
});

describe('writes carry their category’s generation', () => {
  it('a direct settings write sends it, and Core refuses one made before a clear elsewhere', async () => {
    signIn(page, false);
    await page.generations.readClearGenerations();
    await page.sync.saveAccountSetting('preferences', { theme: 'dark' });
    const put = core.requests.find((request) => request.method === 'PUT')!;
    expect(put.query.get('clearGeneration')).toBe('0');
    expect(core.document(alice.id, 'preferences')).toEqual({ theme: 'dark' });

    // Another device clears settings; this tab has not heard of it, so its next write names the
    // earlier generation. Core refuses it, the refusal is adopted and the write dropped.
    core.clear(alice.id, ['settings']);
    await expect(
      page.sync.saveAccountSetting('preferences', { theme: 'light' })
    ).rejects.toBeInstanceOf(page.generations.UserDataClearedError);
    expect(core.document(alice.id, 'preferences')).toBeNull();
    expect(page.generations.heldClearGeneration(fakeSubject(alice), 'settings')).toBe(1);
    // It is not retried, and no notice says it waits.
    expect(core.requests.filter((request) => request.method === 'PUT')).toHaveLength(2);
    expect(page.sync.accountSyncNotice()).toBeNull();

    // The next write is made under the adopted generation.
    await page.sync.saveAccountSetting('preferences', { theme: 'light' });
    expect(core.document(alice.id, 'preferences')).toEqual({ theme: 'light' });
  });

  it('a write while its category is being cleared here is dropped without a request', async () => {
    signIn(page, false);
    await page.generations.readClearGenerations();
    const end = page.generations.beginClearing(page.sync.captureAccount(), ['settings']);
    await expect(
      page.sync.saveAccountSetting('preferences', { theme: 'dark' })
    ).rejects.toBeInstanceOf(page.generations.UserDataClearedError);
    expect(core.requests.some((request) => request.method === 'PUT')).toBe(false);
    end();
  });
});

describe('the account journal', () => {
  it('a refusal without a generation map reads the generations again and drops the change', async () => {
    signIn(page, true);
    await page.generations.readClearGenerations();
    expect(await page.sync.readAccountSetting('preferences')).toBeNull();
    core.offline = true;
    await page.sync.saveAccountSetting('preferences', { theme: 'dark' });
    const [queued] = await page.sync.accountSyncEntries();

    core.clear(alice.id, ['settings']);
    core.offline = false;
    core.omitErasedMap = true;
    const before = core.requests.length;
    await page.sync.recoverAccountSync(queued.id, 'retry');

    // The refusal taught nothing: the generations were read again, and the change dropped.
    const after = core.requests.slice(before).map((request) => `${request.method} ${request.path}`);
    expect(after).toEqual(['POST /api/v1/account-sync/apply', 'GET /api/v1/user-data']);
    expect(await page.sync.accountSyncEntries()).toEqual([]);
    expect(core.document(alice.id, 'preferences')).toBeNull();
    expect(page.generations.heldClearGeneration(fakeSubject(alice), 'settings')).toBe(1);
    expect(page.generations.droppedWriteNotice()).toBe(true);
  });

  it('a 409 for a clear made elsewhere drops the queued change; the page adopts it', async () => {
    signIn(page, true);
    await page.generations.readClearGenerations();
    expect(await page.sync.readAccountSetting('preferences')).toBeNull();
    core.offline = true;
    await page.sync.saveAccountSetting('preferences', { theme: 'dark' });
    expect(await page.sync.accountSyncEntries()).toHaveLength(1);

    core.clear(alice.id, ['settings']);
    core.offline = false;
    const [queued] = await page.sync.accountSyncEntries();
    await page.sync.recoverAccountSync(queued.id, 'retry');

    // Core refused the replay: nothing was written, the change is gone, the page adopted.
    expect(applies().map((request) => request.status)).toEqual([409]);
    expect(applies()[0].body.clearGeneration).toBe(0);
    expect(core.document(alice.id, 'preferences')).toBeNull();
    expect(await page.sync.accountSyncEntries()).toEqual([]);
    await vi.waitFor(async () => expect((await stored(page)).generations.settings).toBe(1));
  });

  it('a clear learned from another device drops queued changes and server copies, keeping device-only data', async () => {
    signIn(page, true);
    await page.generations.readClearGenerations();
    expect(await page.sync.readAccountSetting('preferences')).toBeNull();
    core.offline = true;
    await page.sync.saveAccountSetting('preferences', { theme: 'dark' });
    expect(await page.sync.accountSyncEntries()).toHaveLength(1);
    const digest = await page.buckets.subjectDigest(fakeSubject(alice));
    // This page's server copy of the account's settings, and device-only data of the account.
    sessionStorage.setItem(page.buckets.accountStorageKey('visualSettingsCache', digest), '{}');
    localStorage.setItem(page.buckets.accountStorageKey('favorites', digest), '{"scenes":[]}');
    const cleared: unknown[] = [];
    window.addEventListener(page.generations.USER_DATA_CLEARED_EVENT, (event) =>
      cleared.push((event as CustomEvent).detail)
    );

    core.clear(alice.id, ['settings']);
    core.offline = false;
    // Any answer teaches it: here the status read.
    await page.generations.readClearGenerations();
    await page.generations.clearGenerationsLearned();

    await vi.waitFor(async () => expect(await page.sync.accountSyncEntries()).toEqual([]));
    expect(
      sessionStorage.getItem(page.buckets.accountStorageKey('visualSettingsCache', digest))
    ).toBeNull();
    expect(localStorage.getItem(page.buckets.accountStorageKey('favorites', digest))).toBe(
      '{"scenes":[]}'
    );
    expect(cleared).toContainEqual({ account: digest, categories: ['settings'] });
    await page.sync.flushAccountSync();
    expect(applies()).toEqual([]);
  });

  it('the journal sends no change of a category being cleared here, and sends it after', async () => {
    signIn(page, true);
    await page.generations.readClearGenerations();
    expect(await page.sync.readAccountSetting('preferences')).toBeNull();
    core.offline = true;
    await page.sync.saveAccountSetting('preferences', { theme: 'dark' });
    core.offline = false;

    const [queued] = await page.sync.accountSyncEntries();
    const end = page.generations.beginClearing(page.sync.captureAccount(), ['settings']);
    await page.sync.recoverAccountSync(queued.id, 'retry');
    expect(applies()).toEqual([]);
    const [waiting] = await page.sync.accountSyncEntries();
    // Left pending, with no attempt counted for it.
    expect(waiting).toMatchObject({ id: queued.id, state: 'pending', attempts: queued.attempts });

    end();
    await page.sync.recoverAccountSync(queued.id, 'retry');
    expect(applies().map((request) => request.status)).toEqual([200]);
    expect(core.document(alice.id, 'preferences')).toEqual({ theme: 'dark' });
  });
});
