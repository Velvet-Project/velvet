import type { PlaybackProgress } from '../../hooks/playbackProgressStore';
import {
  accountStorageKey,
  ensureBucketCurrent,
  knownSubjectDigest,
  resolveAccountBucket,
  resolveAccountDigest,
  type AccountBucket,
} from './accountBuckets';
import { AccountChangedError, captureAccount } from './accountState';
import { accountCollections } from './localCollections';
import {
  LOCAL_USER_DATA_COLLECTION_KEYS,
  playbackProgressCollection,
} from './localUserDataCollections';

// Browser-Stored Data: progress this browser keeps because Velvet Core holds no
// user data for it (signed out, no user-data plugin, or Core unreachable), in
// the account's own bucket. The user-data plugin resource is never read directly.

const progressBuckets = accountCollections(playbackProgressCollection, {
  id: 'user-owned-playback-progress',
  storageKey: LOCAL_USER_DATA_COLLECTION_KEYS.playbackProgress,
  getKey: (item) => item.sceneId,
});

const writeBrowserProgress = (progress: PlaybackProgress, bucket: AccountBucket) => {
  ensureBucketCurrent(bucket);
  const collection = progressBuckets.forAccount(bucket.digest);
  const saved = collection.get(progress.sceneId);
  if (!saved) return collection.insert(progress);
  if (saved.updatedAt > progress.updatedAt) return;
  return collection.update(progress.sceneId, (draft) => Object.assign(draft, progress));
};

export const saveBrowserProgress = async (
  progress: PlaybackProgress,
  account = captureAccount()
): Promise<void> => {
  const [bucket, digest] = await Promise.all([
    resolveAccountBucket(account),
    resolveAccountDigest(account.signal),
  ]);
  if (digest !== bucket.digest) throw new AccountChangedError();
  const collection = progressBuckets.forAccount(bucket.digest);
  // Persisted rows load lazily; writing before they load would replace everything saved.
  await collection.preload();
  await writeBrowserProgress(progress, bucket)?.isPersisted.promise;
};

/** A hide event cannot wait for a fresh session lookup. Storage uses its captured account. */
export const saveHiddenBrowserProgress = async (
  progress: PlaybackProgress,
  account: ReturnType<typeof captureAccount>
): Promise<void> => {
  const digest = account.subject ? knownSubjectDigest(account.subject) : null;
  const bucket =
    account.subject && !digest ? await resolveAccountBucket(account) : { token: account, digest };
  ensureBucketCurrent(bucket);
  const collection = progressBuckets.forAccount(bucket.digest);
  const ready = collection.preload();
  if (!collection.isReady()) await ready;
  await writeBrowserProgress(progress, bucket)?.isPersisted.promise;
};

export const loadLocalPlaybackProgress = async (
  unavailableMessage: string,
  account?: ReturnType<typeof captureAccount>
): Promise<PlaybackProgress[]> => {
  const bucket = account
    ? progressBuckets.forAccount((await resolveAccountBucket(account)).digest)
    : await progressBuckets.current();
  // Persisted rows load lazily; reading before they load would miss everything saved.
  try {
    await bucket.preload();
  } catch {
    console.warn(unavailableMessage);
  }
  return (await bucket.toArrayWhenReady()) as PlaybackProgress[];
};

/**
 * Clears the progress this browser keeps for one account (signed-out use is an account of its
 * own): the bucket it names, never the bucket of whichever account is signed in once it runs.
 * Throws AccountChangedError, removing nothing, unless that account is still the current one.
 */
export const clearBrowserPlaybackProgressOf = async (bucket: AccountBucket): Promise<void> => {
  ensureBucketCurrent(bucket);
  try {
    // The positions the server may not have (playback/unsentResume.ts).
    localStorage.removeItem(accountStorageKey('unsentResume', bucket.digest));
  } catch {
    // Blocked storage holds none.
  }
  const collection = progressBuckets.forAccount(bucket.digest);
  // Persisted rows load lazily; deleting before they load would miss everything saved.
  await collection.preload();
  ensureBucketCurrent(bucket);
  const ids = collection.toArray.map((record) => record.sceneId);
  if (ids.length > 0) collection.delete(ids);
};
