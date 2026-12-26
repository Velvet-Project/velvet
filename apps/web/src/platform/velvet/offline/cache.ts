import type { OfflineDocumentStorage } from './storage.js';
import type { EffectiveClientPolicy } from '../generated/types.gen.js';
import { canonicalOfflineScope, offlineOperationID, type OfflineScope } from './scope.js';
export type { OfflineScope } from './scope.js';

export type OfflineCacheKey = Readonly<{ library: string; resource: string; variant?: string }>;
export type OfflineCacheKind = 'metadata' | 'artwork' | 'gallery_metadata' | 'gallery_artwork';
export type OfflineCacheEntry = {
  key: string;
  kind: OfflineCacheKind;
  payload: string;
  size: number;
  storedAt: number;
  freshUntil: number;
  retainUntil: number;
  accessedAt: number;
};
export type OfflineCacheDocument = {
  version: 1;
  scope: OfflineScope;
  entries: OfflineCacheEntry[];
  retired?: boolean;
};

/** Atomic compare-and-replace is required: foreground/background owners may share a store. */
export interface OfflineCacheStorage {
  read(scope: string): Promise<{ revision: number; document: OfflineCacheDocument | null }>;
  replace(
    scope: string,
    revision: number,
    document: OfflineCacheDocument,
    payloads: ReadonlyMap<string, Uint8Array>
  ): Promise<boolean>;
  payload(scope: string, id: string): Promise<Uint8Array | null>;
}
/** Cache projection over the shared account document/blob transaction. */
export class OfflineDocumentCacheStorage implements OfflineCacheStorage {
  private readonly documents: OfflineDocumentStorage;
  constructor(documents: OfflineDocumentStorage) {
    this.documents = documents;
  }
  async read(scope: string): Promise<{ revision: number; document: OfflineCacheDocument | null }> {
    const value = await this.documents.read(scope, 'cache');
    try {
      return {
        revision: value.revision,
        document: value.data
          ? JSON.parse(new TextDecoder('utf-8', { fatal: true }).decode(value.data))
          : null,
      };
    } catch {
      throw new OfflineCacheError('corrupt');
    }
  }
  async replace(
    scope: string,
    revision: number,
    document: OfflineCacheDocument,
    payloads: ReadonlyMap<string, Uint8Array>
  ): Promise<boolean> {
    return this.documents.replace(
      scope,
      'cache',
      revision,
      new TextEncoder().encode(JSON.stringify(document)),
      payloads,
      new Set(document.entries.map((entry) => entry.payload))
    );
  }
  async payload(scope: string, id: string): Promise<Uint8Array | null> {
    return this.documents.payload(scope, 'cache', id);
  }
}
export type OfflineCacheRead = {
  bytes: Uint8Array;
  freshness: 'fresh' | 'stale';
  storedAt: number;
};
export class OfflineCacheError extends Error {
  readonly code: 'invalid' | 'denied' | 'closed' | 'capacity' | 'contention' | 'corrupt';
  constructor(code: 'invalid' | 'denied' | 'closed' | 'capacity' | 'contention' | 'corrupt') {
    super(`Offline cache: ${code}`);
    this.code = code;
  }
}
const invalid = (): never => {
  throw new OfflineCacheError('invalid');
};
const boundedText = (value: string): boolean =>
  typeof value === 'string' && value.length > 0 && value.length <= 2048;

/** Policy-bound durable snapshots. This never treats a stored policy as current authorization. */
export class OfflineCache {
  private readonly storage: OfflineCacheStorage;
  private readonly scope: OfflineScope;
  private readonly name: string;
  private readonly limits: { bytes: number; entries: number };
  private retired = false;

  constructor(
    scope: OfflineScope,
    storage: OfflineCacheStorage,
    limits = { bytes: 64 * 1024 * 1024, entries: 2_000 }
  ) {
    this.storage = storage;
    try {
      this.scope = canonicalOfflineScope(scope);
    } catch {
      throw new OfflineCacheError('invalid');
    }
    this.name = JSON.stringify([this.scope.server, this.scope.environment, this.scope.account]);
    if (
      !Number.isSafeInteger(limits.bytes) ||
      limits.bytes < 1 ||
      limits.bytes > 1024 ** 3 ||
      !Number.isSafeInteger(limits.entries) ||
      limits.entries < 1 ||
      limits.entries > 100_000
    )
      invalid();
    this.limits = { ...limits };
  }

  async put(
    key: OfflineCacheKey,
    kind: OfflineCacheKind,
    bytes: Uint8Array,
    policy: EffectiveClientPolicy,
    options: { now: number; freshForMs: number; retainForMs: number; isCurrent?: () => boolean }
  ): Promise<void> {
    this.open();
    const id = this.key(key, kind);
    if (!(bytes instanceof Uint8Array) || !bytes.length || bytes.length > this.limits.bytes)
      throw new OfflineCacheError('capacity');
    this.time(options.now);
    if (
      ![options.freshForMs, options.retainForMs].every((x) => Number.isSafeInteger(x) && x >= 0) ||
      options.retainForMs < options.freshForMs ||
      options.retainForMs > 30 * 86_400_000 ||
      !Number.isSafeInteger(options.now + options.retainForMs)
    )
      invalid();
    if (!this.allowed(policy, kind, options.now)) {
      await this.purge(policy, options.now, key.library);
      throw new OfflineCacheError('denied');
    }
    const payload = offlineOperationID();
    const payloads = new Map([[payload, bytes.slice()]]);
    await this.mutate(
      (entries) => {
        this.prune(entries, policy, options.now, key.library);
        const retained = entries.filter((entry) => entry.key !== id);
        retained.push({
          key: id,
          kind,
          payload,
          size: bytes.length,
          storedAt: options.now,
          freshUntil: options.now + Math.min(options.freshForMs, policy.cacheTtlSeconds * 1000),
          retainUntil: options.now + options.retainForMs,
          accessedAt: options.now,
        });
        retained.sort((a, b) => a.accessedAt - b.accessedAt || a.key.localeCompare(b.key));
        while (
          retained.length > this.limits.entries ||
          retained.reduce((sum, entry) => sum + entry.size, 0) > this.limits.bytes
        ) {
          const victim = retained.findIndex((entry) => entry.key !== id);
          if (victim < 0) throw new OfflineCacheError('capacity');
          retained.splice(victim, 1);
        }
        entries.splice(0, entries.length, ...retained);
      },
      false,
      payloads,
      options.isCurrent
    );
  }

  async get(
    key: OfflineCacheKey,
    kind: OfflineCacheKind,
    policy: EffectiveClientPolicy,
    options: { now: number; allowStale?: boolean; isCurrent?: () => boolean }
  ): Promise<OfflineCacheRead | null> {
    this.open();
    this.time(options.now);
    const id = this.key(key, kind);
    const selected = await this.mutate(
      (entries) => {
        this.prune(entries, policy, options.now, key.library);
        if (!this.allowed(policy, kind, options.now)) return null;
        const entry = entries.find((entry) => entry.key === id);
        if (!entry) return null;
        const freshness: 'fresh' | 'stale' =
          options.now < entry.freshUntil &&
          options.now - entry.storedAt < policy.cacheTtlSeconds * 1000
            ? 'fresh'
            : 'stale';
        if (freshness === 'stale' && !options.allowStale) return null;
        entry.accessedAt = Math.max(options.now, entry.accessedAt);
        return { ...entry, freshness };
      },
      false,
      new Map(),
      options.isCurrent
    );
    if (!selected) return null;
    const bytes = await this.storage.payload(this.name, selected.payload);
    this.open();
    if (!bytes || bytes.length !== selected.size) return null;
    const live = await this.mutate(
      (entries) => {
        this.prune(entries, policy, options.now, key.library);
        return entries.some((entry) => entry.key === id && entry.payload === selected.payload);
      },
      false,
      new Map(),
      options.isCurrent
    );
    if (!live) return null;
    return { bytes: bytes.slice(), freshness: selected.freshness, storedAt: selected.storedAt };
  }

  async clear(): Promise<void> {
    await this.mutate((entries) => {
      entries.length = 0;
    });
  }

  /** Terminal account retirement: late reads/writes cannot republish the cleared snapshots. */
  async close(): Promise<void> {
    this.retire();
    await this.mutate(
      (entries) => {
        entries.length = 0;
      },
      true,
      new Map(),
      undefined,
      true
    );
  }
  /** @internal Invalidate memory before coordinating protected-store cleanup. */
  retire(): void {
    this.retired = true;
  }

  async usage(): Promise<{ bytes: number; entries: number }> {
    this.open();
    return this.mutate((entries) => ({
      bytes: entries.reduce((sum, entry) => sum + entry.size, 0),
      entries: entries.length,
    }));
  }

  private open(): void {
    if (this.retired) throw new OfflineCacheError('closed');
  }
  private time(now: number): void {
    if (!Number.isSafeInteger(now) || now < 0) invalid();
  }
  private key(key: OfflineCacheKey, kind: OfflineCacheKind): string {
    if (
      !boundedText(key.library) ||
      !boundedText(key.resource) ||
      (key.variant !== undefined &&
        (typeof key.variant !== 'string' || key.variant.length > 2048)) ||
      !['metadata', 'artwork', 'gallery_metadata', 'gallery_artwork'].includes(kind)
    )
      invalid();
    return JSON.stringify([key.library, key.resource, key.variant ?? '', kind]);
  }
  private allowed(policy: EffectiveClientPolicy, kind: OfflineCacheKind, now: number): boolean {
    return (
      policy?.version === 'v1' &&
      policy.environment === this.scope.environment &&
      Number.isInteger(policy.revision) &&
      policy.revision >= 0 &&
      Number.isSafeInteger(policy.cacheTtlSeconds) &&
      policy.cacheTtlSeconds >= 1 &&
      policy.cacheTtlSeconds <= 300 &&
      Date.parse(policy.expiresAt) > now &&
      policy.rules?.offlineStorageAllowed === true &&
      (!['artwork', 'gallery_artwork'].includes(kind) || policy.rules.imagesAllowed === true) &&
      (!kind.startsWith('gallery_') || policy.rules.galleriesAllowed === true)
    );
  }
  private prune(
    entries: OfflineCacheEntry[],
    policy: EffectiveClientPolicy,
    now: number,
    library: string
  ): void {
    const kept = entries.filter(
      (entry) =>
        (JSON.parse(entry.key)[0] !== library || this.allowed(policy, entry.kind, now)) &&
        entry.retainUntil > now
    );
    entries.splice(0, entries.length, ...kept);
  }
  private async purge(policy: EffectiveClientPolicy, now: number, library: string): Promise<void> {
    await this.mutate((entries) => this.prune(entries, policy, now, library));
  }
  private async mutate<T>(
    operation: (entries: OfflineCacheEntry[]) => T,
    clearing = false,
    payloads: ReadonlyMap<string, Uint8Array> = new Map(),
    isCurrent: () => boolean = () => true,
    retiring = false
  ): Promise<T> {
    for (let attempt = 0; attempt < 16; attempt++) {
      if (!clearing) this.open();
      if (!isCurrent()) throw new OfflineCacheError('denied');
      const snapshot = await this.storage.read(this.name);
      if (!clearing) this.open();
      if (!isCurrent()) throw new OfflineCacheError('denied');
      const document = (clearing ? null : snapshot.document) ?? {
        version: 1 as const,
        scope: this.scope,
        entries: [],
      };
      if (
        document.version !== 1 ||
        document.scope.server !== this.scope.server ||
        document.scope.environment !== this.scope.environment ||
        document.scope.account !== this.scope.account ||
        !Number.isSafeInteger(snapshot.revision) ||
        snapshot.revision < 0 ||
        !Array.isArray(document.entries) ||
        document.entries.length > 100_000
      )
        throw new OfflineCacheError('corrupt');
      if (document.retired !== undefined && typeof document.retired !== 'boolean')
        throw new OfflineCacheError('corrupt');
      if (document.retired && !clearing) throw new OfflineCacheError('closed');
      const entries = document.entries.map((entry) => {
        if (
          typeof entry.key !== 'string' ||
          entry.key.length < 1 ||
          entry.key.length > 8192 ||
          !['metadata', 'artwork', 'gallery_metadata', 'gallery_artwork'].includes(entry.kind) ||
          !/^[0-9a-f-]{36}$/.test(entry.payload) ||
          !Number.isSafeInteger(entry.size) ||
          entry.size < 1 ||
          entry.size > 1024 ** 3 ||
          ![entry.storedAt, entry.freshUntil, entry.retainUntil, entry.accessedAt].every(
            (x) => Number.isSafeInteger(x) && x >= 0
          ) ||
          entry.freshUntil < entry.storedAt ||
          entry.retainUntil < entry.freshUntil
        )
          throw new OfflineCacheError('corrupt');
        let parts: unknown;
        try {
          parts = JSON.parse(entry.key);
        } catch {
          throw new OfflineCacheError('corrupt');
        }
        if (
          !Array.isArray(parts) ||
          parts.length !== 4 ||
          !parts.every((value) => typeof value === 'string' && value.length <= 2048) ||
          !parts[0] ||
          !parts[1] ||
          parts[3] !== entry.kind
        )
          throw new OfflineCacheError('corrupt');
        return { ...entry };
      });
      const result = operation(entries);
      if (
        await this.storage.replace(
          this.name,
          snapshot.revision,
          { version: 1, scope: this.scope, entries, retired: retiring },
          payloads
        )
      ) {
        if (!clearing) this.open();
        if (!isCurrent()) throw new OfflineCacheError('denied');
        return result;
      }
    }
    throw new OfflineCacheError('contention');
  }
}
