import {
  clearDownloads,
  downloadStorageKey,
  OfflineDownloadError,
  type OfflineDownloadFailure,
} from './downloadCleanup.js';
export { OfflineDownloadError, type OfflineDownloadFailure } from './downloadCleanup.js';
import { sha256 } from '@noble/hashes/sha2.js';
import type { Client } from '../generated/client/types.gen.js';
import { downloadRenditionOriginal } from '../generated/sdk.gen.js';
import type {
  CanonicalScene,
  EffectiveClientPolicy,
  OfflineAuthorizationContext,
} from '../generated/types.gen.js';
import {
  OfflineAuthorizationError,
  verifyOfflineAuthorization,
  type OfflineMediaIdentity,
  type OfflinePlaybackPermissions,
} from './authorization.js';
import type { OfflineDocumentStorage } from './storage.js';
import { canonicalOfflineScope, offlineOperationID, type OfflineScope } from './scope.js';

export type OfflineDownloadState =
  | 'queued'
  | 'downloading'
  | 'paused'
  | 'failed'
  | 'complete'
  | 'expired'
  | 'denied'
  | 'renewalRequired';
export type OfflineDownloadStatus = Readonly<{
  id: string;
  media: OfflineMediaIdentity;
  state: OfflineDownloadState;
  downloadedBytes: number;
  expiresAt: number;
  failure: OfflineDownloadFailure | null;
  scene: CanonicalScene | null;
}>;
export type OfflineDownloadAuthority = (libraryId: string) => EffectiveClientPolicy | null;
export type OfflineDownloadTransport = (
  request: { media: OfflineMediaIdentity; offset: number; length: number; etag: string | null },
  signal: AbortSignal
) => Promise<Response>;
export type OfflinePlaybackMode = 'theater' | 'immersive' | 'passthrough' | 'mixedReality';
export type OfflineLocalMedia = Readonly<{
  sizeBytes: number;
  media: OfflineMediaIdentity;
  expiresAt: number;
  scene: CanonicalScene | null;
  read(offset: number, length: number): Promise<Uint8Array>;
  close(): void;
}>;
type Chunk = { id: string; size: number; sha256: string };
type Job = {
  id: string;
  media: OfflineMediaIdentity;
  token: string;
  state: OfflineDownloadState;
  chunks: Chunk[];
  etag: string | null;
  scene?: CanonicalScene | null;
  authorizedAt: number;
  expiresAt: number;
  permissions: OfflinePlaybackPermissions;
  limits: { width: number; height: number; bitrate: number };
  lease: string | null;
  leaseUntil: number;
  failure: OfflineDownloadFailure | null;
};
type Document = {
  version: 1;
  retired: boolean;
  scope: OfflineScope;
  lastTime: number;
  context: OfflineAuthorizationContext | null;
  jobs: Job[];
};
const CHUNK_BYTES = 4 * 1024 * 1024;
const hash = (bytes: Uint8Array): string =>
  Array.from(sha256(bytes), (byte) => byte.toString(16).padStart(2, '0')).join('');
const mediaKey = (media: OfflineMediaIdentity): string =>
  JSON.stringify([
    media.libraryId,
    media.sceneId,
    media.editionId,
    media.presentationId,
    media.renditionId,
    media.sha256,
    media.sizeBytes,
  ]);
const contextKey = (context: OfflineAuthorizationContext | null): string => JSON.stringify(context);
const received = (job: Job): number => job.chunks.reduce((sum, chunk) => sum + chunk.size, 0);
const fresh = (
  policy: EffectiveClientPolicy | null,
  scope: OfflineScope,
  now: number
): policy is EffectiveClientPolicy =>
  !!policy &&
  policy.version === 'v1' &&
  policy.environment === scope.environment &&
  Number.isFinite(Date.parse(policy.expiresAt)) &&
  Date.parse(policy.expiresAt) > now &&
  Number.isSafeInteger(policy.revision) &&
  policy.revision >= 0 &&
  Number.isInteger(policy.cacheTtlSeconds) &&
  policy.cacheTtlSeconds >= 1 &&
  policy.cacheTtlSeconds <= 300;
const permitted = (policy: EffectiveClientPolicy): boolean =>
  policy.rules?.downloadsAllowed === true &&
  policy.rules.offlineStorageAllowed === true &&
  policy.rules.originalMediaAllowed === true &&
  policy.rules.allowedRenditionClasses?.includes('original') &&
  policy.rules.allowedRenditionClasses?.includes('offline') &&
  policy.rules.downloadRetentionHours > 0 &&
  policy.rules.downloadRetentionHours <= 8760;
const modeAllowed = (mode: OfflinePlaybackMode, permissions: OfflinePlaybackPermissions): boolean =>
  mode === 'theater' || permissions[mode] === true;

/** Bounded catalog snapshot for this exact signed resource. Keep authoritative
 * projection/eye metadata; unrelated editions and media never enter the job. */
function selectOfflineScene(scene: CanonicalScene, media: OfflineMediaIdentity): CanonicalScene {
  if (
    new TextEncoder().encode(JSON.stringify(scene)).length > 512 * 1024 ||
    !scene.title ||
    Array.from(scene.title).length > 500
  )
    throw new OfflineDownloadError('invalid');
  const editions = scene.editions?.filter((value) => value.id === media.editionId);
  const presentations = editions?.[0]?.presentations?.filter(
    (value) => value.id === media.presentationId
  );
  const renditions = presentations?.[0]?.renditions?.filter(
    (value) => value.id === media.renditionId
  );
  const rendition = renditions?.[0];
  if (
    scene.id !== media.sceneId ||
    scene.library?.id !== media.libraryId ||
    editions?.length !== 1 ||
    presentations?.length !== 1 ||
    renditions?.length !== 1 ||
    rendition?.blob?.sha256 !== media.sha256 ||
    rendition.blob.sizeBytes !== media.sizeBytes
  )
    throw new OfflineDownloadError('identity');
  return structuredClone({
    ...scene,
    editions: [
      { ...editions[0]!, presentations: [{ ...presentations[0]!, renditions: [rendition] }] },
    ],
  });
}

/** The generated transport supplies canonical routing/authentication. Error status
 * is retained before consuming any optional error body, including truncated 401s. */
export function createOfflineDownloadTransport(
  client: Client,
  scope: OfflineScope
): OfflineDownloadTransport {
  const expected = canonicalOfflineScope(scope).server;
  return async ({ media, offset, length, etag }, signal) => {
    const configuration = client.getConfig();
    if (
      !configuration.baseUrl ||
      canonicalOfflineScope({ ...scope, server: configuration.baseUrl }).server !== expected
    )
      throw new OfflineDownloadError('identity');
    const fetcher = configuration.fetch ?? globalThis.fetch;
    const result = await downloadRenditionOriginal({
      client,
      path: { sceneId: media.sceneId, renditionId: media.renditionId },
      headers: {
        Range: `bytes=${offset}-${offset + length - 1}`,
        ...(etag ? { 'If-Range': etag } : {}),
      },
      parseAs: 'stream',
      responseStyle: 'fields',
      throwOnError: false,
      signal,
      fetch: async (request) => {
        const response = await fetcher(request);
        if (response.ok) return response;
        // The bytes carry no admission authority. Do not wait for a stalled
        // failure body before classifying the authoritative response status.
        void response.body?.cancel().catch(() => {});
        return new Response(null, { status: response.status, headers: response.headers });
      },
    });
    if (!result.response) throw new OfflineDownloadError('network');
    return result.response;
  };
}

/** SDK-owned managed originals. Apps schedule run(), show status, and connect the
 * admitted local reader to their player. They must stop that player when the
 * required onInvalidated callback fires. No bearer or remote playback URL is
 * ever exposed by a local admission. All times are epoch milliseconds. */
export class OfflineDownloadManager {
  private readonly scope: OfflineScope;
  private readonly name: string;
  private readonly storage: OfflineDocumentStorage;
  private readonly clock: () => number;
  private readonly maximumBytes: number;
  private readonly maximumItems: number;
  private retired = false;
  private lastObservedTime = 0;
  private knownContext: OfflineAuthorizationContext | null = null;
  private readonly requests = new Map<string, { id: string; controller: AbortController }>();
  private readonly readers = new Set<{
    id: string;
    mode: OfflinePlaybackMode;
    snapshot: Job;
    invalidate: () => void;
  }>();
  constructor(
    scope: OfflineScope,
    storage: OfflineDocumentStorage,
    options: { clock?: () => number; maximumBytes?: number; maximumItems?: number } = {}
  ) {
    this.scope = canonicalOfflineScope(scope);
    this.name = downloadStorageKey(this.scope);
    this.storage = storage;
    this.clock = options.clock ?? Date.now;
    this.maximumBytes = options.maximumBytes ?? 64 * 1024 ** 3;
    this.maximumItems = options.maximumItems ?? 100;
    if (
      !Number.isSafeInteger(this.maximumBytes) ||
      this.maximumBytes < 1 ||
      this.maximumBytes > 512 * 1024 ** 3 ||
      !Number.isInteger(this.maximumItems) ||
      this.maximumItems < 1 ||
      this.maximumItems > 1000
    )
      throw new OfflineDownloadError('invalid');
  }
  /** Context must come from this account's authenticated context endpoint, never
   * from a token or downloaded manifest. Key/account rotation retires old bytes. */
  async pinContext(
    context: OfflineAuthorizationContext,
    authority: OfflineDownloadAuthority
  ): Promise<void> {
    if (
      context.version !== 'v1' ||
      context.environment !== this.scope.environment ||
      !/^[a-f0-9]{64}$/.test(context.serverId) ||
      !/^[a-f0-9]{64}$/.test(context.subject) ||
      !Number.isInteger(context.maximumLifetimeSeconds) ||
      context.maximumLifetimeSeconds < 1 ||
      context.maximumLifetimeSeconds > 2592000 ||
      context.publicKey.length > 2048
    )
      throw new OfflineDownloadError('identity');
    let key: Uint8Array;
    try {
      key = Uint8Array.from(atob(context.publicKey.replace(/-/g, '+').replace(/_/g, '/')), (c) =>
        c.charCodeAt(0)
      );
    } catch {
      throw new OfflineDownloadError('identity');
    }
    if (hash(key) !== context.serverId) throw new OfflineDownloadError('identity');
    await crypto.subtle.importKey(
      'spki',
      key as Uint8Array<ArrayBuffer>,
      { name: 'ECDSA', namedCurve: 'P-256' },
      false,
      ['verify']
    );
    if (this.knownContext && contextKey(this.knownContext) !== contextKey(context))
      this.invalidate();
    const changed = await this.mutate((document) => {
      const changed =
        document.context !== null && contextKey(document.context) !== contextKey(context);
      if (changed) document.jobs = [];
      document.context = structuredClone(context);
      return changed;
    });
    if (changed) this.invalidate();
    await this.reconcile(authority);
  }
  async add(
    media: OfflineMediaIdentity,
    token: string,
    authority: OfflineDownloadAuthority,
    scene?: CanonicalScene
  ): Promise<string> {
    const selection = scene ? selectOfflineScene(scene, media) : null;
    const snapshot = await this.document();
    if (!snapshot.context) throw new OfflineDownloadError('identity');
    const grant = await verifyOfflineAuthorization(
      token,
      snapshot.context,
      media,
      Math.floor(this.clock() / 1000),
      Math.floor(snapshot.lastTime / 1000)
    );
    if (grant.exp > 9007199254740) throw new OfflineDownloadError('invalid');
    return this.mutate((document, now) => {
      if (contextKey(document.context) !== contextKey(snapshot.context))
        throw new OfflineDownloadError('identity');
      const policy = this.networkPolicy(media.libraryId, authority, now);
      const existing = document.jobs.find((job) => mediaKey(job.media) === mediaKey(media));
      if (existing) {
        if (selection) existing.scene = selection;
        return existing.id;
      }
      this.reserve(document, media, policy);
      if (document.jobs.length >= 1000) throw new OfflineDownloadError('quota');
      const id = offlineOperationID();
      document.jobs.push({
        id,
        media: { ...media },
        scene: selection,
        token,
        state: 'queued',
        chunks: [],
        etag: null,
        authorizedAt: grant.iat * 1000,
        expiresAt: Math.min(
          grant.exp * 1000,
          grant.iat * 1000 + policy.rules.downloadRetentionHours * 3600000
        ),
        permissions: grant.permissions,
        limits: {
          width: policy.rules.maxPlaybackWidth,
          height: policy.rules.maxPlaybackHeight,
          bitrate: policy.rules.maxPlaybackBitrate,
        },
        lease: null,
        leaseUntil: 0,
        failure: null,
      });
      return id;
    });
  }
  async renew(id: string, token: string, authority: OfflineDownloadAuthority): Promise<void> {
    const snapshot = await this.document(),
      previous = this.job(snapshot, id);
    if (!snapshot.context) throw new OfflineDownloadError('identity');
    const grant = await verifyOfflineAuthorization(
      token,
      snapshot.context,
      previous.media,
      Math.floor(this.clock() / 1000),
      Math.floor(snapshot.lastTime / 1000)
    );
    if (grant.exp > 9007199254740) throw new OfflineDownloadError('invalid');
    await this.mutate((document, now) => {
      const job = this.job(document, id),
        policy = this.networkPolicy(job.media.libraryId, authority, now);
      if (
        contextKey(document.context) !== contextKey(snapshot.context) ||
        job.token !== previous.token
      )
        throw new OfflineDownloadError('identity');
      this.reserve(document, job.media, policy, id);
      if (job.state === 'downloading') {
        job.state = 'paused';
        job.lease = null;
        job.leaseUntil = 0;
      }
      job.token = token;
      job.authorizedAt = grant.iat * 1000;
      job.expiresAt = Math.min(
        grant.exp * 1000,
        grant.iat * 1000 + policy.rules.downloadRetentionHours * 3600000
      );
      job.permissions = grant.permissions;
      job.limits = {
        width: policy.rules.maxPlaybackWidth,
        height: policy.rules.maxPlaybackHeight,
        bitrate: policy.rules.maxPlaybackBitrate,
      };
      if (job.state === 'renewalRequired')
        job.state = received(job) === job.media.sizeBytes ? 'complete' : 'paused';
      if (['expired', 'denied'].includes(job.state)) {
        job.state = 'paused';
        job.failure = null;
      }
    });
    this.abortRequests(id);
    await this.reconcile(authority);
  }
  async list(): Promise<OfflineDownloadStatus[]> {
    await this.sweep();
    return (await this.document()).jobs.map((job) =>
      Object.freeze({
        id: job.id,
        media: Object.freeze({ ...job.media }),
        state: job.state,
        downloadedBytes: received(job),
        expiresAt: job.expiresAt,
        failure: job.failure,
        scene: job.scene ? selectOfflineScene(job.scene, job.media) : null,
      })
    );
  }
  async pause(id: string): Promise<void> {
    this.abortRequests(id);
    await this.mutate((document) => {
      const job = this.job(document, id);
      if (['queued', 'downloading', 'failed'].includes(job.state)) {
        job.state = 'paused';
        job.lease = null;
        job.leaseUntil = 0;
      }
    });
  }
  async retry(id: string, authority: OfflineDownloadAuthority): Promise<void> {
    await this.reconcile(authority);
    await this.mutate((document, now) => {
      const job = this.job(document, id);
      this.networkPolicy(job.media.libraryId, authority, now);
      if (!['paused', 'failed', 'queued'].includes(job.state))
        throw new OfflineDownloadError('unavailable');
      job.state = 'queued';
      job.failure = null;
      job.lease = null;
      job.leaseUntil = 0;
    });
  }
  async cancel(id: string): Promise<void> {
    this.abortRequests(id);
    this.invalidate(id);
    await this.mutate(
      (document) => {
        document.jobs = document.jobs.filter((job) => job.id !== id);
      },
      new Map(),
      true
    );
  }
  /** One scheduler attempt. Each durable bounded chunk is published with the
   * manifest; interrupted/ambiguous transfers retry only uncommitted ranges. */
  async run(
    id: string,
    transport: OfflineDownloadTransport,
    authority: OfflineDownloadAuthority
  ): Promise<void> {
    await this.reconcile(authority);
    const lease = offlineOperationID();
    const claimed = await this.mutate((document, now) => {
      const job = this.job(document, id);
      this.networkPolicy(job.media.libraryId, authority, now);
      if (job.state !== 'queued' && !(job.state === 'downloading' && job.leaseUntil <= now))
        return false;
      if (job.expiresAt <= now) throw new OfflineDownloadError('expired');
      job.state = 'downloading';
      job.lease = lease;
      job.leaseUntil = now + 120000;
      return true;
    });
    if (!claimed) return;
    this.abortRequests(id);
    const controller = new AbortController();
    this.requests.set(lease, { id, controller });
    try {
      for (;;) {
        const snapshot = await this.document(),
          job = this.job(snapshot, id);
        if (job.state !== 'downloading' || job.lease !== lease) return;
        this.networkPolicy(job.media.libraryId, authority, this.clock());
        if (job.expiresAt <= this.clock()) throw new OfflineDownloadError('expired');
        if (!snapshot.context) throw new OfflineDownloadError('identity');
        await verifyOfflineAuthorization(
          job.token,
          snapshot.context,
          job.media,
          Math.floor(this.clock() / 1000),
          Math.floor(snapshot.lastTime / 1000)
        );
        const offset = received(job);
        if (offset === job.media.sizeBytes) {
          const digest = sha256.create();
          for (const chunk of job.chunks) digest.update(await this.chunk(chunk));
          const actual = Array.from(digest.digest(), (byte) =>
            byte.toString(16).padStart(2, '0')
          ).join('');
          if (actual !== job.media.sha256) throw new OfflineDownloadError('integrity');
          await this.mutate((document, now) => {
            const current = this.job(document, id);
            this.networkPolicy(current.media.libraryId, authority, now);
            if (current.expiresAt <= now) throw new OfflineDownloadError('expired');
            if (
              current.lease !== lease ||
              current.state !== 'downloading' ||
              current.token !== job.token
            )
              return;
            current.state = 'complete';
            current.lease = null;
            current.leaseUntil = 0;
            current.failure = null;
          });
          return;
        }
        const length = Math.min(CHUNK_BYTES, job.media.sizeBytes - offset);
        const response = await transport(
          { media: { ...job.media }, offset, length, etag: job.etag },
          controller.signal
        );
        if (!response.ok) {
          void response.body?.cancel().catch(() => {});
          throw new OfflineDownloadError(
            response.status === 401
              ? 'authentication'
              : response.status === 403
                ? 'permission'
                : response.status >= 500 || response.status === 429
                  ? 'server'
                  : 'range'
          );
        }
        const etag = response.headers.get('ETag');
        if (
          (response.status !== 206 &&
            !(response.status === 200 && offset === 0 && length === job.media.sizeBytes)) ||
          (response.status === 206 &&
            response.headers.get('Content-Range') !==
              `bytes ${offset}-${offset + length - 1}/${job.media.sizeBytes}`) ||
          (job.etag !== null && job.etag !== etag) ||
          (etag !== null && !/^"[^"\r\n]{1,200}"$/.test(etag))
        ) {
          void response.body?.cancel().catch(() => {});
          throw new OfflineDownloadError('range');
        }
        const bytes = await this.body(response, length, controller.signal),
          chunk = { id: offlineOperationID(), size: bytes.length, sha256: hash(bytes) };
        const published = await this.mutate(
          (document, now) => {
            const current = this.job(document, id);
            this.networkPolicy(current.media.libraryId, authority, now);
            if (current.expiresAt <= now) throw new OfflineDownloadError('expired');
            if (
              current.state !== 'downloading' ||
              current.lease !== lease ||
              current.token !== job.token ||
              received(current) !== offset ||
              controller.signal.aborted
            )
              return false;
            current.chunks.push(chunk);
            current.etag = etag;
            current.leaseUntil = now + 120000;
            return true;
          },
          new Map([[chunk.id, bytes]])
        );
        if (!published) return;
      }
    } catch (error) {
      if (this.retired) return;
      const code =
        error instanceof OfflineDownloadError
          ? error.code
          : error instanceof OfflineAuthorizationError
            ? error.code === 'expired'
              ? 'expired'
              : error.code === 'clock'
                ? 'clock'
                : 'authorization'
            : error instanceof DOMException &&
                ['QuotaExceededError', 'InvalidStateError', 'NotAllowedError'].includes(error.name)
              ? 'storage'
              : 'network';
      await this.mutate((document) => {
        const job = document.jobs.find((job) => job.id === id);
        if (!job || job.lease !== lease || job.state !== 'downloading') return;
        job.lease = null;
        job.leaseUntil = 0;
        if (code === 'denied') {
          job.state = 'paused';
          return;
        }
        job.state = code === 'expired' ? 'expired' : 'failed';
        job.failure = [
          'authentication',
          'permission',
          'server',
          'range',
          'integrity',
          'expired',
          'authorization',
          'clock',
          'storage',
        ].includes(code)
          ? (code as OfflineDownloadFailure)
          : 'network';
        if (code === 'integrity' || code === 'expired' || code === 'authorization') {
          job.chunks = [];
          job.etag = null;
        }
      });
    } finally {
      this.requests.delete(lease);
    }
  }
  /** Applies positively observed policy restrictions. Normal policy expiry is
   * never extended and does not erase a separately authorized completed movie. */
  async reconcile(authority: OfflineDownloadAuthority): Promise<void> {
    await this.sweep(authority);
  }
  async open(
    id: string,
    mode: OfflinePlaybackMode,
    onInvalidated: () => void,
    authority: OfflineDownloadAuthority
  ): Promise<OfflineLocalMedia> {
    if (
      !['theater', 'immersive', 'passthrough', 'mixedReality'].includes(mode) ||
      typeof onInvalidated !== 'function'
    )
      throw new OfflineDownloadError('invalid');
    await this.reconcile(authority);
    const snapshot = await this.document(),
      job = this.job(snapshot, id);
    await this.admitLocal(snapshot, job, mode);
    const buffered = new Map<string, Uint8Array>();
    let closed = false,
      timer: ReturnType<typeof setTimeout> | undefined;
    const reader = {
      id,
      mode,
      snapshot: job,
      invalidate: () => {
        if (closed) return;
        closed = true;
        buffered.clear();
        clearTimeout(timer);
        this.readers.delete(reader);
        // One failing platform callback cannot prevent other players stopping or
        // protected bytes retiring.
        try {
          onInvalidated();
        } catch {
          /* caller owns presentation errors */
        }
      },
    };
    const schedule = () => {
      if (closed) return;
      timer = setTimeout(
        () => {
          if (this.clock() >= job.expiresAt) {
            reader.invalidate();
            return;
          }
          void this.reconcile(authority)
            .then(schedule)
            .catch(() => reader.invalidate());
        },
        Math.max(1, Math.min(60000, job.expiresAt - this.clock()))
      );
    };
    if (this.retired) throw new OfflineDownloadError('closed');
    this.checkLocalPolicy(job, mode, authority);
    this.readers.add(reader);
    schedule();
    return Object.freeze({
      sizeBytes: job.media.sizeBytes,
      media: Object.freeze({ ...job.media }),
      expiresAt: job.expiresAt,
      scene: job.scene ? selectOfflineScene(job.scene, job.media) : null,
      read: async (offset: number, length: number) => {
        if (closed) throw new OfflineDownloadError('unavailable');
        if (
          !Number.isSafeInteger(offset) ||
          !Number.isSafeInteger(length) ||
          offset < 0 ||
          length < 0 ||
          length > CHUNK_BYTES ||
          offset + length > job.media.sizeBytes
        )
          throw new OfflineDownloadError('invalid');
        try {
          await this.reconcile(authority);
          const current = await this.document(),
            latest = this.job(current, id);
          await this.admitLocal(current, latest, mode);
          if (closed || mediaKey(latest.media) !== mediaKey(job.media))
            throw new OfflineDownloadError('identity');
          const result = new Uint8Array(length);
          let position = 0,
            written = 0;
          for (const chunk of latest.chunks) {
            if (position + chunk.size > offset && position < offset + length) {
              let bytes = buffered.get(chunk.id);
              if (!bytes) bytes = await this.chunk(chunk);
              if (closed) throw new OfflineDownloadError('unavailable');
              buffered.delete(chunk.id);
              buffered.set(chunk.id, bytes);
              while (buffered.size > 2) buffered.delete(buffered.keys().next().value!);
              const start = Math.max(0, offset - position),
                end = Math.min(chunk.size, offset + length - position);
              result.set(bytes.subarray(start, end), written);
              written += end - start;
            }
            position += chunk.size;
          }
          const final = await this.document();
          await this.admitLocal(final, this.job(final, id), mode);
          if (closed || written !== length) throw new OfflineDownloadError('integrity');
          this.checkLocalPolicy(this.job(final, id), mode, authority);
          return result;
        } catch (error) {
          reader.invalidate();
          if (error instanceof OfflineDownloadError && error.code === 'integrity') {
            this.invalidate(id);
            await this.mutate((document) => {
              const item = document.jobs.find((item) => item.id === id);
              if (item) {
                item.state = 'failed';
                item.failure = 'integrity';
                item.chunks = [];
                item.etag = null;
              }
            });
          }
          throw error;
        }
      },
      close: () => {
        closed = true;
        buffered.clear();
        clearTimeout(timer);
        this.readers.delete(reader);
      },
    });
  }
  /** @internal Retire every memory owner before coordinated disk cleanup. */
  retire(): void {
    this.retired = true;
    for (const request of this.requests.values()) request.controller.abort();
    this.invalidate();
  }
  async close(): Promise<void> {
    this.retire();
    await clearDownloads(this.scope, this.storage, this.clock);
  }
  private async sweep(authority?: OfflineDownloadAuthority): Promise<void> {
    // Stop known drivers before waiting for a locked or slow storage adapter.
    const observedNow = this.clock();
    if (
      !Number.isSafeInteger(observedNow) ||
      observedNow < 0 ||
      observedNow < this.lastObservedTime
    ) {
      this.invalidate();
      throw new OfflineDownloadError('clock');
    }
    for (const reader of [...this.readers]) {
      try {
        if (reader.snapshot.expiresAt <= observedNow) throw new OfflineDownloadError('expired');
        if (authority) this.checkLocalPolicy(reader.snapshot, reader.mode, authority);
      } catch {
        reader.invalidate();
      }
    }
    const states = await this.mutate((document, now) => {
      for (const job of document.jobs) {
        const policy = authority?.(job.media.libraryId);
        if (policy && fresh(policy, this.scope, now)) {
          if (!permitted(policy)) job.state = 'denied';
          else {
            job.expiresAt = Math.min(
              job.expiresAt,
              job.authorizedAt + policy.rules.downloadRetentionHours * 3600000
            );
            if (
              policy.rules.maxPlaybackWidth < job.limits.width ||
              policy.rules.maxPlaybackHeight < job.limits.height ||
              policy.rules.maxPlaybackBitrate < job.limits.bitrate
            )
              job.state = 'renewalRequired';
            job.permissions = {
              immersive:
                job.permissions.immersive &&
                policy.rules.spatialSensingAllowed &&
                policy.rules.immersivePlaybackAllowed,
              passthrough:
                job.permissions.passthrough &&
                policy.rules.spatialSensingAllowed &&
                policy.rules.passthroughAllowed,
              mixedReality:
                job.permissions.mixedReality &&
                policy.rules.spatialSensingAllowed &&
                policy.rules.mixedRealityAllowed,
            };
          }
        }
        if (job.expiresAt <= now) {
          job.state = 'expired';
          job.failure = 'expired';
        }
        if (['expired', 'denied'].includes(job.state)) {
          job.chunks = [];
          job.etag = null;
          job.lease = null;
          job.leaseUntil = 0;
        }
      }
      return document.jobs.map((job) => ({
        id: job.id,
        state: job.state,
        permissions: job.permissions,
      }));
    });
    for (const reader of [...this.readers]) {
      const job = states.find((job) => job.id === reader.id);
      if (!job || job.state !== 'complete' || !modeAllowed(reader.mode, job.permissions))
        reader.invalidate();
    }
    for (const request of this.requests.values())
      if (!states.some((job) => job.id === request.id && job.state === 'downloading'))
        request.controller.abort();
  }
  private async admitLocal(document: Document, job: Job, mode: OfflinePlaybackMode): Promise<void> {
    if (
      job.state !== 'complete' ||
      received(job) !== job.media.sizeBytes ||
      !document.context ||
      job.expiresAt <= this.clock()
    )
      throw new OfflineDownloadError('unavailable');
    const grant = await verifyOfflineAuthorization(
      job.token,
      document.context,
      job.media,
      Math.floor(this.clock() / 1000),
      Math.floor(document.lastTime / 1000)
    );
    if (!modeAllowed(mode, grant.permissions) || !modeAllowed(mode, job.permissions))
      throw new OfflineDownloadError('denied');
    const latest = await this.document(),
      current = this.job(latest, job.id);
    if (
      current.state !== 'complete' ||
      current.token !== job.token ||
      contextKey(latest.context) !== contextKey(document.context) ||
      current.expiresAt <= this.clock() ||
      !modeAllowed(mode, current.permissions)
    )
      throw new OfflineDownloadError('unavailable');
  }
  private checkLocalPolicy(
    job: Job,
    mode: OfflinePlaybackMode,
    authority: OfflineDownloadAuthority
  ): void {
    const policy = authority(job.media.libraryId),
      now = this.clock();
    if (job.expiresAt <= now) throw new OfflineDownloadError('expired');
    if (!fresh(policy, this.scope, now)) return;
    const rules = policy.rules;
    if (
      !permitted(policy) ||
      job.authorizedAt + rules.downloadRetentionHours * 3600000 <= now ||
      rules.maxPlaybackWidth < job.limits.width ||
      rules.maxPlaybackHeight < job.limits.height ||
      rules.maxPlaybackBitrate < job.limits.bitrate ||
      (mode !== 'theater' &&
        (!rules.spatialSensingAllowed ||
          !(mode === 'immersive'
            ? rules.immersivePlaybackAllowed
            : mode === 'passthrough'
              ? rules.passthroughAllowed
              : rules.mixedRealityAllowed)))
    )
      throw new OfflineDownloadError('denied');
  }
  private reserve(
    document: Document,
    media: OfflineMediaIdentity,
    policy: EffectiveClientPolicy,
    replacing?: string
  ): void {
    const allocated = document.jobs.filter(
      (job) => job.id !== replacing && !['expired', 'denied'].includes(job.state)
    );
    if (
      allocated.length + 1 > Math.min(this.maximumItems, policy.rules.maxDownloadItems) ||
      allocated.reduce((sum, job) => sum + job.media.sizeBytes, 0) + media.sizeBytes >
        Math.min(this.maximumBytes, policy.rules.maxDownloadBytes) ||
      allocated.reduce((sum, job) => sum + Math.ceil(job.media.sizeBytes / CHUNK_BYTES), 0) +
        Math.ceil(media.sizeBytes / CHUNK_BYTES) >
        100000
    )
      throw new OfflineDownloadError('quota');
  }
  private networkPolicy(
    library: string,
    authority: OfflineDownloadAuthority,
    now: number
  ): EffectiveClientPolicy {
    const policy = authority(library);
    if (!fresh(policy, this.scope, now) || !permitted(policy))
      throw new OfflineDownloadError('denied');
    if (
      ![
        policy.rules.maxDownloadBytes,
        policy.rules.maxDownloadItems,
        policy.rules.downloadRetentionHours,
      ].every((value) => Number.isSafeInteger(value) && value > 0)
    )
      throw new OfflineDownloadError('quota');
    return policy;
  }
  private async body(
    response: Response,
    expected: number,
    signal: AbortSignal
  ): Promise<Uint8Array> {
    const declared = response.headers.get('Content-Length');
    if (declared !== null && declared !== String(expected)) {
      void response.body?.cancel().catch(() => {});
      throw new OfflineDownloadError('range');
    }
    const reader = response.body?.getReader();
    if (!reader) throw new OfflineDownloadError('range');
    const result = new Uint8Array(expected);
    let received = 0;
    const cancel = () => {
      void reader.cancel().catch(() => {});
    };
    signal.addEventListener('abort', cancel, { once: true });
    if (signal.aborted) cancel();
    try {
      for (;;) {
        if (signal.aborted) throw new OfflineDownloadError('network');
        const { done, value } = await reader.read();
        if (done) break;
        if (value.length > expected - received) throw new OfflineDownloadError('range');
        result.set(value, received);
        received += value.length;
      }
      if (received !== expected) throw new OfflineDownloadError('range');
      return result;
    } finally {
      signal.removeEventListener('abort', cancel);
      cancel();
      reader.releaseLock();
    }
  }
  private async chunk(chunk: Chunk): Promise<Uint8Array> {
    const bytes = await this.storage.payload(this.name, 'downloads', chunk.id);
    if (!bytes || bytes.length !== chunk.size || hash(bytes) !== chunk.sha256)
      throw new OfflineDownloadError('integrity');
    return bytes;
  }
  private job(document: Document, id: string): Job {
    const job = document.jobs.find((job) => job.id === id);
    if (!job) throw new OfflineDownloadError('unavailable');
    return job;
  }
  private abortRequests(id: string): void {
    for (const request of this.requests.values()) if (request.id === id) request.controller.abort();
  }
  private invalidate(id?: string): void {
    for (const reader of [...this.readers]) if (!id || reader.id === id) reader.invalidate();
  }
  private async document(): Promise<Document> {
    return this.mutate((document) => structuredClone(document));
  }
  private async mutate<T>(
    action: (document: Document, now: number) => T,
    payloads: ReadonlyMap<string, Uint8Array> = new Map(),
    ignoreClock = false
  ): Promise<T> {
    for (let attempt = 0; attempt < 32; attempt++) {
      if (this.retired) throw new OfflineDownloadError('closed');
      const record = await this.storage.read(this.name, 'downloads');
      if (this.retired) throw new OfflineDownloadError('closed');
      let document: Document;
      try {
        document = record.data
          ? JSON.parse(new TextDecoder('utf-8', { fatal: true }).decode(record.data))
          : { version: 1, retired: false, scope: this.scope, lastTime: 0, context: null, jobs: [] };
      } catch {
        throw new OfflineDownloadError('corrupt');
      }
      if (
        !document ||
        document.version !== 1 ||
        !document.scope ||
        document.scope.server !== this.scope.server ||
        document.scope.environment !== this.scope.environment ||
        document.scope.account !== this.scope.account ||
        !Number.isSafeInteger(record.revision) ||
        record.revision < 0 ||
        !Number.isSafeInteger(document.lastTime) ||
        document.lastTime < 0 ||
        typeof document.retired !== 'boolean' ||
        !Array.isArray(document.jobs) ||
        document.jobs.length > 1000
      )
        throw new OfflineDownloadError('corrupt');
      if (document.retired) throw new OfflineDownloadError('closed');
      const ids = new Set<string>(),
        blobs = new Set<string>();
      let totalChunks = 0;
      for (const job of document.jobs) {
        if (
          !job ||
          !/^[a-f0-9-]{36}$/.test(job.id) ||
          ids.has(job.id) ||
          typeof job.token !== 'string' ||
          job.token.length > 8192 ||
          !Number.isSafeInteger(job.media?.sizeBytes) ||
          job.media.sizeBytes < 1 ||
          !/^[a-f0-9]{64}$/.test(job.media.sha256) ||
          !Array.isArray(job.chunks) ||
          ![
            'queued',
            'downloading',
            'paused',
            'failed',
            'complete',
            'expired',
            'denied',
            'renewalRequired',
          ].includes(job.state) ||
          ![job.authorizedAt, job.expiresAt, job.leaseUntil].every(
            (value) => Number.isSafeInteger(value) && value >= 0
          ) ||
          !job.permissions ||
          !job.limits ||
          !['immersive', 'passthrough', 'mixedReality'].every(
            (key) => typeof job.permissions[key as keyof OfflinePlaybackPermissions] === 'boolean'
          ) ||
          ![job.limits.width, job.limits.height, job.limits.bitrate].every(
            (value) => Number.isSafeInteger(value) && value >= 0
          ) ||
          ![
            job.media.libraryId,
            job.media.sceneId,
            job.media.editionId,
            job.media.presentationId,
            job.media.renditionId,
          ].every((value) => typeof value === 'string' && value.length > 0 && value.length <= 64)
        )
          throw new OfflineDownloadError('corrupt');
        ids.add(job.id);
        totalChunks += job.chunks.length;
        if (job.scene != null) {
          try {
            selectOfflineScene(job.scene, job.media);
          } catch {
            throw new OfflineDownloadError('corrupt');
          }
        }
        for (const chunk of job.chunks) {
          if (
            !chunk ||
            blobs.has(chunk.id) ||
            !/^[a-f0-9-]{36}$/.test(chunk.id) ||
            !Number.isInteger(chunk.size) ||
            chunk.size < 1 ||
            chunk.size > CHUNK_BYTES ||
            !/^[a-f0-9]{64}$/.test(chunk.sha256)
          )
            throw new OfflineDownloadError('corrupt');
          blobs.add(chunk.id);
        }
        if (received(job) > job.media.sizeBytes) throw new OfflineDownloadError('corrupt');
      }
      if (totalChunks > 100000) throw new OfflineDownloadError('corrupt');
      this.lastObservedTime = Math.max(this.lastObservedTime, document.lastTime);
      this.knownContext = document.context;
      const now = this.clock();
      if (!ignoreClock && (!Number.isSafeInteger(now) || now < document.lastTime || now < 0))
        throw new OfflineDownloadError('clock');
      if (Number.isSafeInteger(now) && now >= 0)
        document.lastTime = Math.max(now, document.lastTime);
      this.lastObservedTime = Math.max(this.lastObservedTime, document.lastTime);
      const result = action(document, now),
        data = new TextEncoder().encode(JSON.stringify(document));
      if (data.length > 16 * 1024 * 1024) throw new OfflineDownloadError('quota');
      const live = new Set(document.jobs.flatMap((job) => job.chunks.map((chunk) => chunk.id)));
      if (
        await this.storage.replace(this.name, 'downloads', record.revision, data, payloads, live)
      ) {
        if (this.retired) throw new OfflineDownloadError('closed');
        return result;
      }
    }
    throw new OfflineDownloadError('contention');
  }
}
