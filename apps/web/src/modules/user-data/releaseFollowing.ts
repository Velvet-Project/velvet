import { captureAccount } from './accountState';
import { inUserDataHome, type UserDataHome } from './userDataHome';
import { accountStorageKey, ensureBucketCurrent, type AccountBucket } from './accountBuckets';
import {
  readCoreReleaseFollowing,
  writeCoreReleaseFollowing,
  readJavdbPerformerReleases,
  type ReleaseFollowing,
  type ReleaseFollow,
  type ReleaseFollowingRequest,
  type ReleaseInboxItem,
} from '../../platform/velvet/releaseFollowingSdk';
import { randomUUID } from '../../utils/randomUUID';

const STORAGE_KEY = 'velvet.userData.releaseFollowing.v1';
const pageId = /^[A-Za-z0-9]{1,64}$/;
export type FollowingSnapshot = ReleaseFollowing & { home: UserDataHome };
type BrowserFollow = ReleaseFollow & { lease?: string; initialized?: boolean };
type BrowserDocument = {
  follows: BrowserFollow[];
  items: ReleaseInboxItem[];
  choices: Record<string, 'wanted' | 'ignored'>;
};
const empty = (): BrowserDocument => ({ follows: [], items: [], choices: {} });
export const javdbActorId = (raw: string): string | null => {
  const value = raw.trim();
  if (pageId.test(value)) return value;
  try {
    const u = new URL(value);
    const match = /^\/actors\/([A-Za-z0-9]{1,64})\/?$/.exec(u.pathname);
    return u.protocol === 'https:' &&
      u.host === 'javdb.com' &&
      !u.username &&
      !u.password &&
      !u.hash &&
      (!u.search || u.search === '?locale=en')
      ? (match?.[1] ?? null)
      : null;
  } catch {
    return null;
  }
};
const readBrowser = (key: string): BrowserDocument => {
  const raw = localStorage.getItem(key);
  if (!raw) return empty();
  if (raw.length > 1024 * 1024)
    throw new Error('Release data is too large. Export or clear it in New releases.');
  const value: unknown = JSON.parse(raw);
  if (
    !value ||
    typeof value !== 'object' ||
    !('follows' in value) ||
    !Array.isArray(value.follows) ||
    !('items' in value) ||
    !Array.isArray(value.items) ||
    value.follows.length > 100 ||
    value.items.length > 500
  )
    throw new Error('Release data could not be read.');
  const document = value as BrowserDocument;
  document.choices ??= {};
  return document;
};
const writeBrowser = (document: BrowserDocument, key: string) => {
  const raw = JSON.stringify(document);
  if (raw.length > 1024 * 1024) throw new Error('Release data capacity reached.');
  localStorage.setItem(key, raw);
  window.dispatchEvent(new Event('releaseFollowingUpdated'));
};
export const readReleaseFollowing = (
  token?: ReturnType<typeof captureAccount>
): Promise<FollowingSnapshot> =>
  inUserDataHome<FollowingSnapshot>(
    async () => ({ ...(await readCoreReleaseFollowing()), home: 'core' }),
    ({ account }) => ({ ...readBrowser(accountStorageKey(STORAGE_KEY, account)), home: 'browser' }),
    { fresh: true, collection: 'release_following', account: token }
  );
export const updateReleaseFollowing = (
  command: ReleaseFollowingRequest,
  name = ''
): Promise<void> => {
  const token = captureAccount();
  return inUserDataHome(
    async () => {
      await writeCoreReleaseFollowing(command, token);
    },
    ({ account }) => {
      const key = accountStorageKey(STORAGE_KEY, account);
      const d = readBrowser(key);
      if (command.operation === 'erase') {
        localStorage.removeItem(key);
        window.dispatchEvent(new Event('releaseFollowingUpdated'));
        return;
      }
      if (command.operation === 'follow') {
        const f = command.follow;
        if (!f || !pageId.test(f.sourceActorId) || !f.performerId || !f.libraryId)
          throw new Error('Choose a performer and an explicit JavDB actor ID.');
        const old = d.follows.find((v) => v.id === f.performerId);
        if (old?.sourceActorId === f.sourceActorId) return;
        if (!old && d.follows.length >= 100)
          throw new Error('You can follow up to 100 performers.');
        const now = new Date().toISOString();
        d.follows = d.follows.filter((v) => v.id !== f.performerId);
        d.follows.push({
          ...f,
          id: f.performerId,
          name: name.slice(0, 200),
          createdAt: now,
          nextCheckAt: now,
          status: 'queued',
        });
      } else if (command.operation === 'unfollow')
        d.follows = d.follows.filter((v) => v.id !== command.followId);
      else if (
        command.operation === 'state' &&
        command.externalId &&
        command.state &&
        pageId.test(command.externalId)
      ) {
        if (!(command.externalId in d.choices) && Object.keys(d.choices).length >= 2000)
          throw new Error('Release choice capacity reached.');
        d.items = d.items.map((item) =>
          item.externalId === command.externalId ? { ...item, state: command.state! } : item
        );
        if (command.state === 'new') delete d.choices[command.externalId];
        else d.choices[command.externalId] = command.state;
      } else throw new Error('The release following request is invalid.');
      writeBrowser(d, key);
    },
    { fresh: true, collection: 'release_following', account: token }
  );
};
/** Removes one account's browser copy of release following: the bucket it names, while that
 * account is still the current one (AccountChangedError otherwise, removing nothing). */
export const clearBrowserReleaseFollowing = (bucket: AccountBucket): void => {
  ensureBucketCurrent(bucket);
  localStorage.removeItem(accountStorageKey(STORAGE_KEY, bucket.digest));
  window.dispatchEvent(new Event('releaseFollowingUpdated'));
};
// Browser reads already include choices from the same captured account document.
export const exportReleaseFollowing = readReleaseFollowing;
let checking = false;
// Only a visible/open browser checks browser-owned follows. No service worker or server copy.
const performBrowserReleaseCheck = async (): Promise<void> => {
  if (checking || document.visibilityState === 'hidden') return;
  checking = true;
  try {
    await inUserDataHome(
      async () => undefined,
      async ({ account, isCurrent }) => {
        if (document.visibilityState === 'hidden') return;
        const key = accountStorageKey(STORAGE_KEY, account);
        const d = readBrowser(key);
        const f = d.follows.find((follow) => Date.parse(follow.nextCheckAt) <= Date.now());
        if (!f) return;
        const sourceActorId = javdbActorId(f.sourceActorId);
        if (!sourceActorId) return;
        const lease = randomUUID();
        f.lease = lease;
        f.nextCheckAt = new Date(Date.now() + 10 * 60_000).toISOString();
        writeBrowser(d, key);
        let result;
        try {
          result = await readJavdbPerformerReleases(sourceActorId);
        } catch {
          result = {
            outcome: 'failed' as const,
            items: [],
            failure: { code: 'plugin_unavailable', retryAfterSeconds: 3600 },
          };
        }
        if (!(await isCurrent())) return;
        const current = readBrowser(key);
        const follow = current.follows.find(
          (v) => v.id === f.id && v.sourceActorId === sourceActorId && v.lease === lease
        );
        if (!follow) return;
        delete follow.lease;
        follow.lastCheckedAt = new Date().toISOString();
        const delay = Math.max(21600, Math.min(31536000, result.failure?.retryAfterSeconds ?? 0));
        follow.nextCheckAt = new Date(Date.now() + delay * 1000).toISOString();
        follow.status = result.outcome === 'ok' ? 'ok' : (result.failure?.code ?? 'unavailable');
        if (result.outcome === 'ok') {
          const limit = follow.initialized ? 50 : 20;
          follow.initialized = true;
          for (const entry of result.items.slice(0, limit)) {
            if (!pageId.test(entry.externalId)) continue;
            const old = current.items.find((v) => v.externalId === entry.externalId);
            if (old) {
              old.sceneId = entry.sceneId;
              if (!old.followIds.includes(f.id)) old.followIds.push(f.id);
            } else
              current.items.push({
                ...entry,
                followIds: [f.id],
                state: current.choices[entry.externalId] ?? 'new',
                discoveredAt: new Date().toISOString(),
              });
          }
          current.items.sort(
            (a, b) =>
              Number(b.state === 'wanted') - Number(a.state === 'wanted') ||
              Date.parse(b.discoveredAt) - Date.parse(a.discoveredAt)
          );
          current.items = current.items.slice(0, 500);
        }
        writeBrowser(current, key);
      },
      { fresh: true, activeOnly: true }
    );
  } finally {
    checking = false;
  }
};

export const checkBrowserReleaseFollowing = async (): Promise<void> => {
  if (navigator.locks) {
    await navigator.locks.request(
      'velvet-release-following-check',
      { ifAvailable: true },
      async (lock) => {
        if (lock) await performBrowserReleaseCheck();
      }
    );
  } else await performBrowserReleaseCheck();
};
