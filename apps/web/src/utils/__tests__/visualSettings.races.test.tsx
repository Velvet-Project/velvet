import React from 'react';
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { IDBFactory } from 'fake-indexeddb';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { eventually, settled } from '../../test/pendingWork';

// Waits in this file are for the page to finish its work, not for wall-clock time: a test
// that waited 20 ms, or polled for at most a second, failed on a loaded machine.
// Counting the page's work must start before React's scheduler is loaded.
await vi.hoisted(async () => {
  const { installPendingWork } = await import('../../test/pendingWork');
  installPendingWork();
});

// These tests are about preference sync on a deployment without a personalization PIN, where the
// device-local lock (tested in personalizationLock.test.ts) shows the stored mode.
vi.mock('../personalizationLock', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../personalizationLock')>()),
  shownMode: (_digest: string | null, stored: string) => stored,
}));
import type { EffectiveClientPolicy } from '../../platform/velvet/generated';
import {
  createFakeCore,
  fakeAccountPin,
  fakeSubject,
  fakeUser,
  type CoreRequest,
  type FakeCore,
  type FakeUser,
} from '../../test/fakeCoreSettings';

// Settings saves and loads raced against account changes, overlapping loads and other
// writers. Everything below the SettingsProvider is real: visual settings, the account
// buckets, the user-data home, the account-sync journal (on fake IndexedDB) and the generated
// SDK, talking to a fake Core behind fetch. Only the session provider and runtime config are
// stubbed, as the provider's inputs.

const auth = vi.hoisted(() => ({
  current: { isAuthenticated: false, user: null as unknown },
}));
vi.mock('../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => auth.current,
}));
vi.mock('../../config/runtime', () => ({
  configService: { getConfigSync: () => ({}) },
}));
// A sign-out ends in a form navigation; here it only records that it was submitted.
vi.mock('../../platform/auth/logout', () => ({ submitLogout: vi.fn() }));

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

const loadPage = async () => ({
  sync: await import('../../modules/user-data/accountSync'),
  buckets: await import('../../modules/user-data/accountBuckets'),
  settings: await import('../visualSettings'),
  provider: await import('../../app/context/SettingsProvider'),
  query: await import('../../platform/query/client'),
  keys: await import('../../platform/query/keys'),
  capability: await import('../../platform/velvet/userDataCapability'),
  idb: await import('../../platform/velvet/offline/indexedDB'),
  outbox: await import('../../platform/velvet/offline/outbox'),
  syncSettings: await import('../../components/settings/AccountSyncSettings'),
  home: await import('../../modules/user-data/userDataHome'),
  prefs: await import('../userPreferences'),
  generations: await import('../../modules/user-data/clearGenerations'),
});
type Page = Awaited<ReturnType<typeof loadPage>>;

const alice = fakeUser('alice');
const bob = fakeUser('bob');
const SAVED = { thumbnailSize: 'small', contentCategory: 'gay', updatedAt: 1 };

let core: FakeCore;
let page: Page;
let pages: Page[];
let digests: Record<string, string>;
let cleanups: (() => void)[];

const isVisualRead = (request: CoreRequest, account: FakeUser = alice) =>
  request.account === account.id &&
  ((request.method === 'GET' && request.path === '/api/v1/user-settings/visual') ||
    (request.path === '/api/v1/account-sync/read' && request.body?.target?.id === 'visual'));
const isVisualWrite = (request: CoreRequest) =>
  (request.method === 'PUT' && request.path === '/api/v1/user-settings/visual') ||
  (request.path === '/api/v1/account-sync/apply' && request.body?.target?.id === 'visual');

// The tab's journal is admitted for the account, as ClientPolicyProvider and the user-data
// capability query do once they answer.
const admitJournal = (user: FakeUser, tab: Page = page) => {
  tab.sync.observeOfflinePolicy(policy, fakeSubject(user));
  tab.sync.observeOfflineUserData(
    { available: true, enabled: true, syncAvailable: true },
    fakeSubject(user)
  );
};

const signIn = async (
  user: FakeUser,
  options: { journal?: boolean; resolve?: boolean; tab?: Page } = {}
) => {
  const tab = options.tab ?? page;
  core.cookie = user;
  // The session as /auth/user answers it, with the account pin the gateway computed.
  const session = { ...user, accountPin: fakeAccountPin(user) };
  auth.current = { isAuthenticated: true, user: session };
  tab.query.queryClient.setQueryData(tab.keys.queryKeys.session(), session);
  tab.sync.observeOfflineAccount(fakeSubject(user), fakeAccountPin(user));
  if (options.journal) admitJournal(user, tab);
  if (options.resolve !== false) {
    digests[user.id] = (await tab.buckets.resolveAccountDigest())!;
    // The app reads the account's clear generations at sign-in (SessionAuthProvider).
    await tab.generations.readClearGenerations().catch(() => undefined);
  }
};

const cached = (user: FakeUser): Record<string, unknown> | null => {
  const stored = sessionStorage.getItem(
    page.buckets.accountStorageKey('visualSettingsCache', digests[user.id])
  );
  return stored ? JSON.parse(stored) : null;
};

const Shown = ({ tab }: { tab: Page }) => {
  const settings = tab.provider.useSettings();
  return (
    <>
      <span data-testid="thumbnail">{settings.thumbnailSize}</span>
      <span data-testid="category">{settings.contentCategory}</span>
      <span data-testid="blur">{String(settings.blurImagesEnabled)}</span>
      <button type="button" onClick={() => settings.setBlurImagesEnabled(true)}>
        blur
      </button>
    </>
  );
};
const Tree = ({ tab }: { tab: Page }) => (
  <tab.provider.SettingsProvider>
    <Shown tab={tab} />
  </tab.provider.SettingsProvider>
);
const mount = () => render(<Tree tab={page} />);
const shown = (id: string) => screen.getByTestId(id).textContent;

describe('visual settings saves are field patches over the document Core holds', () => {
  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    // Unmount first, so nothing in flight belongs to a mounted provider, then let every
    // request finish before the next test's fetch stub takes over.
    cleanup();
    core.releaseAll();
    await core.idle();
    for (const stop of cleanups) stop();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  it('1: a load abandoned on unmount never fills the next account’s tab cache', async () => {
    core.mode = 'v3';
    core.write(alice.id, SAVED);
    core.write(bob.id, { thumbnailSize: 'large', updatedAt: 1 });
    await signIn(alice);
    const aliceRead = core.hold((request) => isVisualRead(request, alice), { snapshot: true });
    const view = mount();
    await aliceRead.arrived;
    view.unmount();

    await signIn(bob);
    expect((await page.settings.loadVisualSettings())?.thumbnailSize).toBe('large');
    aliceRead.release();
    await core.idle();

    expect(cached(bob)).toMatchObject({ thumbnailSize: 'large' });
    const bobRead = core.hold((request) => isVisualRead(request, bob));
    mount();
    expect(shown('thumbnail')).toBe('large');
    bobRead.release();
  });

  it('2a: a load started before the digest resolved stays with its account when another becomes current', async () => {
    core.mode = 'v3';
    core.write(alice.id, SAVED);
    await signIn(alice, { resolve: false });
    const identity = core.hold((request) => request.path === '/auth/user');
    const aliceRead = core.hold((request) => isVisualRead(request, alice), { snapshot: true });
    const load = page.settings.loadVisualSettings().catch(() => null);
    await identity.arrived;
    expect(page.buckets.lastAccountDigest()).toBeNull();
    identity.release();
    await aliceRead.arrived;

    // Bob becomes current; nothing starts a second load.
    await signIn(bob);
    aliceRead.release();
    await load;
    await core.idle();

    expect(cached(bob)).toBeNull();
    expect(page.settings.getVisualSettingsSync().thumbnailSize).toBe('medium');
  });

  it('2b: a load answered after sign-out never fills the signed-out tab cache', async () => {
    core.mode = 'v3';
    core.write(alice.id, SAVED);
    await signIn(alice);
    const aliceRead = core.hold((request) => isVisualRead(request, alice), { snapshot: true });
    mount();
    await aliceRead.arrived;

    // Sign-out publishes the change before the provider unmounts.
    page.sync.retireOfflineAccount();
    page.buckets.publishAccountChange();
    core.cookie = null;
    aliceRead.release();
    await core.idle();

    expect(sessionStorage.getItem('visualSettingsCache')).toBeNull();
    expect(page.settings.getVisualSettingsSync().thumbnailSize).toBe('medium');
  });

  it('2c: another tab’s account change aborts this tab’s load and keeps its answer out', async () => {
    core.mode = 'v3';
    core.write(alice.id, SAVED);
    await signIn(alice);
    // As SessionAuthProvider does for this tab.
    cleanups.push(page.buckets.subscribeAccountChanges(() => page.sync.retireOfflineAccount()));
    const aliceRead = core.hold((request) => isVisualRead(request, alice), { snapshot: true });
    mount();
    const request = await aliceRead.arrived;

    const otherTab = new BroadcastChannel('velvet-account');
    otherTab.postMessage({ type: 'account-changed' });
    otherTab.close();
    // The change aborts the load at once (this tab then loads its session again).
    await eventually(() => expect(request.aborted).toBe(true));
    aliceRead.release();
    await core.idle();

    expect(sessionStorage.getItem('visualSettingsCache')).toBeNull();
    expect(request.aborted).toBe(true);
  });

  it('3: overlapping loads of one account show the successful read, and a later save keeps Core’s fields', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { resolve: false });
    // The page already knows the user-data capability, so nothing but the steps below
    // starts another load.
    await page.capability.readUserDataCapability();
    // The first load waits for identity while account sync becomes available.
    const identity = core.hold((request) => request.path === '/auth/user');
    mount();
    await identity.arrived;
    core.failReads = true;
    admitJournal(alice);
    await eventually(() =>
      expect(
        core.requests.some(
          (request) => request.path === '/api/v1/account-sync/read' && request.status === 500
        )
      ).toBe(true)
    );
    await core.idle();
    core.failReads = false;
    identity.release();
    await core.idle();

    fireEvent.click(screen.getByRole('button', { name: 'blur' }));
    await eventually(() => expect(core.document(alice.id)?.blurImagesEnabled).toBe(true));
    expect(core.document(alice.id)).toMatchObject({
      thumbnailSize: 'small',
      contentCategory: 'gay',
    });
    await eventually(() => expect(shown('thumbnail')).toBe('small'));
    expect(shown('category')).toBe('gay');
  });

  it('4: a save after account sync becomes available keeps Core’s fields and the shown settings', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice);
    expect((await page.settings.loadVisualSettings())?.thumbnailSize).toBe('small');

    admitJournal(alice);
    await page.settings.saveVisualSettings({ blurImagesEnabled: true });

    expect(core.document(alice.id)).toMatchObject({
      thumbnailSize: 'small',
      contentCategory: 'gay',
      blurImagesEnabled: true,
    });
    expect(page.settings.getVisualSettingsSync()).toMatchObject({
      thumbnailSize: 'small',
      contentCategory: 'gay',
    });
  });

  it.each([
    ['without revisions', 'v3'],
    ['with revisions', 'sync'],
  ] as const)(
    '5: an older save never finishes after a newer edit (provider %s)',
    async (_label, mode) => {
      core.mode = mode;
      core.write(alice.id, { ...SAVED, thumbnailSize: 'medium' });
      await signIn(alice);
      const olderWrite = core.hold(isVisualWrite);
      const older = page.settings.saveVisualSettings({ thumbnailSize: 'small' });
      await olderWrite.arrived;
      const newer = page.settings.saveVisualSettings({ thumbnailSize: 'large' });
      await core.idle();
      olderWrite.release();
      await Promise.all([older, newer]);
      await core.idle();

      expect(core.document(alice.id)).toMatchObject({
        thumbnailSize: 'large',
        contentCategory: 'gay',
      });
      expect(cached(alice)).toMatchObject({ thumbnailSize: 'large' });
    }
  );

  it('6: a one-field save during the first read changes only that field in Core', async () => {
    core.mode = 'v3';
    core.write(alice.id, SAVED);
    await signIn(alice);
    const firstRead = core.hold((request) => isVisualRead(request), { snapshot: true });
    const load = page.settings.loadVisualSettings();
    await firstRead.arrived;

    await page.settings.saveVisualSettings({ blurImagesEnabled: true });
    expect(core.document(alice.id)).toMatchObject({
      thumbnailSize: 'small',
      contentCategory: 'gay',
      blurImagesEnabled: true,
    });

    firstRead.release();
    await load;
    await core.idle();
    expect(cached(alice)).toMatchObject({ thumbnailSize: 'small', blurImagesEnabled: true });
  });

  it('7: migration never replaces settings Core gained meanwhile, and a read sent before it cannot hide them', async () => {
    localStorage.setItem('thumbnailSize', 'large');
    localStorage.setItem('videoPreviewEnabled', 'false');
    await signIn(alice);
    const earlierRead = core.hold((request) => isVisualRead(request), { snapshot: true });
    const load = page.settings.loadVisualSettings();
    await earlierRead.arrived;

    const migrationWrite = core.hold(isVisualWrite);
    const migrating = page.settings.migrateVisualSettingsToCore();
    await migrationWrite.arrived;
    // Another device saves while the migration's write is on its way.
    core.write(alice.id, SAVED);
    migrationWrite.release();
    expect(await migrating).toBe(true);
    earlierRead.release();
    await load;
    await core.idle();

    expect(core.document(alice.id)).toMatchObject({
      thumbnailSize: 'small',
      contentCategory: 'gay',
      videoPreviewEnabled: false,
    });
    expect(page.settings.getVisualSettingsSync()).toMatchObject({
      thumbnailSize: 'small',
      contentCategory: 'gay',
    });
  });

  it('8: unmounting aborts the load’s /account-sync/read request', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    const read = core.hold((request) => isVisualRead(request));
    const view = mount();
    const request = await read.arrived;
    expect(request.path).toBe('/api/v1/account-sync/read');

    view.unmount();
    await eventually(() => expect(request.aborted).toBe(true));
  });

  it('a one-field save while the first load is in flight never changes other Core fields', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    const firstRead = core.hold((request) => isVisualRead(request), { snapshot: true });
    mount();
    await firstRead.arrived;

    fireEvent.click(screen.getByRole('button', { name: 'blur' }));
    await eventually(() => expect(core.document(alice.id)?.blurImagesEnabled).toBe(true));
    expect(core.document(alice.id)).toMatchObject({
      thumbnailSize: 'small',
      contentCategory: 'gay',
    });

    firstRead.release();
    await eventually(() => expect(shown('thumbnail')).toBe('small'));
    expect(shown('category')).toBe('gay');
    expect(shown('blur')).toBe('true');
  });

  it('two tabs of one account saving different fields at once keep both', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    vi.resetModules();
    const otherTab = await loadPage();
    pages.push(otherTab);
    await signIn(alice, { journal: true, tab: otherTab });

    await Promise.all([
      page.settings.saveVisualSettings({ thumbnailSize: 'large' }),
      otherTab.settings.saveVisualSettings({ blurImagesEnabled: true }),
    ]);
    await eventually(() =>
      expect(core.document(alice.id)).toMatchObject({
        thumbnailSize: 'large',
        blurImagesEnabled: true,
        contentCategory: 'gay',
      })
    );
  });

  it('signing out mid-load aborts the load and leaves the signed-out settings alone', async () => {
    core.mode = 'v3';
    core.write(alice.id, SAVED);
    await signIn(alice);
    const aliceRead = core.hold((request) => isVisualRead(request, alice), { snapshot: true });
    const view = mount();
    const request = await aliceRead.arrived;

    page.sync.retireOfflineAccount();
    page.buckets.publishAccountChange();
    core.cookie = null;
    auth.current = { isAuthenticated: false, user: null };
    view.rerender(<Tree tab={page} />);
    aliceRead.release();
    await core.idle();

    expect(sessionStorage.getItem('visualSettingsCache')).toBeNull();
    expect(shown('thumbnail')).toBe('medium');
    expect(request.aborted).toBe(true);
  });
});

describe('a settings change belongs to the account it was made for', () => {
  const BOB_SAVED = { thumbnailSize: 'large', contentCategory: 'straight', updatedAt: 1 };
  const modes = [
    ['the account journal', { mode: 'sync', journal: true }],
    ['revisions without a journal', { mode: 'sync', journal: false }],
    ['a provider without revisions', { mode: 'v3', journal: false }],
  ] as const;

  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    cleanup();
    core.offline = false;
    core.releaseAll();
    await core.idle();
    vi.restoreAllMocks();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  it.each(modes)(
    'a save queued for one account is dropped when another signs in (%s)',
    async (_label, { mode, journal }) => {
      core.mode = mode;
      core.write(alice.id, SAVED);
      core.write(bob.id, BOB_SAVED);
      await signIn(alice, { journal });
      const firstWrite = core.hold(isVisualWrite);
      const first = page.settings.saveVisualSettings({ thumbnailSize: 'medium' });
      await firstWrite.arrived;
      // Alice's next change waits behind her first one.
      const queued = page.settings.saveVisualSettings({ blurImagesEnabled: true });

      await signIn(bob, { journal });
      firstWrite.release();
      await Promise.all([first, queued]);
      await core.idle();

      expect(core.document(bob.id)).toEqual(BOB_SAVED);
      expect(core.document(alice.id)?.blurImagesEnabled).toBeUndefined();
    }
  );

  it.each(modes.slice(1))(
    'a read held across a switch never writes the old account’s fields into the new one (%s)',
    async (_label, { mode }) => {
      core.mode = mode;
      core.write(alice.id, SAVED);
      core.write(bob.id, BOB_SAVED);
      await signIn(alice);
      const aliceRead = core.hold((request) => isVisualRead(request, alice), { snapshot: true });
      const saving = page.settings.saveVisualSettings({ blurImagesEnabled: true });
      const request = await aliceRead.arrived;

      await signIn(bob);
      aliceRead.release();
      await saving;
      await core.idle();

      expect(request.aborted).toBe(true);
      expect(core.document(bob.id)).toEqual(BOB_SAVED);
    }
  );

  it('a migration requested before another account signs in never touches that account', async () => {
    localStorage.setItem('thumbnailSize', 'large');
    localStorage.setItem('videoPreviewEnabled', 'false');
    core.write(bob.id, { contentCategory: 'straight', updatedAt: 1 });
    await signIn(alice, { journal: true });
    const firstWrite = core.hold(isVisualWrite);
    const saving = page.settings.saveVisualSettings({ thumbnailSize: 'small' });
    await firstWrite.arrived;
    const migrating = page.settings.migrateVisualSettingsToCore();

    await signIn(bob, { journal: true });
    firstWrite.release();
    await saving;
    expect(await migrating).toBe(false);
    await core.idle();

    expect(core.document(bob.id)).toEqual({ contentCategory: 'straight', updatedAt: 1 });
  });

  it('an unusable Core document never replaces the shown settings', async () => {
    core.mode = 'v3';
    core.write(alice.id, { thumbnailSize: 'large' });
    await signIn(alice);
    sessionStorage.setItem(
      page.buckets.accountStorageKey('visualSettingsCache', digests[alice.id]),
      JSON.stringify({ thumbnailSize: 'small', updatedAt: 1 })
    );
    mount();
    expect(shown('thumbnail')).toBe('small');
    await eventually(() =>
      expect(core.requests.some((request) => isVisualRead(request) && request.status === 200)).toBe(
        true
      )
    );
    await core.idle();
    expect(shown('thumbnail')).toBe('small');
  });

  it('a migration reports success only once Core acknowledged it and a read shows it', async () => {
    localStorage.setItem('thumbnailSize', 'large');
    await signIn(alice, { journal: true });
    core.failWrites = true;
    expect(await page.settings.migrateVisualSettingsToCore()).toBe(false);
    expect(core.document(alice.id)).toBeNull();

    // After the journal's retry backoff, the next run sends the kept intent.
    core.failWrites = false;
    const later = Date.now() + 10 * 60_000;
    vi.spyOn(Date, 'now').mockReturnValue(later);
    expect(await page.settings.migrateVisualSettingsToCore()).toBe(true);
    expect(core.document(alice.id)).toMatchObject({ thumbnailSize: 'large' });
  });

  it.each(modes.slice(1))(
    'a failed write shows the not-saved notice and leaves the tab cache alone (%s)',
    async (_label, { mode }) => {
      core.mode = mode;
      core.write(alice.id, SAVED);
      await signIn(alice);
      expect((await page.settings.loadVisualSettings())?.thumbnailSize).toBe('small');
      core.failWrites = true;

      await page.settings.saveVisualSettings({ thumbnailSize: 'large' });

      expect(page.sync.accountSyncNotice()).toBe('not_saved');
      expect(cached(alice)).toMatchObject({ thumbnailSize: 'small' });
    }
  );

  it('an edit made offline after an acknowledged save is still queued', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    expect((await page.settings.loadVisualSettings())?.thumbnailSize).toBe('small');
    // The save is applied, but no read can follow it.
    core.failReads = true;
    await page.settings.saveVisualSettings({ blurImagesEnabled: true });
    expect(core.document(alice.id)?.blurImagesEnabled).toBe(true);

    core.offline = true;
    await page.settings.saveVisualSettings({ thumbnailSize: 'large' });
    const [pending] = await page.sync.accountSyncEntries();
    expect(pending?.value).toMatchObject({
      value: { thumbnailSize: 'large', blurImagesEnabled: true, contentCategory: 'gay' },
    });
  });

  it('refuses a whole-document write of visual settings', async () => {
    await signIn(alice, { journal: true });
    await expect(
      page.sync.saveAccountSetting('visual', { thumbnailSize: 'large' })
    ).rejects.toThrow(/field patches/);
    await expect(
      page.sync.queueAccountResource({ kind: 'setting', id: 'visual' }, { value: {} })
    ).rejects.toThrow(/field patches/);
  });
});

describe('a settings change never carries another account’s state', () => {
  const PRIVATE = { id: 'private-tag', name: 'Private' };
  const ALICE_SAVED = {
    ...SAVED,
    excludedEntities: { scenes: [], studios: [], performers: [], tags: [PRIVATE] },
  };
  const BOB_SAVED = { thumbnailSize: 'large', contentCategory: 'straight', updatedAt: 1 };
  const modes = [
    ['the account journal', { mode: 'sync', journal: true }],
    ['revisions without a journal', { mode: 'sync', journal: false }],
    ['a provider without revisions', { mode: 'v3', journal: false }],
  ] as const;

  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    cleanup();
    core.failing = null;
    core.releaseAll();
    await core.idle();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  const Exclusions = ({ tab }: { tab: Page }) => {
    const settings = tab.provider.useSettings();
    return (
      <>
        <span data-testid="tags">
          {settings.excludedEntities.tags.map((tag) => tag.id).join(',')}
        </span>
        <button
          type="button"
          onClick={() => settings.addExcludedEntity('tags', { id: 'new-tag', name: 'New' })}
        >
          exclude
        </button>
      </>
    );
  };
  const ExclusionTree = ({ tab }: { tab: Page }) => (
    <tab.provider.SettingsProvider>
      <Exclusions tab={tab} />
    </tab.provider.SettingsProvider>
  );

  it('the previous account’s exclusions are never saved into the next account’s journal', async () => {
    core.write(alice.id, ALICE_SAVED);
    core.write(bob.id, BOB_SAVED);
    await signIn(alice, { journal: true });
    const view = render(<ExclusionTree tab={page} />);
    await eventually(() => expect(shown('tags')).toBe('private-tag'));

    // None of Bob's settings reads succeed.
    core.failing = (request) => isVisualRead(request, bob);
    await signIn(bob, { journal: true });
    view.rerender(<ExclusionTree tab={page} />);
    await eventually(() =>
      expect(core.requests.some((request) => isVisualRead(request, bob))).toBe(true)
    );
    await core.idle();
    expect(shown('tags')).not.toContain('private-tag');

    fireEvent.click(screen.getByRole('button', { name: 'exclude' }));
    await core.idle();
    await page.sync.flushAccountSync();
    await core.idle();
    expect(JSON.stringify(core.document(bob.id))).not.toContain('private-tag');
    expect(JSON.stringify(await page.sync.accountSyncEntries())).not.toContain('private-tag');
  });

  it.each(modes.slice(1))(
    'the previous account’s exclusions are never saved into the next account (%s)',
    async (_label, { mode, journal }) => {
      core.mode = mode;
      core.write(alice.id, ALICE_SAVED);
      core.write(bob.id, BOB_SAVED);
      await signIn(alice, { journal });
      const view = render(<ExclusionTree tab={page} />);
      await eventually(() => expect(shown('tags')).toBe('private-tag'));

      // Bob's first settings read fails.
      let failedOnce = false;
      core.failing = (request) => !failedOnce && isVisualRead(request, bob) && (failedOnce = true);
      await signIn(bob, { journal });
      view.rerender(<ExclusionTree tab={page} />);
      await eventually(() => expect(failedOnce).toBe(true));
      await core.idle();
      expect(shown('tags')).not.toContain('private-tag');

      fireEvent.click(screen.getByRole('button', { name: 'exclude' }));
      await eventually(() =>
        expect(
          (core.document(bob.id)?.excludedEntities as { tags: { id: string }[] } | undefined)?.tags
        ).toEqual([{ id: 'new-tag', name: 'New' }])
      );
      expect(JSON.stringify(core.document(bob.id))).not.toContain('private-tag');
      await eventually(() => expect(shown('tags')).toBe('new-tag'));
    }
  );

  it.each(modes.slice(1))(
    'a save answered after the account changed and came back never fills its tab cache (%s)',
    async (_label, { mode }) => {
      core.mode = mode;
      core.write(alice.id, SAVED);
      await signIn(alice);
      expect((await page.settings.loadVisualSettings())?.thumbnailSize).toBe('small');
      const write = core.hold(isVisualWrite);
      const saving = page.settings.saveVisualSettings({ thumbnailSize: 'large' });
      await write.arrived;

      // Core commits the write; before this tab handles the answer, the account switches to
      // Bob and back to Alice.
      write.release(() => {
        page.sync.observeOfflineAccount(fakeSubject(bob), fakeAccountPin(bob));
        page.sync.observeOfflineAccount(fakeSubject(alice), fakeAccountPin(alice));
      });
      await saving;
      await core.idle();

      expect(core.document(alice.id)?.thumbnailSize).toBe('large');
      expect(cached(alice)).toMatchObject({ thumbnailSize: 'small' });
    }
  );

  it('a request whose account changed during an await is never sent, even where Request rejects an aborted signal', async () => {
    // Some browsers' Request rejects an aborted signal; that must not send it unsignaled.
    const NativeRequest = Request;
    vi.stubGlobal(
      'Request',
      class extends NativeRequest {
        constructor(input: RequestInfo | URL, init?: RequestInit) {
          if (init?.signal?.aborted) throw new TypeError('The signal is aborted.');
          super(input, init);
        }
      }
    );
    core.mode = 'v3';
    core.write(alice.id, SAVED);
    core.write(bob.id, BOB_SAVED);
    await signIn(alice);
    const aliceRead = core.hold((request) => isVisualRead(request, alice), { snapshot: true });
    const saving = page.settings.saveVisualSettings({ blurImagesEnabled: true });
    await aliceRead.arrived;
    // The write's capability check must ask Core again, and waits.
    page.query.queryClient.removeQueries({ queryKey: page.keys.queryKeys.userDataCapability() });
    page.query.queryClient.removeQueries({ queryKey: page.keys.queryKeys.userDataStatus() });
    const capability = core.hold((request) => request.path === '/api/v1/system/info');
    aliceRead.release();
    await capability.arrived;

    await signIn(bob);
    capability.release();
    await saving;
    await core.idle();

    expect(core.document(bob.id)).toEqual(BOB_SAVED);
    expect(core.requests.some((request) => request.method === 'PUT')).toBe(false);
  });

  it.each([
    ['only updatedAt', { updatedAt: 1 }],
    ['only unsupported values', { updatedAt: 1, thumbnailSize: 'huge', vrFilter: 'sideways' }],
  ])('a document with %s never replaces the shown settings', async (_label, document) => {
    core.mode = 'v3';
    core.write(alice.id, document);
    await signIn(alice);
    sessionStorage.setItem(
      page.buckets.accountStorageKey('visualSettingsCache', digests[alice.id]),
      JSON.stringify({ thumbnailSize: 'small', contentCategory: 'gay', updatedAt: 1 })
    );
    mount();
    expect(shown('thumbnail')).toBe('small');
    await eventually(() =>
      expect(core.requests.some((request) => isVisualRead(request) && request.status === 200)).toBe(
        true
      )
    );
    await core.idle();
    expect(shown('thumbnail')).toBe('small');
    expect(shown('category')).toBe('gay');
    expect(cached(alice)).toMatchObject({ thumbnailSize: 'small' });
  });
});

describe('exclusion edits are membership edits, and the display belongs to its account', () => {
  const tagsOf = (userId: string) =>
    (
      (core.document(userId)?.excludedEntities as { tags?: { id: string }[] } | undefined)?.tags ??
      []
    ).map((tag) => tag.id);
  const withTags = (...ids: string[]) => ({
    ...SAVED,
    excludedEntities: {
      scenes: [],
      studios: [],
      performers: [],
      tags: ids.map((id) => ({ id, name: id.toUpperCase() })),
    },
  });

  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    cleanup();
    core.failWrites = false;
    core.releaseAll();
    await core.idle();
    vi.restoreAllMocks();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  const Controls = ({ tab }: { tab: Page }) => {
    const settings = tab.provider.useSettings();
    const user = auth.current.user as { id: string } | null;
    React.useLayoutEffect(() => {
      committed.push([
        user?.id ?? null,
        settings.excludedEntities.tags.map((tag) => tag.id).join(','),
      ]);
    });
    return (
      <>
        <span data-testid="tags">
          {settings.excludedEntities.tags.map((tag) => tag.id).join(',')}
        </span>
        <span data-testid="thumbnail">{settings.thumbnailSize}</span>
        {['a', 'b', 'n'].map((id) => (
          <button
            key={id}
            type="button"
            onClick={() => settings.addExcludedEntity('tags', { id, name: id.toUpperCase() })}
          >
            {`exclude ${id}`}
          </button>
        ))}
        <button type="button" onClick={() => settings.removeExcludedEntity('tags', 'a')}>
          include a
        </button>
        <button type="button" onClick={() => settings.setThumbnailSize('large')}>
          large
        </button>
        <button type="button" onClick={() => settings.setBlurImagesEnabled(true)}>
          blur
        </button>
      </>
    );
  };
  let committed: [string | null, string][] = [];
  const ControlTree = ({ tab }: { tab: Page }) => (
    <tab.provider.SettingsProvider>
      <Controls tab={tab} />
    </tab.provider.SettingsProvider>
  );
  // Each tab's first journal patch waits inside enqueuePatch until every tab's has entered, so
  // the tabs' saves interleave around it: all start from the same journal before any writes.
  const meetInJournal = (tabs: Page[]) => {
    let entered = 0;
    let meet!: () => void;
    const met = new Promise<void>((resolve) => (meet = resolve));
    for (const tab of tabs) {
      const outbox = tab.outbox.AccountSyncOutbox.prototype;
      const enqueuePatch = outbox.enqueuePatch;
      let first = true;
      vi.spyOn(outbox, 'enqueuePatch').mockImplementation(async function (
        this: InstanceType<typeof tab.outbox.AccountSyncOutbox>,
        ...args: Parameters<typeof enqueuePatch>
      ) {
        if (first) {
          first = false;
          if (++entered === tabs.length) meet();
          await met;
        }
        return enqueuePatch.apply(this, args);
      });
    }
  };

  it('two tabs adding exclusions at once keep both, with a yield inside enqueuePatch', async () => {
    core.write(alice.id, withTags('x'));
    await signIn(alice, { journal: true });
    vi.resetModules();
    const otherTab = await loadPage();
    pages.push(otherTab);
    await signIn(alice, { journal: true, tab: otherTab });
    meetInJournal([page, otherTab]);
    const first = render(<ControlTree tab={page} />);
    const second = render(<ControlTree tab={otherTab} />);
    await eventually(() =>
      expect(within(first.container).getByTestId('tags').textContent).toBe('x')
    );
    await eventually(() =>
      expect(within(second.container).getByTestId('tags').textContent).toBe('x')
    );

    fireEvent.click(within(first.container).getByRole('button', { name: 'exclude a' }));
    fireEvent.click(within(second.container).getByRole('button', { name: 'exclude b' }));
    // A tab's entry queued behind one the other tab is sending is sent by a later flush (as
    // the periodic flush does); what matters here is what the two entries write.
    await eventually(async () => {
      await page.sync.flushAccountSync();
      await otherTab.sync.flushAccountSync();
      expect(tagsOf(alice.id).sort()).toEqual(['a', 'b', 'x']);
    });
    await core.idle();
    expect(tagsOf(alice.id).sort()).toEqual(['a', 'b', 'x']);
  });

  it('refuses a block over the limit, but keeps what two tabs added past it', async () => {
    const stored = Array.from({ length: 49 }, (_, index) => `t${index}`);
    core.write(alice.id, withTags(...stored));
    await signIn(alice, { journal: true });
    vi.resetModules();
    const otherTab = await loadPage();
    pages.push(otherTab);
    await signIn(alice, { journal: true, tab: otherTab });
    meetInJournal([page, otherTab]);
    const first = render(<ControlTree tab={page} />);
    const second = render(<ControlTree tab={otherTab} />);
    const tags = (tab: typeof first) =>
      within(tab.container).getByTestId('tags').textContent!.split(',');
    await eventually(() => expect([tags(first), tags(second)]).toEqual([stored, stored]));

    // Each tab has room for one; the account then holds 51.
    fireEvent.click(within(first.container).getByRole('button', { name: 'exclude a' }));
    fireEvent.click(within(second.container).getByRole('button', { name: 'exclude b' }));
    await eventually(async () => {
      await page.sync.flushAccountSync();
      await otherTab.sync.flushAccountSync();
      expect(tagsOf(alice.id).sort()).toEqual([...stored, 'a', 'b'].sort());
    });
    await eventually(() => expect(tags(first)).toHaveLength(51));

    fireEvent.click(within(first.container).getByRole('button', { name: 'exclude n' }));
    await page.sync.flushAccountSync();
    await core.idle();
    expect(tags(first)).not.toContain('n');
    expect(tagsOf(alice.id)).not.toContain('n');
    expect(tagsOf(alice.id)).toHaveLength(51);
  });

  it('a removal queued over a stale list keeps an entity added elsewhere', async () => {
    core.write(alice.id, withTags('a'));
    await signIn(alice, { journal: true });
    render(<ControlTree tab={page} />);
    await eventually(() => expect(shown('tags')).toBe('a'));
    // Another device adds c; this tab still knows only a.
    core.write(alice.id, withTags('a', 'c'));

    fireEvent.click(screen.getByRole('button', { name: 'include a' }));
    await eventually(() => expect(tagsOf(alice.id)).not.toContain('a'));
    await core.idle();
    expect(tagsOf(alice.id)).toEqual(['c']);
  });

  it.each([
    ['revisions without a journal', 'sync'],
    ['a provider without revisions', 'v3'],
  ] as const)(
    'a change that could not be saved is undone and stays reported until that setting is saved (%s)',
    async (_label, mode) => {
      core.mode = mode;
      core.write(alice.id, withTags('x'));
      await signIn(alice);
      render(<ControlTree tab={page} />);
      await eventually(() => expect(shown('tags')).toBe('x'));
      core.failWrites = true;

      fireEvent.click(screen.getByRole('button', { name: 'exclude n' }));
      await eventually(() => expect(screen.getByRole('alert')).toBeInTheDocument());
      expect(shown('tags')).toBe('x');
      fireEvent.click(screen.getByRole('button', { name: 'large' }));
      await eventually(() => expect(shown('thumbnail')).toBe('small'));

      // A later, unrelated success does not clear the report.
      core.failWrites = false;
      fireEvent.click(screen.getByRole('button', { name: 'blur' }));
      await eventually(() => expect(core.document(alice.id)?.blurImagesEnabled).toBe(true));
      await core.idle();
      expect(screen.getByRole('alert')).toBeInTheDocument();
      expect(shown('tags')).toBe('x');

      // Saving one of the failed settings clears only that one; the notice names each.
      expect(screen.getByRole('alert').textContent).toContain('Thumbnail size');
      expect(screen.getByRole('alert').textContent).toContain('Exclusions');
      fireEvent.click(screen.getByRole('button', { name: 'large' }));
      await eventually(() => expect(core.document(alice.id)?.thumbnailSize).toBe('large'));
      await core.idle();
      expect(screen.getByRole('alert').textContent).not.toContain('Thumbnail size');
      fireEvent.click(screen.getByRole('button', { name: 'exclude n' }));
      await eventually(() => expect(tagsOf(alice.id)).toContain('n'));
      await core.idle();
      expect(screen.queryByRole('alert')).toBeNull();
    }
  );

  it.each([
    ['a list', { updatedAt: 1, excludedEntities: [] }],
    ['lists that are not lists', { updatedAt: 1, excludedEntities: { tags: 'x' } }],
  ])('an exclusion container holding %s is not a usable document', async (_label, document) => {
    core.mode = 'v3';
    core.write(alice.id, document);
    await signIn(alice);
    sessionStorage.setItem(
      page.buckets.accountStorageKey('visualSettingsCache', digests[alice.id]),
      JSON.stringify({ thumbnailSize: 'small', updatedAt: 1 })
    );
    mount();
    await eventually(() =>
      expect(core.requests.some((request) => isVisualRead(request) && request.status === 200)).toBe(
        true
      )
    );
    await core.idle();
    expect(shown('thumbnail')).toBe('small');
  });

  it('no frame ever commits the previous account’s settings for the next account', async () => {
    core.mode = 'v3';
    core.write(alice.id, withTags('private-tag'));
    core.write(bob.id, { thumbnailSize: 'large', updatedAt: 1 });
    await signIn(alice);
    committed = [];
    const view = render(<ControlTree tab={page} />);
    await eventually(() => expect(shown('tags')).toBe('private-tag'));

    const bobRead = core.hold((request) => isVisualRead(request, bob));
    await signIn(bob);
    view.rerender(<ControlTree tab={page} />);
    await bobRead.arrived;
    expect(
      committed.filter(([account, tags]) => account === 'bob' && tags.includes('private-tag'))
    ).toEqual([]);
    bobRead.release();
  });
});

describe('the display replays outstanding changes over confirmed settings', () => {
  const withTags = (...ids: string[]) => ({
    ...SAVED,
    excludedEntities: {
      scenes: [],
      studios: [],
      performers: [],
      tags: ids.map((id) => ({ id, name: id.toUpperCase() })),
    },
  });
  const modes = [
    ['revisions without a journal', 'sync'],
    ['a provider without revisions', 'v3'],
  ] as const;

  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    cleanup();
    core.failWrites = false;
    core.contendApplies = false;
    core.releaseAll();
    await core.idle();
    vi.restoreAllMocks();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  const Edits = ({ tab }: { tab: Page }) => {
    const settings = tab.provider.useSettings();
    return (
      <>
        <span data-testid="tags">
          {settings.excludedEntities.tags.map((tag) => tag.id).join(',')}
        </span>
        <span data-testid="thumbnail">{settings.thumbnailSize}</span>
        {(['large', 'medium'] as const).map((size) => (
          <button key={size} type="button" onClick={() => settings.setThumbnailSize(size)}>
            {size}
          </button>
        ))}
        <button
          type="button"
          onClick={() => settings.addExcludedEntity('tags', { id: 'a', name: 'A' })}
        >
          exclude a
        </button>
        <button type="button" onClick={() => settings.removeExcludedEntity('tags', 'a')}>
          include a
        </button>
      </>
    );
  };
  const EditTree = ({ tab }: { tab: Page }) => (
    <tab.provider.SettingsProvider>
      <Edits tab={tab} />
    </tab.provider.SettingsProvider>
  );

  it.each(modes)(
    'two failed changes of one setting show its confirmed value (%s)',
    async (_label, mode) => {
      core.mode = mode;
      core.write(alice.id, SAVED);
      await signIn(alice);
      render(<EditTree tab={page} />);
      await eventually(() => expect(shown('thumbnail')).toBe('small'));
      const firstWrite = core.hold(isVisualWrite);
      fireEvent.click(screen.getByRole('button', { name: 'large' }));
      await firstWrite.arrived;
      fireEvent.click(screen.getByRole('button', { name: 'medium' }));
      expect(shown('thumbnail')).toBe('medium');

      core.failWrites = true;
      firstWrite.release();
      await eventually(() => expect(screen.getByRole('alert')).toBeInTheDocument());
      await core.idle();
      expect(shown('thumbnail')).toBe('small');
      expect(screen.getByRole('alert').textContent).toContain('Thumbnail size');
    }
  );

  it.each(modes)(
    'a failed removal and a failed re-add of one entity keep the entity (%s)',
    async (_label, mode) => {
      core.mode = mode;
      core.write(alice.id, withTags('a'));
      await signIn(alice);
      render(<EditTree tab={page} />);
      await eventually(() => expect(shown('tags')).toBe('a'));
      core.failWrites = true;

      fireEvent.click(screen.getByRole('button', { name: 'include a' }));
      fireEvent.click(screen.getByRole('button', { name: 'exclude a' }));
      await eventually(() => expect(screen.getByRole('alert')).toBeInTheDocument());
      await core.idle();
      expect(shown('tags')).toBe('a');
    }
  );

  it('a change the journal gives up on is reported, and a later queued one stays shown', async () => {
    core.write(alice.id, withTags('x'));
    await signIn(alice, { journal: true });
    render(<EditTree tab={page} />);
    await eventually(() => expect(shown('tags')).toBe('x'));
    core.contendApplies = true;

    fireEvent.click(screen.getByRole('button', { name: 'exclude a' }));
    await eventually(() => expect(screen.getByRole('alert')).toBeInTheDocument());
    await core.idle();
    expect(shown('tags')).toBe('x');
    expect(screen.getByRole('alert').textContent).toContain('Exclusions');
    const [conflicted] = await page.sync.accountSyncEntries();
    expect(conflicted?.state).toBe('conflict');

    // The next attempt waits behind the conflict: queued, so it stays shown.
    fireEvent.click(screen.getByRole('button', { name: 'exclude a' }));
    await core.idle();
    expect(shown('tags')).toBe('x,a');
  });

  it('a send that fails after the journal took the change keeps it shown as queued', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    render(<EditTree tab={page} />);
    await eventually(() => expect(shown('thumbnail')).toBe('small'));
    vi.spyOn(page.outbox.AccountSyncOutbox.prototype, 'flush').mockRejectedValueOnce(
      new Error('The journal could not be sent.')
    );

    fireEvent.click(screen.getByRole('button', { name: 'large' }));
    await core.idle();
    await eventually(async () =>
      expect((await page.sync.accountSyncEntries())[0]?.value).toMatchObject({
        value: { thumbnailSize: 'large' },
      })
    );
    expect(shown('thumbnail')).toBe('large');
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it.each(modes)(
    'a failure from an earlier sign-in never touches a later sign-in of the same account (%s)',
    async (_label, mode) => {
      core.mode = mode;
      core.write(alice.id, SAVED);
      core.write(bob.id, { thumbnailSize: 'large', updatedAt: 1 });
      await signIn(alice);
      const view = render(<EditTree tab={page} />);
      await eventually(() => expect(shown('thumbnail')).toBe('small'));
      // The save waits on the session lookup, which no account change aborts.
      const lookup = core.hold((request) => request.path === '/auth/user');
      fireEvent.click(screen.getByRole('button', { name: 'medium' }));
      await lookup.arrived;

      await signIn(bob);
      view.rerender(<EditTree tab={page} />);
      await signIn(alice);
      view.rerender(<EditTree tab={page} />);
      await eventually(() =>
        expect(
          core.requests.filter((request) => isVisualRead(request, alice) && request.status === 200)
            .length
        ).toBeGreaterThan(1)
      );
      await core.idle();
      lookup.release();
      await core.idle();

      expect(screen.queryByRole('alert')).toBeNull();
      expect(shown('thumbnail')).toBe('small');
    }
  );

  it('a not-saved notice belongs to its document: another document’s save keeps it, its own acknowledgment clears it', async () => {
    core.write(alice.id, withTags('x'));
    await signIn(alice, { journal: true });
    core.contendApplies = true;
    await page.settings.editExcludedEntities({ type: 'tags', add: { id: 'a', name: 'A' } });
    expect(page.sync.accountSyncNotice()).toBe('not_saved');

    core.contendApplies = false;
    await page.sync.readAccountSetting('preferences');
    await page.sync.saveAccountSetting('preferences', { theme: 'dark' });
    expect(core.document(alice.id, 'preferences')).toEqual({ theme: 'dark' });
    expect(page.sync.accountSyncNotice()).toBe('not_saved');

    const [conflicted] = await page.sync.accountSyncEntries();
    await page.sync.recoverAccountSync(conflicted.id, 'keepLocal');
    await core.idle();
    expect(page.sync.accountSyncNotice()).toBeNull();
  });

  it('a read-back counts a membership edit only when the read shows it', async () => {
    core.write(alice.id, withTags('x'));
    await signIn(alice);
    const readBack = core.hold(
      (request) => isVisualRead(request) && core.requests.some((item) => isVisualWrite(item))
    );
    const patching = page.sync.patchAccountSetting(
      'visual',
      {
        set: { updatedAt: 2 },
        members: [{ field: 'excludedEntities', list: 'tags', add: { id: 'a', name: 'A' } }],
      },
      { account: page.sync.captureAccount(), readBack: true }
    );
    await readBack.arrived;
    // Another device removes it before the read-back, keeping the rest as written.
    core.write(alice.id, { ...withTags('x'), updatedAt: 2 });
    readBack.release();
    expect((await patching).acknowledged).toBe(false);
  });
});

describe('account sessions and the journal stay in step with the display', () => {
  const modes = [
    ['revisions without a journal', 'sync'],
    ['a provider without revisions', 'v3'],
  ] as const;

  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    cleanup();
    core.failWrites = false;
    core.contendApplies = false;
    core.offline = false;
    core.failing = null;
    core.releaseAll();
    await core.idle();
    vi.restoreAllMocks();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  const Sizes = ({ tab }: { tab: Page }) => {
    const settings = tab.provider.useSettings();
    return (
      <>
        <span data-testid="thumbnail">{settings.thumbnailSize}</span>
        {(['large', 'medium'] as const).map((size) => (
          <button key={size} type="button" onClick={() => settings.setThumbnailSize(size)}>
            {size}
          </button>
        ))}
      </>
    );
  };
  const SizeTree = ({ tab }: { tab: Page }) => (
    <tab.provider.SettingsProvider>
      <Sizes tab={tab} />
    </tab.provider.SettingsProvider>
  );
  const visualReadsOk = (since: number) =>
    core.requests.slice(since).filter((request) => isVisualRead(request) && request.status === 200)
      .length;

  it.each(modes)(
    'a re-session of the same account starts afresh, and later changes still show (%s)',
    async (_label, mode) => {
      core.mode = mode;
      core.write(alice.id, SAVED);
      await signIn(alice);
      render(<SizeTree tab={page} />);
      await eventually(() => expect(shown('thumbnail')).toBe('small'));
      const inFlight = core.hold(isVisualWrite);
      fireEvent.click(screen.getByRole('button', { name: 'large' }));
      await inFlight.arrived;

      // The same account's session ends and begins again; no other account renders between.
      const before = core.requests.length;
      act(() => {
        page.sync.retireOfflineAccount();
        page.sync.observeOfflineAccount(fakeSubject(alice), fakeAccountPin(alice));
      });
      await eventually(() => expect(visualReadsOk(before)).toBeGreaterThan(0));
      await core.idle();
      expect(shown('thumbnail')).toBe('small');
      inFlight.release();
      await core.idle();

      fireEvent.click(screen.getByRole('button', { name: 'medium' }));
      await eventually(() => expect(core.document(alice.id)?.thumbnailSize).toBe('medium'));
      await core.idle();
      expect(shown('thumbnail')).toBe('medium');
      expect(screen.queryByRole('alert')).toBeNull();
    }
  );

  it('a load during an unresolved save never makes its value confirmed', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    render(<SizeTree tab={page} />);
    await eventually(() => expect(shown('thumbnail')).toBe('small'));
    const firstSend = core.hold(isVisualWrite);
    fireEvent.click(screen.getByRole('button', { name: 'large' }));
    await firstSend.arrived;
    // A load reads the journal while the change is on its way, and so sees it queued.
    await core.idle();
    const before = core.requests.length;
    act(() => {
      window.dispatchEvent(new Event('velvet-account-sync'));
    });
    await eventually(() => expect(visualReadsOk(before)).toBeGreaterThan(0));
    await core.idle();

    core.failing = (request) => isVisualRead(request);
    core.contendApplies = true;
    firstSend.release();
    await eventually(() => expect(screen.getByRole('alert')).toBeInTheDocument());
    await core.idle();
    expect(shown('thumbnail')).toBe('small');
  });

  it('a queued change the journal later stops is named and leaves the display', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    render(<SizeTree tab={page} />);
    await eventually(() => expect(shown('thumbnail')).toBe('small'));
    core.offline = true;
    fireEvent.click(screen.getByRole('button', { name: 'large' }));
    await eventually(async () =>
      expect((await page.sync.accountSyncEntries())[0]?.state).toBe('pending')
    );
    await core.idle();
    expect(shown('thumbnail')).toBe('large');
    expect(screen.queryByRole('alert')).toBeNull();

    // A background flush, after the retry backoff, finds Core changing under it each time.
    core.offline = false;
    core.contendApplies = true;
    const later = Date.now() + 10 * 60_000;
    vi.spyOn(Date, 'now').mockReturnValue(later);
    await act(() => page.sync.flushAccountSync());
    await eventually(() => expect(screen.getByRole('alert')).toBeInTheDocument());
    await core.idle();
    expect(shown('thumbnail')).toBe('small');
  });

  it('a document’s notice ends once a later flush sends what a failed send left queued', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    vi.spyOn(page.outbox.AccountSyncOutbox.prototype, 'flush').mockRejectedValueOnce(
      new Error('The journal could not be sent.')
    );
    await page.settings.saveVisualSettings({ thumbnailSize: 'large' });
    expect(page.sync.accountSyncNotice()).toBe('pending');

    await page.sync.flushAccountSync();
    expect(core.document(alice.id)?.thumbnailSize).toBe('large');
    expect(page.sync.accountSyncNotice()).toBeNull();
  });

  it('discarding a conflict keeps the document’s notice while later changes remain queued', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    core.contendApplies = true;
    await page.settings.editExcludedEntities({ type: 'tags', add: { id: 'a', name: 'A' } });
    expect(page.sync.accountSyncNotice()).toBe('not_saved');
    core.contendApplies = false;
    await page.settings.saveVisualSettings({ blurImagesEnabled: true });
    const entries = await page.sync.accountSyncEntries();
    expect(entries.map((entry) => entry.state)).toEqual(['conflict', 'pending']);

    await page.sync.recoverAccountSync(entries[0].id, 'discard');
    expect(page.sync.accountSyncNotice()).not.toBeNull();

    await page.sync.flushAccountSync();
    expect(core.document(alice.id)?.blurImagesEnabled).toBe(true);
    expect(page.sync.accountSyncNotice()).toBeNull();
  });
});

describe('writes name their account, and the journal reports what it dropped', () => {
  const BOB_SAVED = { thumbnailSize: 'large', contentCategory: 'straight', updatedAt: 1 };

  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    cleanup();
    core.contendApplies = false;
    core.offline = false;
    core.failing = null;
    core.releaseAll();
    await core.idle();
    vi.restoreAllMocks();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  const Sizes = ({ tab }: { tab: Page }) => {
    const settings = tab.provider.useSettings();
    return (
      <>
        <span data-testid="thumbnail">{settings.thumbnailSize}</span>
        {(['large', 'medium'] as const).map((size) => (
          <button key={size} type="button" onClick={() => settings.setThumbnailSize(size)}>
            {size}
          </button>
        ))}
      </>
    );
  };
  const SizeTree = ({ tab }: { tab: Page }) => (
    <tab.provider.SettingsProvider>
      <Sizes tab={tab} />
    </tab.provider.SettingsProvider>
  );
  // Past the journal's retry backoff, well within its seven-day expiry.
  const later = () => {
    const at = Date.now() + 10 * 60_000;
    vi.spyOn(Date, 'now').mockReturnValue(at);
  };
  const reload = () =>
    act(() => {
      window.dispatchEvent(new Event('velvet-account-sync'));
    });

  it('a change queued for one account is never applied after another tab signs in another', async () => {
    core.write(alice.id, SAVED);
    core.write(bob.id, BOB_SAVED);
    await signIn(alice, { journal: true });
    expect((await page.settings.loadVisualSettings())?.thumbnailSize).toBe('small');
    core.offline = true;
    await page.settings.saveVisualSettings({ blurImagesEnabled: true });
    const checks: Event[] = [];
    const listen = (event: Event) => checks.push(event);
    window.addEventListener('velvet-account-check', listen);
    cleanups.push(() => window.removeEventListener('velvet-account-check', listen));

    // Another tab signs Bob in: the shared session changes, and this tab is not told.
    core.cookie = bob;
    core.offline = false;
    later();
    await page.sync.flushAccountSync();
    await core.idle();

    expect(core.document(bob.id)).toEqual(BOB_SAVED);
    expect(core.document(alice.id)?.blurImagesEnabled).toBeUndefined();
    // A mismatch is an account switch: Alice is retired here as a sign-out would retire her,
    // her unsent change with her, and a notice says so.
    expect(page.sync.captureAccount().subject).toBeNull();
    expect(page.sync.accountSwitchNotice()).toBe(true);
    expect(checks.length).toBeGreaterThan(0);
  });

  it('a change waiting for a read is never based on another account’s document', async () => {
    core.write(alice.id, SAVED);
    core.write(bob.id, BOB_SAVED);
    await signIn(alice, { journal: true });
    core.offline = true;
    // Queued before any read: it waits for one.
    await page.settings.saveVisualSettings({ blurImagesEnabled: true });
    expect((await page.sync.accountSyncEntries())[0]?.unbased).toBe(true);

    core.cookie = bob;
    core.offline = false;
    later();
    await page.sync.flushAccountSync();
    await core.idle();

    expect(core.document(bob.id)).toEqual(BOB_SAVED);
    expect(page.sync.captureAccount().subject).toBeNull();
    expect(page.sync.accountSwitchNotice()).toBe(true);
  });

  it.each([
    ['revisions without a journal', 'sync'],
    ['a provider without revisions', 'v3'],
  ] as const)(
    'a save made after another tab signed in another account is refused (%s)',
    async (_label, mode) => {
      core.mode = mode;
      core.write(alice.id, SAVED);
      core.write(bob.id, BOB_SAVED);
      await signIn(alice);
      expect((await page.settings.loadVisualSettings())?.thumbnailSize).toBe('small');
      // The save's read still answers for Alice; its write then goes out with Bob's session.
      const aliceRead = core.hold((request) => isVisualRead(request, alice), { snapshot: true });
      const saving = page.settings.saveVisualSettings({ blurImagesEnabled: true });
      await aliceRead.arrived;
      core.cookie = bob;
      aliceRead.release();
      expect((await saving).outcome).toBe('failed');
      await core.idle();

      expect(core.document(bob.id)).toEqual(BOB_SAVED);
    }
  );

  it('a queued change dropped elsewhere is named, not shown as saved', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    render(<SizeTree tab={page} />);
    await eventually(() => expect(shown('thumbnail')).toBe('small'));
    core.offline = true;
    fireEvent.click(screen.getByRole('button', { name: 'large' }));
    await eventually(async () => expect((await page.sync.accountSyncEntries()).length).toBe(1));
    await core.idle();
    expect(shown('thumbnail')).toBe('large');

    // Another tab discards it.
    core.offline = false;
    const [queued] = await page.sync.accountSyncEntries();
    await page.sync.recoverAccountSync(queued.id, 'discard');
    reload();
    await eventually(() => expect(screen.getByRole('alert')).toBeInTheDocument());
    expect(shown('thumbnail')).toBe('small');
  });

  it('a stopped change is reported even when the server document cannot be read', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    render(<SizeTree tab={page} />);
    await eventually(() => expect(shown('thumbnail')).toBe('small'));
    core.offline = true;
    fireEvent.click(screen.getByRole('button', { name: 'large' }));
    await eventually(async () => expect((await page.sync.accountSyncEntries()).length).toBe(1));
    await core.idle();

    // A newer version of the app stores a document this one cannot read; this change then
    // conflicts until the journal gives up.
    core.write(alice.id, { updatedAt: 2, layout: 'future' });
    core.offline = false;
    core.contendApplies = true;
    later();
    await act(() => page.sync.flushAccountSync());
    await eventually(() => expect(screen.getByRole('alert')).toBeInTheDocument());
    await core.idle();
    expect(shown('thumbnail')).toBe('small');
  });

  it('a later acknowledged change of a failed setting clears its notice', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    render(<SizeTree tab={page} />);
    await eventually(() => expect(shown('thumbnail')).toBe('small'));
    core.contendApplies = true;
    fireEvent.click(screen.getByRole('button', { name: 'large' }));
    await eventually(() => expect(screen.getByRole('alert')).toBeInTheDocument());
    await core.idle();
    core.contendApplies = false;
    const [conflicted] = await page.sync.accountSyncEntries();
    await page.sync.recoverAccountSync(conflicted.id, 'discard');

    core.offline = true;
    fireEvent.click(screen.getByRole('button', { name: 'medium' }));
    await eventually(async () => expect((await page.sync.accountSyncEntries()).length).toBe(1));
    await core.idle();
    core.offline = false;
    later();
    await act(() => page.sync.flushAccountSync());
    await eventually(() => expect(core.document(alice.id)?.thumbnailSize).toBe('medium'));
    await eventually(() => expect(screen.queryByRole('alert')).toBeNull());
    expect(shown('thumbnail')).toBe('medium');
  });

  it('the tab cache holds only the acknowledged document', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    render(<SizeTree tab={page} />);
    await eventually(() => expect(shown('thumbnail')).toBe('small'));
    core.offline = true;
    fireEvent.click(screen.getByRole('button', { name: 'large' }));
    await eventually(async () => expect((await page.sync.accountSyncEntries()).length).toBe(1));
    await core.idle();
    reload();
    await core.idle();
    expect(shown('thumbnail')).toBe('large');
    expect(cached(alice)).toMatchObject({ thumbnailSize: 'small' });
  });

  it('the sync panel never shows rows from a read older than one already shown', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    core.offline = true;
    await page.settings.saveVisualSettings({ blurImagesEnabled: true });
    render(<page.syncSettings.default />);
    await eventually(() =>
      expect(screen.getByRole('button', { name: 'Retry' })).toBeInTheDocument()
    );

    // Every journal read from now on answers only when released, in an order chosen here.
    const held: { release: () => void }[] = [];
    const pending = page.outbox.AccountSyncOutbox.prototype.pending;
    vi.spyOn(page.outbox.AccountSyncOutbox.prototype, 'pending').mockImplementation(async function (
      this: InstanceType<typeof page.outbox.AccountSyncOutbox>,
      ...args: Parameters<typeof pending>
    ) {
      const answer = await pending.apply(this, args);
      await new Promise<void>((release) => held.push({ release }));
      return answer;
    });
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await eventually(() => expect(held.length).toBeGreaterThan(0));
    await core.idle();
    const beforeSend = held.length;

    // The change is sent; the newest read shows nothing pending.
    core.offline = false;
    later();
    await act(() => page.sync.flushAccountSync());
    await eventually(() => expect(held.length).toBeGreaterThan(beforeSend));
    const newest = held.splice(held.length - 1, 1)[0];
    await act(async () => newest.release());
    await eventually(() =>
      expect(screen.getByText('No pending settings changes.')).toBeInTheDocument()
    );
    for (const older of held.splice(0)) await act(async () => older.release());
    await core.idle();
    expect(screen.getByText('No pending settings changes.')).toBeInTheDocument();
  });

  it('a stored change this device cannot apply says so and cannot be retried', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    core.offline = true;
    await page.settings.saveVisualSettings({ blurImagesEnabled: true });
    // A newer version of the app stored a patch this one cannot apply.
    const subject = new TextEncoder().encode(fakeSubject(alice));
    const accountID = Array.from(
      new Uint8Array(await crypto.subtle.digest('SHA-256', subject)),
      (byte) => byte.toString(16).padStart(2, '0')
    ).join('');
    const generation = localStorage.getItem(`velvet.offline.account.production.${accountID}`);
    const storage = new page.idb.IndexedDBOfflineStorage();
    const name = JSON.stringify([
      window.location.origin,
      'production',
      `${accountID}:${generation}`,
    ]);
    const stored = await storage.read(name, 'outbox');
    const document = JSON.parse(new TextDecoder().decode(stored.data!));
    document.entries[0].patch = {
      set: {},
      members: [{ field: 'layout', list: 'panels', move: 'x' }],
    };
    expect(
      await storage.replace(
        name,
        'outbox',
        stored.revision,
        new TextEncoder().encode(JSON.stringify(document)),
        new Map(),
        new Set()
      )
    ).toBe(true);

    render(<page.syncSettings.default />);
    await eventually(() =>
      expect(screen.getByText(/This device can’t apply this stored change/)).toBeInTheDocument()
    );
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
  });
});

describe('every settings request is pinned to its account, and its session is checked first', () => {
  const BOB_SAVED = { thumbnailSize: 'large', contentCategory: 'straight', updatedAt: 1 };

  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    cleanup();
    core.offline = false;
    core.beforeArrive = null;
    core.releaseAll();
    await core.idle();
    vi.restoreAllMocks();
    for (const stop of cleanups) stop();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  const listen = (name: string) => {
    const events: Event[] = [];
    const record = (event: Event) => events.push(event);
    window.addEventListener(name, record);
    cleanups.push(() => window.removeEventListener(name, record));
    return events;
  };
  const later = () => {
    const at = Date.now() + 10 * 60_000;
    vi.spyOn(Date, 'now').mockReturnValue(at);
  };

  it.each([
    ['revisions without a journal', 'sync'],
    ['a provider without revisions', 'v3'],
  ] as const)(
    'preferences saved after another tab signed in another account stay with their account (%s)',
    async (_label, mode) => {
      core.mode = mode;
      await signIn(alice);
      await page.home.resolveUserDataHome();
      core.cookie = bob;
      page.prefs.setUserPreferences({ recommendationMode: 'off' });
      await core.idle();
      expect(core.document(bob.id, 'preferences')).toBeNull();
    }
  );

  it('a session recorded without an issuer is named by its access token, and saves', async () => {
    // Round 9: the gateway names the account from the access token Core verifies, so a
    // session from before issuers were recorded no longer needs to sign in again.
    const carol = { ...fakeUser('carol'), issuer: '', tokenIssuer: 'issuer' };
    core.write(carol.id, SAVED);
    await signIn(carol);
    const reauthenticate = listen('velvet-account-reauthenticate');
    expect((await page.settings.saveVisualSettings({ blurImagesEnabled: true })).outcome).toBe(
      'saved'
    );
    await core.idle();
    expect(core.document(carol.id)?.blurImagesEnabled).toBe(true);
    expect(reauthenticate.length).toBe(0);
  });

  it('a read answered for another account is never written back over this account', async () => {
    core.mode = 'v3';
    core.write(alice.id, SAVED);
    core.write(bob.id, BOB_SAVED);
    await signIn(alice);
    // The save's read arrives while another tab holds Bob's session; the session then
    // returns to Alice before the write.
    core.beforeArrive = (method, path) => {
      if (method === 'GET' && path === '/api/v1/user-settings/visual') {
        core.cookie = bob;
        core.beforeArrive = null;
      }
    };
    const read = core.hold(
      (request) => request.method === 'GET' && request.path === '/api/v1/user-settings/visual'
    );
    const saving = page.settings.saveVisualSettings({ blurImagesEnabled: true });
    await read.arrived;
    read.release(() => {
      core.cookie = alice;
    });
    expect((await saving).outcome).toBe('failed');
    await core.idle();
    expect(core.document(alice.id)).toEqual(SAVED);
  });

  it('a load answered for another account shows nothing', async () => {
    core.mode = 'v3';
    core.write(alice.id, SAVED);
    core.write(bob.id, BOB_SAVED);
    await signIn(alice);
    core.cookie = bob;
    expect(await page.settings.loadVisualSettings()).toBeNull();
    expect(cached(alice)).toBeNull();
  });

  it('a replaced document refused for another account asks the tab to check its session', async () => {
    core.mode = 'v3';
    core.write(alice.id, SAVED);
    core.write(bob.id, BOB_SAVED);
    await signIn(alice);
    const checks = listen('velvet-account-check');
    const aliceRead = core.hold((request) => isVisualRead(request, alice), { snapshot: true });
    const saving = page.settings.saveVisualSettings({ blurImagesEnabled: true });
    await aliceRead.arrived;
    core.cookie = bob;
    aliceRead.release();
    expect((await saving).outcome).toBe('failed');
    expect(core.document(bob.id)).toEqual(BOB_SAVED);
    expect(checks.length).toBeGreaterThan(0);
  });

  it('a journal change refused for another account is an account switch: cleared, and said so', async () => {
    core.write(alice.id, SAVED);
    core.write(bob.id, BOB_SAVED);
    await signIn(alice, { journal: true });
    expect((await page.settings.loadVisualSettings())?.thumbnailSize).toBe('small');
    core.offline = true;
    await page.settings.saveVisualSettings({ blurImagesEnabled: true });
    core.cookie = bob;
    core.offline = false;
    later();
    await page.sync.flushAccountSync();
    expect(page.sync.accountSwitchNotice()).toBe(true);

    // The tab then learns of Bob, and later Alice signs in again: her unsent change is gone,
    // as after a sign-out, and nobody's document took it.
    await signIn(bob, { journal: true });
    await signIn(alice, { journal: true });
    expect(await page.sync.accountSyncEntries()).toEqual([]);
    await page.sync.flushAccountSync();
    expect(core.document(alice.id)).toEqual(SAVED);
    expect(core.document(bob.id)).toEqual(BOB_SAVED);
    page.sync.dismissAccountSwitchNotice();
    expect(page.sync.accountSwitchNotice()).toBe(false);
  });

  it('a discarded change whose value the document only lacks is not counted as saved', async () => {
    // Core's document has no thumbnail size; the change sets the default one.
    core.write(alice.id, { contentCategory: 'gay', updatedAt: 1 });
    await signIn(alice, { journal: true });
    const Sizes = () => {
      const settings = page.provider.useSettings();
      return (
        <>
          <span data-testid="thumbnail">{settings.thumbnailSize}</span>
          <button type="button" onClick={() => settings.setThumbnailSize('medium')}>
            medium
          </button>
        </>
      );
    };
    render(
      <page.provider.SettingsProvider>
        <Sizes />
      </page.provider.SettingsProvider>
    );
    await eventually(() =>
      expect(core.requests.some((request) => isVisualRead(request) && request.status === 200)).toBe(
        true
      )
    );
    await core.idle();
    core.offline = true;
    fireEvent.click(screen.getByRole('button', { name: 'medium' }));
    await eventually(async () => expect((await page.sync.accountSyncEntries()).length).toBe(1));
    await core.idle();
    core.offline = false;
    const [queued] = await page.sync.accountSyncEntries();
    await page.sync.recoverAccountSync(queued.id, 'discard');
    act(() => {
      window.dispatchEvent(new Event('velvet-account-sync'));
    });
    await eventually(() => expect(screen.getByRole('alert')).toBeInTheDocument());
  });
});

describe('an account mismatch is an account switch, and nothing is sent unpinned', () => {
  const BOB_SAVED = { thumbnailSize: 'large', contentCategory: 'straight', updatedAt: 1 };

  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    cleanup();
    core.offline = false;
    core.releaseAll();
    await core.idle();
    vi.restoreAllMocks();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  it('a change made after this tab retired its account is never sent', async () => {
    core.write(bob.id, BOB_SAVED);
    await signIn(alice);
    await page.home.resolveUserDataHome();
    // Core answered 401: this tab retired Alice. Another tab then signs Bob in.
    page.sync.retireOfflineAccount();
    core.cookie = bob;
    page.prefs.setUserPreferences({ recommendationMode: 'off' });
    await core.idle();
    expect(core.document(bob.id, 'preferences')).toBeNull();
    expect(core.requests.some((request) => request.method === 'PUT')).toBe(false);
  });

  it('an account whose subject has surrounding spaces is named exactly', async () => {
    const dana = { ...fakeUser('dana'), sub: 'dana ' };
    core.write(dana.id, SAVED);
    await signIn(dana);
    expect((await page.settings.saveVisualSettings({ blurImagesEnabled: true })).outcome).toBe(
      'saved'
    );
    expect(core.document(dana.id)?.blurImagesEnabled).toBe(true);
  });

  it('a read-back of a patch that only stamps updatedAt does not count as showing it', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice);
    const result = await page.sync.patchAccountSetting(
      'visual',
      { set: { updatedAt: 5 } },
      { account: page.sync.captureAccount(), readBack: true }
    );
    expect(result.acknowledged).toBe(false);
  });

  it('the app says when changes were dropped because another account signed in', async () => {
    core.write(alice.id, SAVED);
    core.write(bob.id, BOB_SAVED);
    await signIn(alice, { journal: true });
    const Sizes = () => {
      const settings = page.provider.useSettings();
      return (
        <button type="button" onClick={() => settings.setThumbnailSize('large')}>
          large
        </button>
      );
    };
    render(
      <page.provider.SettingsProvider>
        <Sizes />
      </page.provider.SettingsProvider>
    );
    await core.idle();
    core.offline = true;
    fireEvent.click(screen.getByRole('button', { name: 'large' }));
    await eventually(async () => expect((await page.sync.accountSyncEntries()).length).toBe(1));
    await core.idle();
    core.cookie = bob;
    core.offline = false;
    vi.spyOn(Date, 'now').mockReturnValue(Date.now() + 10 * 60_000);
    await act(() => page.sync.flushAccountSync());
    await eventually(() =>
      expect(
        screen.getByText(/another account is now signed in in this browser/)
      ).toBeInTheDocument()
    );
    expect(core.document(bob.id)).toEqual(BOB_SAVED);
  });
});

describe('the account a request names is the one Core verifies, and only a confirmed switch clears', () => {
  const BOB_SAVED = { thumbnailSize: 'large', contentCategory: 'straight', updatedAt: 1 };

  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    cleanup();
    core.offline = false;
    core.refuseAccounts = false;
    core.releaseAll();
    await core.idle();
    vi.restoreAllMocks();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  it('a preference save deferred past an account change is never queued for the next account', async () => {
    await signIn(alice);
    await page.home.resolveUserDataHome();
    // Alice's save waits for its session lookup; meanwhile the tab observes Bob, whose
    // journal is admitted, and the lookup then answers for Bob.
    const lookup = core.hold((request) => request.path === '/auth/user');
    page.prefs.setUserPreferences({ recommendationMode: 'off' });
    await lookup.arrived;
    await signIn(bob, { journal: true, resolve: false });
    lookup.release();
    await core.idle();
    expect(core.document(bob.id, 'preferences')).toBeNull();
    expect(await page.sync.accountSyncEntries()).toEqual([]);
  });

  it('a save while the session is being verified fails as an account change, not as a signed-out save', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice);
    const before = Object.keys(localStorage).sort();
    // Core answered 401: the account is retired and the session is being looked up again.
    page.sync.retireOfflineAccount();
    expect((await page.settings.saveVisualSettings({ blurImagesEnabled: true })).outcome).toBe(
      'failed'
    );
    expect(Object.keys(localStorage).sort()).toEqual(before);
    expect(core.document(alice.id)).toEqual(SAVED);
  });

  it('a request names the account Core verifies for the access token, not one derived from the session', async () => {
    // The provider's access tokens carry another issuer spelling than the discovery issuer the
    // session recorded; only the gateway's pin names the account Core sees.
    const erin = { ...fakeUser('erin'), tokenIssuer: 'https://issuer.example/' };
    core.write(erin.id, SAVED);
    await signIn(erin, { journal: true });
    expect((await page.settings.saveVisualSettings({ blurImagesEnabled: true })).outcome).toBe(
      'saved'
    );
    expect(core.document(erin.id)?.blurImagesEnabled).toBe(true);
    expect(core.requests.some((request) => request.accountMatches === false)).toBe(false);
  });

  it('a refusal while the session still names the same account takes its refreshed pin and retries', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice);
    // The session's access token was refreshed with another issuer spelling; this tab still
    // holds the earlier pin.
    core.cookie = { ...alice, tokenIssuer: 'https://issuer.example/' };
    expect((await page.settings.saveVisualSettings({ blurImagesEnabled: true })).outcome).toBe(
      'saved'
    );
    expect(core.document(alice.id)?.blurImagesEnabled).toBe(true);
    expect(page.sync.captureAccount().subject).toBe(fakeSubject(alice));
    expect(page.sync.accountSwitchNotice()).toBe(false);
  });

  it('a refusal Core keeps making for the same account clears nothing', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    expect((await page.settings.loadVisualSettings())?.thumbnailSize).toBe('small');
    core.refuseAccounts = true;
    expect((await page.settings.saveVisualSettings({ blurImagesEnabled: true })).outcome).toBe(
      'queued'
    );
    await core.idle();
    // /auth/user still names Alice with the same pin: the change stays queued for her.
    expect(page.sync.captureAccount().subject).toBe(fakeSubject(alice));
    const entries = await page.sync.accountSyncEntries();
    expect(entries).toHaveLength(1);
    expect(entries[0]?.state).toBe('pending');
    expect(page.sync.accountSwitchNotice()).toBe(false);
    core.refuseAccounts = false;
    vi.spyOn(Date, 'now').mockReturnValue(Date.now() + 10 * 60_000);
    await page.sync.flushAccountSync();
    expect(core.document(alice.id)?.blurImagesEnabled).toBe(true);
  });

  it('a refused read with nothing unsent switches account without saying changes were dropped', async () => {
    core.write(alice.id, SAVED);
    core.write(bob.id, BOB_SAVED);
    await signIn(alice, { journal: true });
    core.cookie = bob;
    // The journal's read of the document is refused, and the session names Bob.
    await expect(page.sync.readAccountSetting('visual')).rejects.toThrow();
    expect(core.requests.some((request) => request.accountMatches === false)).toBe(true);
    expect(page.sync.captureAccount().subject).toBeNull();
    expect(page.sync.accountSwitchNotice()).toBe(false);
  });
});

describe('deferred saves keep their account in every home, and session lookups end', () => {
  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    vi.useRealTimers();
    cleanup();
    core.offline = false;
    core.refuseAccounts = false;
    core.releaseAll();
    await core.idle();
    vi.restoreAllMocks();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  const storedPreferences = () =>
    Object.fromEntries(
      Object.keys(localStorage)
        .filter((key) => key.startsWith('userPreferences'))
        .map((key) => [key, localStorage.getItem(key)])
    );

  it.each(['another account with browser storage', 'signed-out use'])(
    'a preference save deferred past an account change never lands in %s',
    async (next) => {
      await signIn(alice);
      await page.home.resolveUserDataHome();
      // Alice's save waits for its session lookup; meanwhile the tab observes Bob, whose home
      // is this browser (or the tab signs out), and the lookup then answers for that session.
      const lookup = core.hold((request) => request.path === '/auth/user');
      page.prefs.setUserPreferences({ recommendationMode: 'local' });
      await lookup.arrived;
      if (next === 'signed-out use') {
        core.cookie = null;
        auth.current = { isAuthenticated: false, user: null };
        page.sync.observeOfflineAccount(null);
      } else {
        await signIn(bob, { resolve: false });
      }
      page.query.queryClient.setQueryData(page.keys.queryKeys.userDataCapability(), false);
      const before = storedPreferences();
      lookup.release();
      await core.idle();
      expect(storedPreferences()).toEqual(before);
      expect(core.document(bob.id, 'preferences')).toBeNull();
    }
  );

  it('a refusal whose session lookup never answers ends at the deadline and keeps the change', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    expect((await page.settings.loadVisualSettings())?.thumbnailSize).toBe('small');
    core.refuseAccounts = true;
    const lookup = core.hold((request) => request.path === '/auth/user');
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'], shouldAdvanceTime: true });
    const saving = page.settings.saveVisualSettings({ blurImagesEnabled: true });
    await lookup.arrived;
    await vi.advanceTimersByTimeAsync(30_000);
    expect((await saving).outcome).toBe('queued');
    vi.useRealTimers();
    expect(page.sync.captureAccount().subject).toBe(fakeSubject(alice));
    const entries = await page.sync.accountSyncEntries();
    expect(entries).toHaveLength(1);
    expect(entries[0]?.state).toBe('pending');
  });

  it('a change Core keeps refusing for this same account says the account could not be confirmed', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    expect((await page.settings.loadVisualSettings())?.thumbnailSize).toBe('small');
    core.refuseAccounts = true;
    expect((await page.settings.saveVisualSettings({ blurImagesEnabled: true })).outcome).toBe(
      'queued'
    );
    await core.idle();
    render(<page.syncSettings.default />);
    expect(
      await screen.findByText(/This account could not be confirmed with the server/)
    ).toBeInTheDocument();
    expect(screen.queryByText('Waiting to sync.')).not.toBeInTheDocument();
    // Once the account is confirmed and the change is sent, the row is gone.
    core.refuseAccounts = false;
    vi.spyOn(Date, 'now').mockReturnValue(Date.now() + 10 * 60_000);
    await act(() => page.sync.flushAccountSync());
    expect(core.document(alice.id)?.blurImagesEnabled).toBe(true);
  });
});

describe('preferences belong to one account, and sign-out holds through expiry', () => {
  const BOB_SAVED = { thumbnailSize: 'large', contentCategory: 'straight', updatedAt: 1 };
  const ALICE_PREFERENCES = {
    recommendationMode: 'local',
    dataRetention: 'persistent',
    analyticsOptIn: true,
    createdAt: 1,
    updatedAt: 1,
  };

  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    cleanup();
    core.offline = false;
    core.refuseAccounts = false;
    core.releaseAll();
    await core.idle();
    vi.restoreAllMocks();
    for (const stop of cleanups) stop();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  it.each(['Core', 'this browser'])(
    'a preference change made as soon as another account is observed carries nothing of the previous one (%s)',
    async (home) => {
      core.write(alice.id, ALICE_PREFERENCES, 'preferences');
      await signIn(alice);
      await page.home.resolveUserDataHome();
      await page.prefs.loadPreferencesFromCore();
      expect(page.prefs.getUserPreferences().analyticsOptIn).toBe(true);
      // Bob is observed before his bucket is resolved here.
      await signIn(bob, { resolve: false });
      if (home === 'this browser')
        page.query.queryClient.setQueryData(page.keys.queryKeys.userDataCapability(), false);
      page.prefs.setUserPreferences({ recommendationMode: 'off' });
      const bobBucket = page.buckets.accountStorageKey(
        'userPreferences',
        await page.buckets.subjectDigest(fakeSubject(bob))
      );
      const stored = () =>
        home === 'Core'
          ? core.document(bob.id, 'preferences')
          : JSON.parse(localStorage.getItem(bobBucket) ?? 'null');
      await eventually(() => expect(stored()?.recommendationMode).toBe('off'));
      expect(stored()?.analyticsOptIn).not.toBe(true);
      expect(stored()?.dataRetention).not.toBe('persistent');
    }
  );

  it('a preference load that completes after the account changed is published for no account', async () => {
    core.write(alice.id, ALICE_PREFERENCES, 'preferences');
    await signIn(alice);
    await page.home.resolveUserDataHome();
    const read = core.hold(
      (request) => request.method === 'GET' && request.path === '/api/v1/user-settings/preferences'
    );
    const loading = page.prefs.loadPreferencesFromCore();
    await read.arrived;
    // Core answers; before this tab handles the answer, another tab signs Alice out.
    read.release(() => {
      core.cookie = null;
      page.buckets.forgetAccountDigest();
      page.sync.observeOfflineAccount(null);
    });
    await loading;
    await core.idle();
    expect(sessionStorage.getItem('userPreferencesCache')).toBeNull();
    // A signed-out change starts from signed-out preferences, not Alice's.
    page.prefs.setUserPreferences({ analyticsOptIn: false });
    expect(JSON.parse(localStorage.getItem('userPreferences') ?? '{}').dataRetention).not.toBe(
      'persistent'
    );
  });

  it('a session the gateway ended is signed out: its cached account is not observed again and nothing is saved for it', async () => {
    await signIn(alice, { journal: true });
    await page.home.resolveUserDataHome();
    const { installSessionExpiryFetchGuard, expireSession } =
      await import('../../platform/auth/sessionExpiry');
    // The guard's own sign-out, kept so the test can wait for it to end. On the way it imports
    // modules, which the page's pending work does not count: left running, one of those imports
    // resolved after a later test's vi.resetModules, in that test's registry, and told that
    // test's page the account had changed (its settings load then answered nothing).
    let signedOut: Promise<void> | undefined;
    cleanups.push(
      installSessionExpiryFetchGuard({
        logout: () => {
          signedOut = expireSession();
        },
      })
    );
    core.expireSession = true;
    await page.buckets.resolveAccountDigest().catch(() => undefined);
    // The session provider's epoch effect sees the session it still caches.
    page.sync.observeOfflineAccount(fakeSubject(alice), fakeAccountPin(alice));
    expect(page.sync.captureAccount().subject).toBeNull();
    page.prefs.setUserPreferences({ recommendationMode: 'off' });
    await core.idle();
    expect(signedOut).toBeDefined();
    await signedOut;
    expect(core.document(alice.id, 'preferences')).toBeNull();
    // Only a signed-out answer ends the sign-out.
    page.sync.observeOfflineAccount(null);
    expect(page.sync.captureAccount().settled).toBe(true);
  });

  it('a refusal check for an account that then retired does not hold back the next account', async () => {
    core.write(alice.id, SAVED);
    core.write(bob.id, BOB_SAVED);
    await signIn(alice);
    core.refuseAccounts = true;
    // The session lookup that checks Core's refusal (after it), not the save's home lookup.
    const check = core.hold(
      (request) =>
        request.path === '/auth/user' &&
        core.requests.some((earlier) => earlier.accountMatches === false)
    );
    const alices = page.settings.saveVisualSettings({ blurImagesEnabled: true });
    await check.arrived;
    core.refuseAccounts = false;
    await signIn(bob);
    const bobs = page.settings.saveVisualSettings({ thumbnailSize: 'small' });
    expect((await bobs).outcome).toBe('saved');
    expect((await alices).outcome).toBe('failed');
    expect(core.document(bob.id)?.thumbnailSize).toBe('small');
    expect(core.document(alice.id)).toEqual(SAVED);
  });

  it('the panel’s notice and its row agree when the account could not be confirmed', async () => {
    core.write(alice.id, SAVED);
    await signIn(alice, { journal: true });
    expect((await page.settings.loadVisualSettings())?.thumbnailSize).toBe('small');
    core.refuseAccounts = true;
    expect((await page.settings.saveVisualSettings({ blurImagesEnabled: true })).outcome).toBe(
      'queued'
    );
    await core.idle();
    render(<page.syncSettings.default />);
    await eventually(() =>
      expect(
        screen.getAllByText(/This account could not be confirmed with the server/)
      ).toHaveLength(2)
    );
    expect(screen.queryByText(/is waiting to sync/)).not.toBeInTheDocument();
  });

  it('starting a sign-out again changes nothing, and names the account once it is known', async () => {
    await signIn(alice);
    // The session is being verified: this tab knows no account when the sign-out starts.
    page.sync.retireOfflineAccount();
    expect(page.sync.beginOfflineLogout(null)).toBe(true);
    const epoch = page.sync.accountEpoch();
    expect(page.sync.beginOfflineLogout(fakeSubject(alice))).toBe(false);
    expect(page.sync.accountEpoch()).toBe(epoch);
    page.sync.observeOfflineAccount(fakeSubject(alice), fakeAccountPin(alice));
    expect(page.sync.captureAccount().subject).toBeNull();
  });
});

describe('preferences are acted on only once known, and their writes keep order', () => {
  const BOB_SAVED = { thumbnailSize: 'large', contentCategory: 'straight', updatedAt: 1 };
  const LOCAL = { recommendationMode: 'local', createdAt: 1, updatedAt: 1 };

  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    cleanup();
    core.offline = false;
    core.releaseAll();
    await core.idle();
    vi.restoreAllMocks();
    for (const stop of cleanups) stop();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  const Mode = () => {
    const settings = page.provider.useSettings();
    return <span data-testid="mode">{settings.recommendationMode}</span>;
  };
  const renderProvider = () =>
    render(
      <page.provider.SettingsProvider>
        <Mode />
      </page.provider.SettingsProvider>
    );
  // Every session mode this tab stores, in order.
  const sessionModes = () => {
    const modes: string[] = [];
    const setItem = Storage.prototype.setItem;
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (
      this: Storage,
      key: string,
      value: string
    ) {
      if (key === 'sessionMode') modes.push(value);
      return setItem.call(this, key, value);
    });
    return modes;
  };

  it('signed-out preferences are shown once the tab knows it is signed out, and nothing is cleared before', async () => {
    localStorage.setItem('userPreferences', JSON.stringify(LOCAL));
    const history = await import('../../modules/user-data/viewingHistory');
    page.sync.observeOfflineAccount(null);
    history.recordSceneView({ sceneId: 'scene-1', positionSeconds: 30 });
    expect(history.readViewingHistory()).toHaveLength(1);
    page.sync.retireOfflineAccount();
    const modes = sessionModes();
    renderProvider();
    // The session answers signed-out.
    act(() => page.sync.observeOfflineAccount(null));
    await eventually(() => expect(screen.getByTestId('mode').textContent).toBe('local'));
    const { getSessionMode } = await import('../../modules/user-data/sessionMode');
    expect(getSessionMode()).toBe('local');
    expect(modes).not.toContain('ghost');
    expect(history.readViewingHistory()).toHaveLength(1);
  });

  it('a signed-in account whose home is this browser shows its own preferences once loaded', async () => {
    const modes = sessionModes();
    renderProvider();
    await act(() => signIn(alice));
    const bucket = page.buckets.accountStorageKey('userPreferences', digests[alice.id]);
    localStorage.setItem(bucket, JSON.stringify(LOCAL));
    page.query.queryClient.setQueryData(page.keys.queryKeys.userDataCapability(), false);
    // As the session provider does at sign-in.
    await act(() => page.prefs.loadPreferencesFromCore());
    await eventually(() => expect(screen.getByTestId('mode').textContent).toBe('local'));
    expect(modes).not.toContain('ghost');
  });

  it('a signed-in account whose home is Core shows Core’s preferences, with no signed-out value acted on first', async () => {
    core.write(alice.id, LOCAL, 'preferences');
    const modes = sessionModes();
    renderProvider();
    await act(() => signIn(alice));
    await act(() => page.prefs.loadPreferencesFromCore());
    await eventually(() => expect(screen.getByTestId('mode').textContent).toBe('local'));
    expect(modes).not.toContain('ghost');
  });

  it('once this browser is the account’s home, a Core copy cached earlier no longer speaks for it', async () => {
    core.write(alice.id, LOCAL, 'preferences');
    await signIn(alice);
    await page.prefs.loadPreferencesFromCore();
    expect(page.prefs.getUserPreferences().recommendationMode).toBe('local');
    // The server stops holding user data for this account: this browser is its home now.
    page.query.queryClient.setQueryData(page.keys.queryKeys.userDataCapability(), false);
    await page.home.resolveUserDataHome();
    page.prefs.setUserPreferences({ recommendationMode: 'off' });
    await core.idle();
    expect(page.prefs.getUserPreferences().recommendationMode).toBe('off');
  });

  it('preferences this browser cannot read are not known, and reading them never throws', async () => {
    page.sync.observeOfflineAccount(null);
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new DOMException('Storage is disabled.', 'SecurityError');
    });
    expect(() => page.prefs.getUserPreferences()).not.toThrow();
    expect(page.prefs.getUserPreferences().recommendationMode).toBe('off');
    expect(page.prefs.readUserPreferences()).toBeNull();
  });

  it('an earlier preference save that lands late never replaces a later one', async () => {
    core.mode = 'v3';
    core.write(alice.id, LOCAL, 'preferences');
    await signIn(alice);
    await page.home.resolveUserDataHome();
    const first = core.hold(
      (request) => request.method === 'PUT' && request.path === '/api/v1/user-settings/preferences'
    );
    page.prefs.setUserPreferences({ recommendationMode: 'account' });
    await first.arrived;
    page.prefs.setUserPreferences({ recommendationMode: 'off' });
    await core.idle();
    first.release();
    await core.idle();
    await eventually(() =>
      expect(core.document(alice.id, 'preferences')?.recommendationMode).toBe('off')
    );
  });

  it('a load that began before a save never replaces what the save published', async () => {
    core.write(alice.id, LOCAL, 'preferences');
    await signIn(alice);
    await page.home.resolveUserDataHome();
    // The load's read answers what Core held when it arrived, before the save.
    const read = core.hold(
      (request) => request.method === 'GET' && request.path === '/api/v1/user-settings/preferences',
      { snapshot: true }
    );
    const loading = page.prefs.loadPreferencesFromCore();
    await read.arrived;
    page.prefs.setUserPreferences({ recommendationMode: 'off' });
    await core.idle();
    read.release();
    await loading;
    await core.idle();
    expect(page.prefs.getUserPreferences().recommendationMode).toBe('off');
  });

  it('a home lookup for an account that then retired does not hold back the next account', async () => {
    core.write(alice.id, SAVED);
    core.write(bob.id, BOB_SAVED);
    await signIn(alice);
    const lookup = core.hold((request) => request.path === '/auth/user');
    const alices = page.settings.saveVisualSettings({ blurImagesEnabled: true });
    await lookup.arrived;
    await signIn(bob);
    const bobs = page.settings.saveVisualSettings({ thumbnailSize: 'small' });
    expect((await bobs).outcome).toBe('saved');
    expect((await alices).outcome).toBe('failed');
    expect(core.document(alice.id)).toEqual(SAVED);
  });

  it('a session answer for another tab’s sign-in never becomes this tab’s bucket', async () => {
    await signIn(alice);
    core.cookie = bob;
    await page.home.resolveUserDataHome().catch(() => undefined);
    expect(page.buckets.lastAccountDigest()).toBe(digests[alice.id]);
  });

  it('a sign-out is submitted once per page, even after a signed-out answer ended its hold', async () => {
    await signIn(alice);
    expect(page.sync.beginOfflineLogout(fakeSubject(alice))).toBe(true);
    page.sync.observeOfflineAccount(null);
    // A late expiry marker after the signed-out answer.
    expect(page.sync.beginOfflineLogout(null)).toBe(false);
  });
});

describe('preferences known from a completed read, and acted on only for their account', () => {
  const LOCAL = { recommendationMode: 'local', createdAt: 1, updatedAt: 1 };
  const OFF = { recommendationMode: 'off', createdAt: 1, updatedAt: 1 };

  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    cleanup();
    core.offline = false;
    core.releaseAll();
    await core.idle();
    vi.restoreAllMocks();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  const Mode = () => {
    const settings = page.provider.useSettings();
    return <span data-testid="mode">{settings.recommendationMode}</span>;
  };
  const tree = () => (
    <page.provider.SettingsProvider>
      <Mode />
    </page.provider.SettingsProvider>
  );
  // The session user as the session provider gives it: with its OIDC profile.
  const signInWithProfile = async (user: FakeUser, options: { journal?: boolean } = {}) => {
    await signIn(user, options);
    auth.current = {
      isAuthenticated: true,
      user: { ...(auth.current.user as object), profile: { sub: user.sub } },
    };
  };
  const signOut = () => {
    core.cookie = null;
    auth.current = { isAuthenticated: false, user: null };
    page.sync.observeOfflineAccount(null);
  };
  const settle = () => act(() => settled());

  it('an account with no preferences document holds the defaults once Core answered', async () => {
    localStorage.setItem('userPreferences', JSON.stringify(LOCAL));
    render(tree());
    await act(() => signIn(alice));
    await act(() => page.prefs.loadPreferencesFromCore());
    expect(page.prefs.readUserPreferences()?.recommendationMode).toBe('off');
    await eventually(() => expect(screen.getByTestId('mode').textContent).toBe('off'));
    const { getSessionMode } = await import('../../modules/user-data/sessionMode');
    expect(getSessionMode()).toBe('ghost');
    expect(JSON.parse(localStorage.getItem('userPreferences')!)).toEqual(LOCAL);
  });

  it('a malformed browser document is not known preferences: nothing is cleared from it', async () => {
    localStorage.setItem('userPreferences', '{"recommendationMode": "local", ');
    const history = await import('../../modules/user-data/viewingHistory');
    page.sync.observeOfflineAccount(null);
    history.recordSceneView({ sceneId: 'scene-1', positionSeconds: 30 });
    page.sync.retireOfflineAccount();
    render(tree());
    act(() => page.sync.observeOfflineAccount(null));
    await settle();
    expect(page.prefs.readUserPreferences()).toBeNull();
    expect(history.readViewingHistory()).toHaveLength(1);
  });

  it.each(['off', 'missing'])(
    'signing in from signed-out use in local leaves the account’s document as it is (%s)',
    async (stored) => {
      if (stored === 'off') core.write(bob.id, OFF, 'preferences');
      localStorage.setItem('userPreferences', JSON.stringify(LOCAL));
      act(() => page.sync.observeOfflineAccount(null));
      const view = render(tree());
      await eventually(() => expect(screen.getByTestId('mode').textContent).toBe('local'));
      await act(() => signInWithProfile(bob));
      view.rerender(tree());
      await act(() => page.prefs.loadPreferencesFromCore());
      await settle();
      await core.idle();
      expect(core.document(bob.id, 'preferences')).toEqual(stored === 'off' ? OFF : null);
    }
  );

  it('signing out after account mode leaves signed-out preferences as they are', async () => {
    core.write(
      alice.id,
      { recommendationMode: 'account', createdAt: 1, updatedAt: 1 },
      'preferences'
    );
    localStorage.setItem('userPreferences', JSON.stringify(OFF));
    await signInWithProfile(alice);
    const view = render(tree());
    await act(() => page.prefs.loadPreferencesFromCore());
    await eventually(() => expect(screen.getByTestId('mode').textContent).toBe('account'));
    act(() => signOut());
    view.rerender(tree());
    await settle();
    await core.idle();
    expect(JSON.parse(localStorage.getItem('userPreferences')!)).toEqual(OFF);
  });

  it('another account known off clears only its own history, not the bucket still resolved last', async () => {
    const history = await import('../../modules/user-data/viewingHistory');
    await signIn(alice);
    // Alice keeps history in this browser. Her preferences have not been loaded.
    page.query.queryClient.setQueryData(page.keys.queryKeys.userDataCapability(), false);
    history.recordSceneView({ sceneId: 'scene-1', positionSeconds: 30 });
    const aliceHistoryKey = page.buckets.accountStorageKey(
      'stash.userData.viewingHistory.v1',
      digests[alice.id]
    );
    await eventually(() => expect(localStorage.getItem(aliceHistoryKey)).toContain('scene-1'));
    const aliceHistory = localStorage.getItem(aliceHistoryKey);
    // Session lookups wait, so Alice's bucket stays the one resolved last while Bob's journal
    // answers.
    for (let held = 0; held < 10; held++) core.hold((request) => request.path === '/auth/user');
    render(tree());
    core.write(bob.id, OFF, 'preferences');
    // Bob is observed, with his journal; Alice's bucket is still the one resolved last.
    await act(() => signIn(bob, { journal: true, resolve: false }));
    await act(() => page.prefs.loadPreferencesFromCore());
    await settle();
    expect(page.buckets.lastAccountDigest()).toBe(digests[alice.id]);
    expect(localStorage.getItem(aliceHistoryKey)).toBe(aliceHistory);
  });

  it('a load made after a save never publishes a document older than the save', async () => {
    core.mode = 'v3';
    core.write(alice.id, LOCAL, 'preferences');
    await signIn(alice);
    await page.home.resolveUserDataHome();
    const put = core.hold(
      (request) => request.method === 'PUT' && request.path === '/api/v1/user-settings/preferences'
    );
    page.prefs.setUserPreferences({ recommendationMode: 'off' });
    await put.arrived;
    const loading = page.prefs.loadPreferencesFromCore();
    await core.idle();
    put.release();
    await loading;
    await core.idle();
    expect(page.prefs.getUserPreferences().recommendationMode).toBe('off');
  });

  it('a sign-in after known signed-out use shows the new account’s preferences', async () => {
    await signIn(alice);
    page.query.queryClient.setQueryData(page.keys.queryKeys.userDataCapability(), false);
    await page.home.resolveUserDataHome();
    localStorage.setItem(
      page.buckets.accountStorageKey('userPreferences', digests[alice.id]),
      JSON.stringify(LOCAL)
    );
    localStorage.setItem('userPreferences', JSON.stringify(OFF));
    act(() => page.sync.observeOfflineAccount(null));
    render(tree());
    await eventually(() => expect(screen.getByTestId('mode').textContent).toBe('off'));
    // Signed-out use was known; signing in is still a change of account the signal announces.
    const before = page.sync.accountState();
    act(() => page.sync.observeOfflineAccount(fakeSubject(alice), fakeAccountPin(alice)));
    expect(page.sync.accountState()).toBeGreaterThan(before);
    await eventually(() => expect(screen.getByTestId('mode').textContent).toBe('local'));
  });
});

describe('a known local mode upgrades on sign-in, and odd documents stay unknown', () => {
  const LOCAL = { recommendationMode: 'local', createdAt: 1, updatedAt: 1 };

  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    cleanup();
    core.offline = false;
    core.releaseAll();
    await core.idle();
    vi.restoreAllMocks();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  const Mode = () => {
    const settings = page.provider.useSettings();
    return <span data-testid="mode">{settings.recommendationMode}</span>;
  };
  const tree = () => (
    <page.provider.SettingsProvider>
      <Mode />
    </page.provider.SettingsProvider>
  );
  // The session user as the session provider gives it: with its OIDC profile.
  const signInWithProfile = async (user: FakeUser) => {
    await signIn(user);
    auth.current = {
      isAuthenticated: true,
      user: { ...(auth.current.user as object), profile: { sub: user.sub } },
    };
  };
  const settle = () => act(() => settled());

  it('signing in from signed-out local to an account whose document is local upgrades it to account', async () => {
    core.write(bob.id, LOCAL, 'preferences');
    localStorage.setItem('userPreferences', JSON.stringify(LOCAL));
    act(() => page.sync.observeOfflineAccount(null));
    const view = render(tree());
    await eventually(() => expect(screen.getByTestId('mode').textContent).toBe('local'));
    await act(() => signInWithProfile(bob));
    view.rerender(tree());
    await act(() => page.prefs.loadPreferencesFromCore());
    await eventually(() => expect(screen.getByTestId('mode').textContent).toBe('account'));
    await core.idle();
    await eventually(() =>
      expect(core.document(bob.id, 'preferences')?.recommendationMode).toBe('account')
    );
  });

  it('switching in the page onto an account whose document is local upgrades it to account', async () => {
    core.write(alice.id, LOCAL, 'preferences');
    core.write(bob.id, LOCAL, 'preferences');
    // Alice's session carries no OIDC profile, so she is shown in local and not upgraded.
    await signIn(alice);
    const view = render(tree());
    await act(() => page.prefs.loadPreferencesFromCore());
    await eventually(() => expect(screen.getByTestId('mode').textContent).toBe('local'));
    await act(() => signInWithProfile(bob));
    view.rerender(tree());
    await act(() => page.prefs.loadPreferencesFromCore());
    await eventually(() =>
      expect(core.document(bob.id, 'preferences')?.recommendationMode).toBe('account')
    );
    expect(core.document(alice.id, 'preferences')).toEqual(LOCAL);
  });

  it('a stored empty preferences string is not known preferences: nothing is cleared from it', async () => {
    localStorage.setItem('userPreferences', '');
    const history = await import('../../modules/user-data/viewingHistory');
    page.sync.observeOfflineAccount(null);
    history.recordSceneView({ sceneId: 'scene-1', positionSeconds: 30 });
    page.sync.retireOfflineAccount();
    render(tree());
    act(() => page.sync.observeOfflineAccount(null));
    await settle();
    expect(page.prefs.readUserPreferences()).toBeNull();
    expect(history.readViewingHistory()).toHaveLength(1);
  });

  it('a Core preferences value that is not an object is not known preferences', async () => {
    core.write(alice.id, 'off' as unknown as Record<string, unknown>, 'preferences');
    await signIn(alice);
    await page.prefs.loadPreferencesFromCore();
    expect(page.prefs.readUserPreferences()).toBeNull();
  });
});

describe('switching personalization off keeps viewing history', () => {
  const LOCAL = { recommendationMode: 'local', createdAt: 1, updatedAt: 1 };
  const OFF = { recommendationMode: 'off', createdAt: 1, updatedAt: 1 };

  beforeEach(async () => {
    vi.resetModules();
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal('indexedDB', new IDBFactory());
    core = createFakeCore();
    vi.stubGlobal('fetch', core.fetch);
    auth.current = { isAuthenticated: false, user: null };
    digests = {};
    cleanups = [];
    page = await loadPage();
    pages = [page];
  });

  afterEach(async () => {
    cleanup();
    core.offline = false;
    core.releaseAll();
    await core.idle();
    vi.restoreAllMocks();
    for (const stop of cleanups) stop();
    for (const tab of pages) {
      tab.sync.retireOfflineAccount();
      await tab.sync.finishOfflineAccountRetirement().catch(() => undefined);
      tab.query.queryClient.clear();
    }
    await core.idle();
    vi.unstubAllGlobals();
  });

  const Controls = () => {
    const settings = page.provider.useSettings();
    return (
      <>
        <span data-testid="mode">{settings.recommendationMode}</span>
        <button type="button" onClick={() => void settings.setRecommendationMode('off')}>
          off
        </button>
        <button type="button" onClick={() => void settings.clearUserData()}>
          clear
        </button>
      </>
    );
  };
  const tree = () => (
    <page.provider.SettingsProvider>
      <Controls />
    </page.provider.SettingsProvider>
  );
  const settle = () => act(async () => new Promise((resolve) => setTimeout(resolve, 30)));

  it('turning personalization off stops recording but keeps the history', async () => {
    localStorage.setItem('userPreferences', JSON.stringify(LOCAL));
    const history = await import('../../modules/user-data/viewingHistory');
    page.sync.observeOfflineAccount(null);
    history.recordSceneView({ sceneId: 'scene-1', positionSeconds: 30 });
    page.sync.retireOfflineAccount();
    render(tree());
    act(() => page.sync.observeOfflineAccount(null));
    await vi.waitFor(() => expect(screen.getByTestId('mode').textContent).toBe('local'));
    fireEvent.click(screen.getByText('off'));
    await vi.waitFor(() => expect(screen.getByTestId('mode').textContent).toBe('off'));
    await settle();
    const { getSessionMode } = await import('../../modules/user-data/sessionMode');
    expect(getSessionMode()).toBe('ghost');
    // Hidden from views while off, but still stored.
    expect(history.readViewingHistory()).toHaveLength(0);
    expect(history.exportViewingHistory().map((entry) => entry.id)).toEqual(['scene-1']);
  });

  it('preferences known to be off keep the history this browser holds', async () => {
    localStorage.setItem('userPreferences', JSON.stringify(OFF));
    const history = await import('../../modules/user-data/viewingHistory');
    page.sync.observeOfflineAccount(null);
    history.recordSceneView({ sceneId: 'scene-1', positionSeconds: 30 });
    page.sync.retireOfflineAccount();
    render(tree());
    act(() => page.sync.observeOfflineAccount(null));
    await vi.waitFor(() => expect(screen.getByTestId('mode').textContent).toBe('off'));
    await settle();
    expect(history.exportViewingHistory().map((entry) => entry.id)).toEqual(['scene-1']);
  });

  it('clearing all user data still deletes the history', async () => {
    localStorage.setItem('userPreferences', JSON.stringify(LOCAL));
    const history = await import('../../modules/user-data/viewingHistory');
    page.sync.observeOfflineAccount(null);
    history.recordSceneView({ sceneId: 'scene-1', positionSeconds: 30 });
    page.sync.retireOfflineAccount();
    render(tree());
    act(() => page.sync.observeOfflineAccount(null));
    await vi.waitFor(() => expect(screen.getByTestId('mode').textContent).toBe('local'));
    fireEvent.click(screen.getByText('clear'));
    await vi.waitFor(() => expect(screen.getByTestId('mode').textContent).toBe('off'));
    await settle();
    expect(history.exportViewingHistory()).toHaveLength(0);
  });
});
