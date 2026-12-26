import type {
  AccountSyncMutation,
  AccountSyncResult,
  AccountSyncTarget,
  EffectiveClientPolicy,
} from '../generated/types.gen.js';
import type { OfflineDocumentStorage } from './storage.js';
import { canonicalOfflineScope, offlineOperationID, type OfflineScope } from './scope.js';
import {
  ACCOUNT_SYNC_CATEGORIES,
  accountSyncCategory,
  adoptedClearGenerations,
  clearGenerationsOf,
  isAccountSyncCategory,
  validClearGeneration,
  type AccountSyncCategory,
  type ClearGenerationMap,
} from './clearGenerations.js';

export type AccountSyncAuthority = { policy: EffectiveClientPolicy; serverStorage: boolean };
export type AccountSyncFailure =
  'network' | 'authentication' | 'permission' | 'upgrade' | 'server' | 'invalid';
export class AccountSyncTransportError extends Error {
  readonly code: AccountSyncFailure;
  readonly retryAfterMs: number;
  constructor(code: AccountSyncFailure, retryAfterMs = 0) {
    super(`Account sync: ${code}`);
    this.code = code;
    this.retryAfterMs = retryAfterMs;
  }
}
/** A transport's 409 user_data_erased: a clear of `category` made the write's generation stale.
 * Nothing was written. `generations` is the account's map from the refusal. */
export class AccountSyncClearedError extends Error {
  readonly category: AccountSyncCategory;
  readonly generations: ClearGenerationMap;
  constructor(category: AccountSyncCategory, generations: ClearGenerationMap) {
    super(`Account sync: ${category} was cleared`);
    this.name = 'AccountSyncClearedError';
    this.category = category;
    this.generations = { ...generations };
  }
}
/** A transport whose send gate refused may throw this: the operation was not sent (withheld). */
export class AccountSyncWithheldError extends Error {
  constructor() {
    super('Account sync: withheld');
    this.name = 'AccountSyncWithheldError';
  }
}
export class AccountSyncError extends Error {
  /** cleared: the change's clearGeneration is not the category's current one (or the category is
   * being adopted); refused: the caller's admission refused it. Neither queued anything. */
  readonly code:
    | 'invalid'
    | 'denied'
    | 'closed'
    | 'capacity'
    | 'corrupt'
    | 'contention'
    | 'clock'
    | 'unobserved'
    | 'cleared'
    | 'refused';
  constructor(code: AccountSyncError['code']) {
    super(`Account outbox: ${code}`);
    this.code = code;
  }
}
/** What an admission decides on: a change about to be queued (enqueue), claimed by a flush
 * (claim), or handed to fetch (send). operationId is null for an enqueue of a patch. */
export type AccountSyncAdmissionRequest = {
  phase: 'enqueue' | 'claim' | 'send';
  target: AccountSyncTarget;
  category: AccountSyncCategory;
  operationId: string | null;
  clearGeneration: number;
};
/** Synchronous and non-blocking: false refuses (enqueue throws `refused`; claim leaves the change
 * pending and moves on; send withholds it for this flush). */
export type AccountSyncAdmission = (request: AccountSyncAdmissionRequest) => boolean;
/**
 * The send gate. A transport awaits `revalidate()` as the last await before fetch (it re-reads the
 * shared sidecar, so another owner's adoption is seen), then calls the gate and, in the same
 * synchronous step, fetch: false means the request must not be sent (the transport returns or
 * throws without sending; the change is withheld, not failed). An adoption another owner writes
 * between that read and fetch is not seen; Core's 409 user_data_erased refuses that write.
 */
export type AccountSyncSendGate = (() => boolean) & { revalidate: () => Promise<void> };
/** Categories whose generation changed (with their new value), and the queued changes their
 * adoption dropped. */
export type AccountSyncClearedListener = (
  changes: ClearGenerationMap,
  dropped: AccountSyncEntry[]
) => void;
export type AccountSyncAdoption = {
  changed: AccountSyncCategory[];
  generations: ClearGenerationMap;
  dropped: AccountSyncEntry[];
};
/** The journal sidecar (collection `outbox-clear`): the generation every live entry of a category
 * was queued under, and the categories whose adoption has not finished dropping their entries. */
type Sidecar = { version: 1; generations: ClearGenerationMap; adopting: AccountSyncCategory[] };
const SIDECAR = 'outbox-clear';
export type AccountSyncEntry = {
  id: string;
  target: AccountSyncTarget;
  value: AccountSyncMutation['value'];
  expectedRevision: string | null;
  predecessor: string | null;
  sequence: number;
  createdAt: number;
  attempts: number;
  nextAttemptAt: number;
  state: 'pending' | 'sending' | 'conflict' | 'blocked' | 'expired';
  leaseOwner: string | null;
  leaseUntil: number;
  failure?: AccountSyncFailure;
  remoteRevision?: string;
  remoteValue?: AccountSyncResult['value'];
  /** A settings field patch. Its value is the patch applied over the document it follows,
   * and it is applied again over the server's document when the write conflicts. */
  patch?: AccountSyncSettingPatch;
  rebases?: number;
  /** A patch queued while no server document was known. It is not sent until a read of the
   * server's document succeeds; the patch is then applied over that document and sent as an
   * ordinary revisioned write. A whole value rechained after its parent was lost, with no
   * revision known, waits the same way and is then sent over the revision read. */
  unbased?: boolean;
  /** A stored patch this version cannot apply. It keeps its stored patch and value, is never
   * sent or retried, and holds back nothing queued after it; only discarding removes it. */
  quarantined?: boolean;
  /** The clear generation of its category it was queued under. An adoption drops a change of an
   * adopted category unless it was queued under the generation now held (a change made after
   * the clear); a change without one (queued by an earlier version) is dropped. */
  clearGeneration?: number;
};
/** Fields to set in one settings document. With onlyMissing, fields the document already
 * holds are kept, so the patch can only add fields. `members` edits lists inside the
 * document item by item (see AccountSyncMemberEdit), after `set`; like every patch they are
 * applied over the document a queued entry follows, and again over the server's document
 * when the write conflicts, so concurrent edits of other items are kept. */
export type AccountSyncSettingPatch = {
  set: Record<string, unknown>;
  onlyMissing?: boolean;
  members?: AccountSyncMemberEdit[];
};
/** One membership edit of the list `document[field][list]`, a list of objects identified by
 * a string `id`: `add` appends the item unless the list holds its id, `remove` drops the id.
 * A missing or malformed container or list counts as empty. */
export type AccountSyncMemberEdit =
  | { field: string; list: string; add: { id: string } & Record<string, unknown> }
  | { field: string; list: string; remove: string };
/** The setting value a field patch produces over a stored setting value (null: none stored). */
export function patchSettingValue(
  base: AccountSyncMutation['value'],
  patch: AccountSyncSettingPatch
): { value: Record<string, unknown> } {
  const fields = settingFields(base);
  const value: Record<string, unknown> = patch.onlyMissing
    ? { ...patch.set, ...fields }
    : { ...fields, ...patch.set };
  for (const edit of patch.members ?? []) {
    const stored = value[edit.field];
    const container: Record<string, unknown> = isObject(stored) ? { ...stored } : {};
    const items = Array.isArray(container[edit.list]) ? (container[edit.list] as unknown[]) : [];
    const idOf = (item: unknown) => (isObject(item) ? item.id : undefined);
    container[edit.list] =
      'add' in edit
        ? items.some((item) => idOf(item) === edit.add.id)
          ? items
          : [...items, edit.add]
        : items.filter((item) => idOf(item) !== edit.remove);
    value[edit.field] = container;
  }
  return { value };
}
const isObject = (value: unknown): value is Record<string, unknown> =>
  !!value && typeof value === 'object' && !Array.isArray(value);
const memberName = (value: unknown) =>
  typeof value === 'string' && /^[A-Za-z][A-Za-z0-9_]{0,63}$/.test(value);
const memberID = (value: unknown) =>
  typeof value === 'string' && value.length > 0 && value.length <= 256;
const validMemberEdit = (edit: AccountSyncMemberEdit): boolean =>
  isObject(edit) &&
  memberName(edit.field) &&
  memberName(edit.list) &&
  ('add' in edit
    ? !('remove' in edit) && isObject(edit.add) && memberID(edit.add.id)
    : 'remove' in edit && memberID(edit.remove));
/** A conflicted patch is applied again at most this many times, so it is sent at most
 * MAXIMUM_PATCH_SENDS times before it stays a visible conflict. */
const MAXIMUM_PATCH_SENDS = 8;
const settingFields = (value: AccountSyncMutation['value']): Record<string, unknown> => {
  const stored = value?.value;
  return stored && typeof stored === 'object' && !Array.isArray(stored)
    ? (stored as Record<string, unknown>)
    : {};
};
const validPatch = (patch: AccountSyncSettingPatch | undefined): boolean =>
  !!patch &&
  !!patch.set &&
  typeof patch.set === 'object' &&
  !Array.isArray(patch.set) &&
  (patch.onlyMissing === undefined || typeof patch.onlyMissing === 'boolean') &&
  (patch.members === undefined ||
    (Array.isArray(patch.members) &&
      patch.members.length <= 100 &&
      !patch.onlyMissing &&
      // A field both set and edited by membership could replace the list the edits apply to.
      patch.members.every(
        (edit) =>
          validMemberEdit(edit) && !Object.prototype.hasOwnProperty.call(patch.set, edit.field)
      )));
/** value is canonical only when valueKnown; localValue is an absolute pending
 * intention, including null deletion. Receipt-only acknowledgments require a
 * refresh for canonical timestamps, but retain the revision for offline edits. */
export type AccountSyncSnapshot = {
  target: AccountSyncTarget;
  revision: string;
  value: AccountSyncMutation['value'];
  valueKnown: boolean;
  observedAt: number;
  hasLocalIntent: boolean;
  localValue: AccountSyncMutation['value'];
  needsRefresh: boolean;
};
type Observation = {
  target: AccountSyncTarget;
  revision: string | null;
  value: AccountSyncMutation['value'];
  valueKnown: boolean;
  observedAt: number;
  readID: string | null;
};
type Document = {
  version: 1;
  retired: boolean;
  scope: OfflineScope;
  nextSequence: number;
  lastTime: number;
  entries: AccountSyncEntry[];
  observations: Observation[];
};
const revision = (value: unknown): value is string =>
  typeof value === 'string' && /^v1:[a-f0-9]{32}:[a-f0-9]{64}$/.test(value);
const targetKey = (target: AccountSyncTarget): string =>
  JSON.stringify([target.kind, target.id, target.libraryId ?? '', target.entityKind ?? '']);
function validTarget(target: AccountSyncTarget): boolean {
  const id = /^[A-Za-z0-9][A-Za-z0-9-]{0,63}$/;
  if (!target || typeof target.id !== 'string' || !id.test(target.id)) return false;
  switch (target.kind) {
    case 'resume':
    case 'scene_favorite':
      return (
        typeof target.libraryId === 'string' && id.test(target.libraryId) && !target.entityKind
      );
    case 'entity_favorite':
      return (
        ['performers', 'studios', 'tags'].includes(target.entityKind ?? '') && !target.libraryId
      );
    case 'setting':
      return (
        ['visual', 'preferences'].includes(target.id) && !target.libraryId && !target.entityKind
      );
    case 'playlist':
    case 'history':
      return !target.libraryId && !target.entityKind;
    default:
      return false;
  }
}
function valueCopy(value: AccountSyncMutation['value']): AccountSyncMutation['value'] {
  let encoded: string;
  try {
    encoded = JSON.stringify(value);
  } catch {
    throw new AccountSyncError('invalid');
  }
  if (
    !encoded ||
    new TextEncoder().encode(encoded).length > 256 * 1024 ||
    (value !== null && (typeof value !== 'object' || Array.isArray(value)))
  )
    throw new AccountSyncError('invalid');
  return JSON.parse(encoded);
}

/** Durable server-account intent. Device-only collections must never be enqueued.
 * The transport applies the public revision/idempotency contract; this owner manages
 * ordering, persistent retry/leases and explicit conflicts, never blind last-write-wins.
 */
export class AccountSyncOutbox {
  private readonly scope: OfflineScope;
  private readonly name: string;
  private readonly storage: OfflineDocumentStorage;
  private readonly requests = new Set<AbortController>();
  private retired = false;
  // The send gate's in-memory snapshot of the sidecar: the generations last read or adopted here,
  // the categories the sidecar says are being adopted, and those this instance is adopting now.
  private held: ClearGenerationMap = {};
  private adoptingStored = new Set<AccountSyncCategory>();
  private readonly adoptingHere = new Map<AccountSyncCategory, number>();
  // Categories whose generation an answer failed to report (a receipt without the map, a refusal
  // without a usable one): not sent until the generations are read again.
  private readonly stale = new Set<AccountSyncCategory>();
  private sidecarCache: { revision: number; sidecar: Sidecar } | null = null;
  private readonly clearedListeners = new Set<AccountSyncClearedListener>();
  constructor(scope: OfflineScope, storage: OfflineDocumentStorage) {
    try {
      this.scope = canonicalOfflineScope(scope);
    } catch {
      throw new AccountSyncError('invalid');
    }
    this.name = JSON.stringify([this.scope.server, this.scope.environment, this.scope.account]);
    this.storage = storage;
  }
  /** Calls `listener` whenever an adoption here changed categories or dropped queued changes
   * (a 409 user_data_erased, a refresh, adoptClearGenerations, or an unfinished adoption this
   * instance finished). Returns the unsubscribe. */
  onCleared(listener: AccountSyncClearedListener): () => void {
    this.clearedListeners.add(listener);
    return () => {
      this.clearedListeners.delete(listener);
    };
  }
  /** Categories not sent until their generations are read again (GET /api/v1/user-data) and
   * adopted: an answer that should have reported them did not. */
  staleClearGenerations(): AccountSyncCategory[] {
    return ACCOUNT_SYNC_CATEGORIES.filter((category) => this.stale.has(category));
  }
  /** The generations the journal holds (its sidecar), after finishing any unfinished adoption. */
  async clearGenerations(): Promise<ClearGenerationMap> {
    this.open();
    const { sidecar } = await this.settledSidecar();
    return { ...sidecar.generations };
  }
  /**
   * Adopts generations learned from an answer (each category greater than the one held, or not
   * held yet) or, with `refused`, from a 409 user_data_erased (that category whatever its value).
   * Every changed category's queued changes, in every state, and the server values its
   * observations remember are dropped; nothing of another category is touched. The sidecar is
   * written first (generations, and the categories being adopted), then the journal, then the
   * sidecar again: an adoption interrupted in between is finished by the next open.
   */
  async adoptClearGenerations(
    learned: ClearGenerationMap,
    refused?: AccountSyncCategory
  ): Promise<AccountSyncAdoption> {
    const adoption = await this.adopt(learned, refused);
    this.announce(adoption);
    return adoption;
  }
  async enqueue(
    target: AccountSyncTarget,
    value: AccountSyncMutation['value'],
    observedRevision: string | null,
    authority: AccountSyncAuthority,
    now: number,
    clearGeneration: number,
    admission?: AccountSyncAdmission
  ): Promise<string> {
    this.admit(authority, now);
    if (
      !authority.serverStorage ||
      !validTarget(target) ||
      (observedRevision !== null && !revision(observedRevision))
    )
      throw new AccountSyncError('denied');
    if (!validClearGeneration(clearGeneration)) throw new AccountSyncError('invalid');
    const input = valueCopy(value);
    const id = offlineOperationID();
    await this.learnToken(target, clearGeneration);
    return this.mutate(now, (document, sidecar) => {
      this.admitQueued(sidecar, target, id, clearGeneration, admission);
      const key = targetKey(target);
      // A whole value queued after field patches would be replayed as-is when they rebase, over
      // a document it was not computed from. Field patches and whole values never interleave.
      if (document.entries.some((entry) => targetKey(entry.target) === key && entry.patch))
        throw new AccountSyncError('invalid');
      const observation = this.observe(document, target, now);
      const base = observedRevision ?? observation.revision;
      const siblings = document.entries
        .filter((entry) => targetKey(entry.target) === key)
        .sort((a, b) => a.sequence - b.sequence);
      const tail = siblings.at(-1);
      if (!tail && !revision(base)) throw new AccountSyncError('unobserved');
      observation.readID = null;
      if (!tail && observedRevision !== null && observation.revision !== observedRevision) {
        observation.revision = observedRevision;
        observation.value = null;
        observation.valueKnown = false;
      }
      let predecessor = tail?.id ?? null;
      let expectedRevision: string | null = tail ? null : base;
      // Unsent progress snapshots can collapse to the user's latest absolute
      // intent. Once an operation may have reached the server, its ID is immutable.
      if (target.kind === 'resume' && tail?.state === 'pending' && tail.attempts === 0) {
        document.entries = document.entries.filter((entry) => entry.id !== tail.id);
        predecessor = tail.predecessor;
        expectedRevision = tail.expectedRevision;
      }
      if (document.entries.length >= 1000 || document.nextSequence >= Number.MAX_SAFE_INTEGER)
        throw new AccountSyncError('capacity');
      document.entries.push({
        id,
        target: { ...target },
        value: input,
        expectedRevision,
        predecessor,
        sequence: document.nextSequence++,
        createdAt: now,
        attempts: 0,
        nextAttemptAt: now,
        state: 'pending',
        leaseOwner: null,
        leaseUntil: 0,
        clearGeneration,
      });
      return id;
    });
  }
  /** Queues a field patch to a settings document. Its value is computed in the same
   * journal write that orders it, over the latest queued intent or else the observed
   * server document, so no concurrent edit of this browser can be dropped. Without a
   * known document the patch is still kept, unbased: flush holds it until a refresh of
   * the document succeeds, which applies it over the document read. A conflict applies the patch again over the server's
   * document instead of overwriting it. Resolves null, queuing nothing, for an
   * only-missing patch whose fields the known document already holds. Resolves the entry's
   * operation ID and its sequence, which it keeps when a conflict gives it a new ID. A patch
   * is refused while a whole value of the document is queued: they never interleave. */
  async enqueuePatch(
    target: AccountSyncTarget,
    patch: AccountSyncSettingPatch,
    authority: AccountSyncAuthority,
    now: number,
    clearGeneration: number,
    admission?: AccountSyncAdmission
  ): Promise<{ id: string; sequence: number } | null> {
    this.admit(authority, now);
    if (
      !authority.serverStorage ||
      !validTarget(target) ||
      target.kind !== 'setting' ||
      !validPatch(patch)
    )
      throw new AccountSyncError('denied');
    if (!validClearGeneration(clearGeneration)) throw new AccountSyncError('invalid');
    const fields = valueCopy(patch.set) as Record<string, unknown>;
    const id = offlineOperationID();
    await this.learnToken(target, clearGeneration);
    return this.mutate(now, (document, sidecar) => {
      this.admitQueued(sidecar, target, id, clearGeneration, admission);
      const observation = this.observe(document, target, now);
      const queued = document.entries
        .filter((entry) => targetKey(entry.target) === targetKey(target) && !entry.quarantined)
        .sort((a, b) => a.sequence - b.sequence);
      if (queued.some((entry) => !entry.patch)) throw new AccountSyncError('invalid');
      const tail = queued.at(-1);
      const known = !!tail || (observation.valueKnown && revision(observation.revision));
      const base = tail ? tail.value : known ? observation.value : null;
      const stored: AccountSyncSettingPatch = {
        set: fields,
        ...(patch.onlyMissing ? { onlyMissing: true } : {}),
        ...(patch.members?.length
          ? { members: valueCopy({ members: patch.members })!.members as AccountSyncMemberEdit[] }
          : {}),
      };
      if (
        stored.onlyMissing &&
        known &&
        Object.keys(fields).every((key) => key in settingFields(base))
      )
        return null;
      const value = valueCopy(patchSettingValue(base, stored));
      observation.readID = null;
      if (document.entries.length >= 1000 || document.nextSequence >= Number.MAX_SAFE_INTEGER)
        throw new AccountSyncError('capacity');
      const sequence = document.nextSequence++;
      document.entries.push({
        id,
        target: { ...target },
        value,
        expectedRevision: tail || !known ? null : observation.revision,
        predecessor: tail?.id ?? null,
        sequence,
        createdAt: now,
        attempts: 0,
        nextAttemptAt: now,
        state: 'pending',
        leaseOwner: null,
        leaseUntil: 0,
        patch: stored,
        ...(known ? {} : { unbased: true }),
        clearGeneration,
      });
      return { id, sequence };
    });
  }
  /** Refreshes one canonical resource using the generated read endpoint. A
   * persistent read ticket prevents late or competing reads replacing edits: a read
   * whose ticket was taken resolves null. A read that lands applies any unbased patch
   * of the document over what it read. */
  async refresh(
    target: AccountSyncTarget,
    transport: (target: AccountSyncTarget, signal: AbortSignal) => Promise<AccountSyncResult>,
    authority: () => AccountSyncAuthority,
    clock: () => number = Date.now
  ): Promise<AccountSyncSnapshot | null> {
    const now = clock();
    this.admit(authority(), now);
    if (!authority().serverStorage || !validTarget(target)) throw new AccountSyncError('denied');
    const readID = offlineOperationID();
    // Registered before any await, so a retirement during the ticket write aborts this read.
    const controller = new AbortController();
    this.requests.add(controller);
    let result: AccountSyncResult;
    try {
      await this.mutate(now, (document) => {
        this.observe(document, target, now).readID = readID;
      });
      this.admit(authority(), clock());
      if (controller.signal.aborted) throw new AccountSyncError('closed');
      result = await transport({ ...target }, controller.signal);
    } finally {
      this.requests.delete(controller);
    }
    const completedAt = clock();
    this.admit(authority(), completedAt);
    if (!authority().serverStorage) throw new AccountSyncError('denied');
    if (
      !result ||
      result.status !== 'read' ||
      !revision(result.revision) ||
      !Object.prototype.hasOwnProperty.call(result, 'value')
    )
      throw new AccountSyncTransportError('invalid');
    const value = valueCopy(result.value ?? null);
    // The read's generations are adopted first: a category another device cleared drops its
    // queued changes and remembered server values before this read is recorded.
    const learned = clearGenerationsOf(result.clearGenerations);
    const category = accountSyncCategory(target);
    // A read that does not name its category's generation cannot be placed before or after a
    // clear: it is not kept.
    if (!learned || learned[category] === undefined) throw new AccountSyncTransportError('invalid');
    // Only something new is adopted, so a read that teaches nothing records itself at once.
    const adoption = this.teaches(learned) ? await this.adoptClearGenerations(learned) : null;
    return this.mutate(completedAt, (document, sidecar) => {
      // A read made under another generation than the one held now (a clear it predates) is not
      // an observation of the current document.
      if (sidecar.generations[category] !== learned[category]) return null;
      let observation = document.observations.find(
        (item) => targetKey(item.target) === targetKey(target)
      );
      // This read's own adoption dropped its ticket with the category's observations. The read
      // was made under the generation now held, so it is still an observation of the document,
      // unless something of the document was observed or queued since.
      if (
        !observation &&
        adoption?.changed.includes(category) &&
        !document.entries.some((item) => targetKey(item.target) === targetKey(target))
      ) {
        observation = this.observe(document, target, completedAt);
        observation.readID = readID;
      }
      // A later read, write or edit took the ticket: this answer may be older than what the
      // journal already knows, so it is not an observation of the current document.
      if (observation?.readID !== readID) return null;
      observation.revision = result.revision;
      observation.value = value;
      observation.valueKnown = true;
      observation.observedAt = completedAt;
      observation.readID = null;
      for (const entry of document.entries.filter(
        (item) => targetKey(item.target) === targetKey(target) && item.unbased
      )) {
        if (entry.patch) this.rebase(document, entry, result.revision, value, completedAt, false);
        // A whole value replaces the document: it needs only the revision it replaces.
        else {
          entry.expectedRevision = result.revision;
          delete entry.unbased;
        }
      }
      return this.project(document, target);
    });
  }
  /** The documents an unbased patch waits for: refresh each before flushing. */
  async awaitingRead(authority: AccountSyncAuthority, now: number): Promise<AccountSyncTarget[]> {
    this.admit(authority, now);
    if (!authority.serverStorage) throw new AccountSyncError('denied');
    return this.mutate(now, (document) =>
      structuredClone(document.entries.filter((item) => item.unbased).map((item) => item.target))
    );
  }
  /** No network/capability probe is needed for an admitted local snapshot. */
  async snapshot(
    target: AccountSyncTarget,
    authority: AccountSyncAuthority,
    now: number
  ): Promise<AccountSyncSnapshot | null> {
    this.admit(authority, now);
    if (!authority.serverStorage || !validTarget(target)) throw new AccountSyncError('denied');
    return this.mutate(now, (document) => this.project(document, target));
  }
  /** Drops this operation and later dependent whole-value intent. Later field patches
   * are independent intent: they stay, applied over what came before the dropped one.
   * Attempted writes may have committed remotely; a subsequent edit must refresh their
   * canonical state, and the patches kept are then applied over the server's document. */
  async discard(id: string, authority: AccountSyncAuthority, now: number): Promise<void> {
    this.admit(authority, now);
    if (!authority.serverStorage) throw new AccountSyncError('denied');
    await this.mutate(now, (document) => {
      const entry = document.entries.find((item) => item.id === id);
      if (!entry || entry.state === 'sending') throw new AccountSyncError('invalid');
      if (entry.quarantined) {
        document.entries = document.entries.filter((item) => item !== entry);
        this.relink(document, now);
        return;
      }
      const later = this.after(document, entry).filter((item) => !item.quarantined);
      const kept = later.filter((item) => item.patch);
      document.entries = document.entries.filter(
        (item) => item !== entry && !(later.includes(item) && !item.patch)
      );
      const observation = this.observe(document, entry.target, now);
      if (entry.attempts > 0) {
        observation.revision = null;
        observation.value = null;
        observation.valueKnown = false;
        observation.readID = null;
      }
      const parent = entry.predecessor
        ? (document.entries.find((item) => item.id === entry.predecessor) ?? null)
        : null;
      this.rechain(
        kept,
        parent,
        observation.valueKnown && revision(observation.revision)
          ? { revision: observation.revision, value: observation.value }
          : null
      );
    });
  }
  /** The entries of the same target queued after this one, in order. */
  private after(document: Document, entry: AccountSyncEntry): AccountSyncEntry[] {
    return document.entries
      .filter(
        (item) =>
          targetKey(item.target) === targetKey(entry.target) && item.sequence > entry.sequence
      )
      .sort((a, b) => a.sequence - b.sequence);
  }
  /** Chains kept patches after a parent entry, or else over a known server document (or
   * unbased), recomputing each value over the one before it. */
  /** Takes an unappliable stored patch out of its chain without changing it: the patches
   * queued after it are chained over what it followed (or wait for a read when that may
   * have reached the server), so they proceed. */
  private quarantine(document: Document, entry: AccountSyncEntry, now: number): void {
    // A quarantined change that may have reached the server leaves nothing it followed known.
    if (entry.attempts > 0) {
      const observation = this.observe(document, entry.target, now);
      observation.revision = null;
      observation.value = null;
      observation.valueKnown = false;
      observation.readID = null;
    }
    entry.quarantined = true;
    entry.state = 'blocked';
    entry.failure = 'invalid';
    entry.leaseOwner = null;
    entry.leaseUntil = 0;
    delete entry.unbased;
    delete entry.rebases;
  }
  /** Repairs every chain broken by a quarantined or removed change: each change that follows
   * one is chained, with all changes queued after it, over the nearest earlier change that is
   * not quarantined, or else over the known document (or waits for a read). */
  private relink(document: Document, now: number): void {
    const byID = new Map(document.entries.map((item) => [item.id, item]));
    const broken = document.entries
      .filter(
        (item) =>
          !item.quarantined &&
          item.predecessor &&
          (!byID.get(item.predecessor) || byID.get(item.predecessor)!.quarantined)
      )
      .sort((a, b) => a.sequence - b.sequence);
    const repaired = new Set<string>();
    for (const first of broken) {
      const key = targetKey(first.target);
      if (repaired.has(key)) continue;
      repaired.add(key);
      const same = document.entries
        .filter((item) => targetKey(item.target) === key)
        .sort((a, b) => a.sequence - b.sequence);
      const parent =
        same.filter((item) => !item.quarantined && item.sequence < first.sequence).at(-1) ?? null;
      // Every change that is not quarantined follows, whole values as well as field patches.
      const kept = same.filter(
        (item) =>
          !item.quarantined &&
          item.sequence >= first.sequence &&
          (!item.patch || validPatch(item.patch))
      );
      const observation = this.observe(document, first.target, now);
      const known = !parent && revision(observation.revision) ? observation.revision : null;
      this.rechain(
        kept,
        parent,
        known && observation.valueKnown ? { revision: known, value: observation.value } : null,
        known
      );
    }
    for (const item of document.entries)
      if (item.quarantined) {
        item.predecessor = null;
        item.expectedRevision = null;
      }
  }
  /** Chains changes after a parent entry, or else over the server's document: a field patch is
   * recomputed over the value before it and needs that document's value, while a whole value
   * replaces the document and needs only its revision (`wholeBase`). Without one the first
   * change waits for a read (unbased). */
  private rechain(
    kept: AccountSyncEntry[],
    parent: AccountSyncEntry | null,
    base: { revision: string; value: AccountSyncMutation['value'] } | null,
    wholeBase: string | null = base?.revision ?? null
  ): void {
    let previous = parent ? parent.value : (base?.value ?? null);
    let predecessor = parent?.id ?? null;
    for (const item of kept) {
      const based = item.patch ? (base?.revision ?? null) : wholeBase;
      item.predecessor = predecessor;
      item.expectedRevision = predecessor ? null : based;
      if (predecessor || based) delete item.unbased;
      else item.unbased = true;
      if (item.patch) item.value = valueCopy(patchSettingValue(previous, item.patch));
      previous = item.value;
      predecessor = item.id;
    }
  }
  /** Applies a conflicted patch entry again over the server's document under a new
   * operation identity, and recomputes the patches queued after it. */
  private rebase(
    document: Document,
    entry: AccountSyncEntry,
    remoteRevision: string,
    remoteValue: AccountSyncMutation['value'],
    now: number,
    counted = true
  ): void {
    const replacement = offlineOperationID();
    for (const child of document.entries)
      if (child.predecessor === entry.id) child.predecessor = replacement;
    entry.id = replacement;
    entry.expectedRevision = remoteRevision;
    entry.value = valueCopy(patchSettingValue(remoteValue, entry.patch!));
    entry.state = 'pending';
    entry.nextAttemptAt = now;
    entry.leaseOwner = null;
    entry.leaseUntil = 0;
    entry.rebases = counted ? (entry.rebases ?? 0) + 1 : (entry.rebases ?? 0);
    delete entry.remoteRevision;
    delete entry.remoteValue;
    delete entry.failure;
    delete entry.unbased;
    let previous = entry.value;
    for (const later of document.entries
      .filter(
        (item) =>
          targetKey(item.target) === targetKey(entry.target) && item.sequence > entry.sequence
      )
      .sort((a, b) => a.sequence - b.sequence)) {
      if (later.quarantined) continue;
      if (later.patch) later.value = valueCopy(patchSettingValue(previous, later.patch));
      previous = later.value;
    }
  }
  private observe(document: Document, target: AccountSyncTarget, now: number): Observation {
    let observation = document.observations.find(
      (item) => targetKey(item.target) === targetKey(target)
    );
    if (!observation) {
      observation = {
        target: { ...target },
        revision:
          document.entries.find(
            (item) =>
              targetKey(item.target) === targetKey(target) && item.expectedRevision && !item.unbased
          )?.expectedRevision ?? null,
        value: null,
        valueKnown: false,
        observedAt: now,
        readID: null,
      };
      document.observations.push(observation);
    }
    return observation;
  }
  private project(document: Document, target: AccountSyncTarget): AccountSyncSnapshot | null {
    const observation = document.observations.find(
      (item) => targetKey(item.target) === targetKey(target)
    );
    if (!observation?.revision) return null;
    const tail = document.entries
      .filter((item) => targetKey(item.target) === targetKey(target) && !item.quarantined)
      .sort((a, b) => b.sequence - a.sequence)[0];
    return structuredClone({
      target: observation.target,
      revision: observation.revision,
      value: observation.value,
      valueKnown: observation.valueKnown,
      observedAt: observation.observedAt,
      hasLocalIntent: !!tail,
      localValue: tail?.value ?? null,
      needsRefresh: !observation.valueKnown,
    });
  }
  async pending(authority: AccountSyncAuthority, now: number): Promise<AccountSyncEntry[]> {
    this.admit(authority, now);
    if (!authority.serverStorage) throw new AccountSyncError('denied');
    return this.mutate(now, (document) =>
      structuredClone(document.entries).sort((a, b) => a.sequence - b.sequence)
    );
  }
  async retry(id: string, authority: AccountSyncAuthority, now: number): Promise<void> {
    this.admit(authority, now);
    if (!authority.serverStorage) throw new AccountSyncError('denied');
    await this.mutate(now, (document) => {
      const entry = document.entries.find((entry) => entry.id === id);
      if (!entry || entry.quarantined || !['pending', 'blocked'].includes(entry.state))
        throw new AccountSyncError('invalid');
      entry.state = 'pending';
      entry.nextAttemptAt = now;
      delete entry.failure;
    });
  }
  async resolve(
    id: string,
    choice: 'keepLocal' | 'useServer',
    authority: AccountSyncAuthority,
    now: number
  ): Promise<void> {
    this.admit(authority, now);
    if (!authority.serverStorage) throw new AccountSyncError('denied');
    await this.mutate(now, (document) => {
      const entry = document.entries.find((entry) => entry.id === id);
      if (!entry || entry.state !== 'conflict' || !revision(entry.remoteRevision))
        throw new AccountSyncError('invalid');
      if (choice === 'useServer') {
        const observation = this.observe(document, entry.target, now);
        observation.revision = entry.remoteRevision;
        observation.value = valueCopy(entry.remoteValue ?? null);
        observation.valueKnown = true;
        observation.observedAt = now;
        observation.readID = null;
        // The server's document replaces this change and later whole-value intent. Later
        // field patches are independent intent: they stay, applied over the server's document.
        const later = this.after(document, entry).filter((item) => !item.quarantined);
        const kept = later.filter((item) => item.patch);
        document.entries = document.entries.filter(
          (other) => other !== entry && !(later.includes(other) && !other.patch)
        );
        this.rechain(kept, null, { revision: entry.remoteRevision, value: observation.value });
        return;
      }
      if (choice !== 'keepLocal') throw new AccountSyncError('invalid');
      // Keeping the local version starts a fresh run of at most MAXIMUM_PATCH_SENDS sends.
      if (entry.patch) {
        entry.rebases = 0;
        this.rebase(document, entry, entry.remoteRevision, entry.remoteValue ?? null, now, false);
        return;
      }
      const replacement = offlineOperationID();
      for (const child of document.entries)
        if (child.predecessor === entry.id) child.predecessor = replacement;
      entry.id = replacement;
      entry.expectedRevision = entry.remoteRevision;
      entry.state = 'pending';
      entry.createdAt = now;
      entry.attempts = 0;
      entry.nextAttemptAt = now;
      entry.leaseOwner = null;
      entry.leaseUntil = 0;
      delete entry.remoteRevision;
      delete entry.remoteValue;
      delete entry.failure;
    });
  }
  /**
   * Sends queued changes in order. Each flush uses the sidecar it read: a category being adopted
   * is skipped, and so is a change `admission` refuses at claim (it stays pending). Each mutation
   * carries its category's generation. The transport gets a send gate it must evaluate
   * immediately before fetch, with no await in between; the gate combines `admission` (send),
   * "the category's generation is unchanged" and "the outbox is not retired". A refused gate
   * withholds the change: it is released unsent, its attempt returned and no backoff, and skipped
   * for this flush. A 409 user_data_erased (AccountSyncClearedError) adopts the refusal, drops
   * the change and every change of a changed category, and the flush carries on.
   */
  async flush(
    transport: (
      input: AccountSyncMutation,
      signal: AbortSignal,
      gate: AccountSyncSendGate
    ) => Promise<AccountSyncResult>,
    authority: () => AccountSyncAuthority,
    clock: () => number = Date.now,
    maximum = 100,
    admission?: AccountSyncAdmission
  ): Promise<number> {
    if (!Number.isSafeInteger(maximum) || maximum < 1 || maximum > 1000)
      throw new AccountSyncError('invalid');
    let applied = 0;
    // Changes withheld or refused at claim in this flush: they are not claimed again by it.
    const skipped = new Set<string>();
    for (let count = 0; count < maximum; count++) {
      const now = clock();
      const current = authority();
      this.admit(current, now);
      if (!current.serverStorage) return applied;
      // Registered before the claim's await, so a retirement during the claim aborts the send.
      const controller = new AbortController();
      this.requests.add(controller);
      let claim: {
        entry: AccountSyncEntry;
        category: AccountSyncCategory;
        generation: number;
      } | null;
      const refusedAtClaim = new Set<string>();
      try {
        claim = await this.mutate(now, (document, sidecar) => {
          refusedAtClaim.clear();
          for (const item of document.entries)
            if (
              now - item.createdAt >= 7 * 86_400_000 &&
              item.state !== 'sending' &&
              !item.quarantined
            )
              item.state = 'expired';
          const candidates = document.entries
            .filter(
              (item) =>
                !item.predecessor &&
                !item.unbased &&
                item.nextAttemptAt <= now &&
                !skipped.has(item.id) &&
                (item.state === 'pending' || (item.state === 'sending' && item.leaseUntil <= now))
            )
            .sort((a, b) => a.sequence - b.sequence);
          for (const item of candidates) {
            if (now - item.createdAt >= 7 * 86_400_000) {
              item.state = 'expired';
              return null;
            }
            const category = accountSyncCategory(item.target);
            const generation = sidecar.generations[category];
            if (
              sidecar.adopting.includes(category) ||
              generation === undefined ||
              this.stale.has(category)
            )
              continue;
            if (
              admission &&
              !admission({
                phase: 'claim',
                target: { ...item.target },
                category,
                operationId: item.id,
                clearGeneration: generation,
              })
            ) {
              refusedAtClaim.add(item.id);
              continue;
            }
            this.observe(document, item.target, now).readID = null;
            item.state = 'sending';
            item.leaseOwner = offlineOperationID();
            item.leaseUntil = now + 30_000;
            item.attempts++;
            return { entry: structuredClone(item), category, generation };
          }
          return null;
        });
      } catch (error) {
        this.requests.delete(controller);
        throw error;
      }
      for (const id of refusedAtClaim) skipped.add(id);
      if (!claim) {
        this.requests.delete(controller);
        return applied;
      }
      const { entry, category, generation } = claim;
      // The account may have retired, or lost its authority, while the claim was written: no
      // request starts then (the claimed lease expires; retirement clears the journal).
      try {
        this.open();
        const claimed = authority();
        this.admit(claimed, clock());
        if (controller.signal.aborted) throw new AccountSyncError('closed');
        if (!claimed.serverStorage) {
          this.requests.delete(controller);
          return applied;
        }
      } catch (error) {
        this.requests.delete(controller);
        throw error;
      }
      let withheld = false;
      const gate: AccountSyncSendGate = Object.assign(
        () => {
          const open =
            !this.retired &&
            !controller.signal.aborted &&
            this.held[category] === generation &&
            !this.adoptingStored.has(category) &&
            !this.adoptingHere.has(category) &&
            !this.stale.has(category) &&
            (!admission ||
              admission({
                phase: 'send',
                target: { ...entry.target },
                category,
                operationId: entry.id,
                clearGeneration: generation,
              }));
          if (!open) withheld = true;
          return open;
        },
        { revalidate: () => this.revalidate() }
      );
      let result: AccountSyncResult | null = null;
      let failure: AccountSyncTransportError | null = null;
      let cleared: AccountSyncClearedError | null = null;
      try {
        const input: AccountSyncMutation = {
          target: entry.target,
          clearGeneration: generation,
          operationId: entry.id,
          expectedRevision: entry.expectedRevision!,
          value: entry.value,
        };
        // The gate runs here as well, over the shared sidecar read last, in the step that calls
        // the transport.
        await gate.revalidate();
        if (!gate()) throw new AccountSyncWithheldError();
        result = await transport(input, controller.signal, gate);
        if (withheld) throw new AccountSyncWithheldError();
        if (
          !result ||
          !revision(result.revision) ||
          !['applied', 'conflict'].includes(result.status) ||
          (result.status === 'conflict' && !Object.prototype.hasOwnProperty.call(result, 'value'))
        )
          throw new AccountSyncTransportError('invalid');
      } catch (error) {
        if (error instanceof AccountSyncClearedError && !withheld) {
          // A refusal whose map does not report its category says nothing to adopt: the change
          // waits, and its category is not sent, until the generations are read again.
          const named = isAccountSyncCategory(error.category) ? error.category : category;
          if (clearGenerationsOf(error.generations)?.[named] !== undefined) cleared = error;
          else {
            this.stale.add(named);
            failure = new AccountSyncTransportError('server');
          }
        } else
          failure =
            error instanceof AccountSyncTransportError
              ? error
              : new AccountSyncTransportError('network');
      } finally {
        this.requests.delete(controller);
      }
      // A receipt or conflict must report its category's generation: one that does not is not
      // recorded, and its category is not sent until the generations are read again.
      if (
        result &&
        !failure &&
        !cleared &&
        clearGenerationsOf(result.clearGenerations)?.[category] === undefined
      ) {
        this.stale.add(category);
        failure = new AccountSyncTransportError('server');
        result = null;
      }
      // No response can publish into a retired account or through a lost policy.
      const completedAt = clock();
      const latestAuthority = authority();
      this.admit(latestAuthority, completedAt);
      if (!latestAuthority.serverStorage) return applied;
      if (withheld) {
        // Not sent: released as it was before the claim, and skipped for the rest of this flush.
        await this.mutate(completedAt, (document) => {
          const item = document.entries.find((item) => item.id === entry.id);
          if (!item || item.state !== 'sending' || item.leaseOwner !== entry.leaseOwner) return;
          item.state = 'pending';
          item.leaseOwner = null;
          item.leaseUntil = 0;
          item.attempts = Math.max(0, item.attempts - 1);
        });
        skipped.add(entry.id);
        continue;
      }
      if (cleared) {
        // Core refused the write for a clear: adopt the refusal (dropping every change of a
        // changed category), and drop this write even when nothing changed.
        const adoption = await this.adopt(
          clearGenerationsOf(cleared.generations)!,
          isAccountSyncCategory(cleared.category) ? cleared.category : category
        );
        const own = await this.mutate(completedAt, (document) => {
          const item = document.entries.find(
            (item) => item.id === entry.id && item.leaseOwner === entry.leaseOwner
          );
          if (!item) return null;
          document.entries = document.entries.filter((other) => other !== item);
          this.relink(document, completedAt);
          return structuredClone(item);
        });
        if (own) adoption.dropped.push(own);
        this.announce(adoption);
        continue;
      }
      const acknowledged = await this.mutate(completedAt, (document) => {
        const item = document.entries.find((item) => item.id === entry.id);
        if (!item || item.state !== 'sending' || item.leaseOwner !== entry.leaseOwner) return false;
        item.leaseOwner = null;
        item.leaseUntil = 0;
        if (failure) {
          item.failure = failure.code;
          item.state = ['network', 'server'].includes(failure.code) ? 'pending' : 'blocked';
          const backoff = Math.min(300_000, 1000 * 2 ** Math.min(item.attempts, 8));
          const retryAfter = Number.isFinite(failure.retryAfterMs)
            ? Math.max(0, Math.min(86_400_000, failure.retryAfterMs))
            : 0;
          item.nextAttemptAt = completedAt + Math.max(backoff, retryAfter);
          return false;
        }
        const observation = this.observe(document, item.target, completedAt);
        observation.readID = null;
        observation.revision = result!.revision;
        observation.observedAt = completedAt;
        // An applied patch wrote exactly its value, so that value stays the known document
        // under the receipt's revision; a read sent before it can no longer replace it.
        observation.valueKnown = result!.status === 'conflict' || !!item.patch;
        observation.value =
          result!.status === 'conflict'
            ? valueCopy(result!.value ?? null)
            : item.patch
              ? valueCopy(item.value)
              : null;
        if (
          result!.status === 'conflict' &&
          item.patch &&
          (item.rebases ?? 0) < MAXIMUM_PATCH_SENDS - 1
        ) {
          this.rebase(document, item, result!.revision, result!.value ?? null, completedAt);
          return false;
        }
        if (result!.status === 'conflict') {
          item.state = 'conflict';
          item.remoteRevision = result!.revision;
          item.remoteValue = valueCopy(result!.value ?? null);
          return false;
        }
        for (const child of document.entries)
          if (child.predecessor === item.id) {
            child.predecessor = null;
            child.expectedRevision = result!.revision;
            delete child.unbased;
          }
        document.entries = document.entries.filter((other) => other.id !== item.id);
        return true;
      });
      if (acknowledged) applied++;
      if (failure && ['authentication', 'permission', 'upgrade'].includes(failure.code))
        return applied;
      // A receipt or conflict reports the account's generations: greater ones are adopted.
      const learned = result && !failure ? clearGenerationsOf(result.clearGenerations) : null;
      if (learned && this.teaches(learned)) await this.adoptClearGenerations(learned);
    }
    return applied;
  }
  async clear(): Promise<void> {
    this.open();
    for (const request of this.requests) request.abort();
    await this.mutate(undefined, (document) => {
      document.entries = [];
      document.observations = [];
    });
  }
  /** @internal */
  retire(): void {
    this.retired = true;
    for (const request of this.requests) request.abort();
  }
  async close(): Promise<void> {
    this.retire();
    await this.mutate(
      undefined,
      (document) => {
        document.entries = [];
        document.observations = [];
        document.retired = true;
      },
      true
    );
  }
  private open(): void {
    if (this.retired) throw new AccountSyncError('closed');
  }
  private admit(authority: AccountSyncAuthority, now: number): void {
    this.open();
    if (!Number.isSafeInteger(now) || now < 0) throw new AccountSyncError('clock');
    const policy = authority?.policy;
    const expiresAt = Date.parse(policy?.expiresAt);
    if (
      policy?.version !== 'v1' ||
      policy.environment !== this.scope.environment ||
      !Number.isFinite(expiresAt) ||
      expiresAt <= now ||
      !Number.isInteger(policy.revision) ||
      policy.revision < 0 ||
      !Number.isSafeInteger(policy.cacheTtlSeconds) ||
      policy.cacheTtlSeconds < 1 ||
      policy.cacheTtlSeconds > 300 ||
      policy.rules?.offlineStorageAllowed !== true
    )
      throw new AccountSyncError('denied');
  }
  /** Learns a change's token for a category the sidecar does not hold yet (no change, nothing dropped). */
  private async learnToken(target: AccountSyncTarget, clearGeneration: number): Promise<void> {
    const category = accountSyncCategory(target);
    const { sidecar } = await this.settledSidecar();
    if (sidecar.generations[category] === undefined)
      await this.adoptClearGenerations({ [category]: clearGeneration });
  }
  /** Inside the journal mutation that queues a change: its token must be its category's
   * generation, the category must not be being adopted, and the admission must accept it. */
  private admitQueued(
    sidecar: Sidecar,
    target: AccountSyncTarget,
    id: string,
    clearGeneration: number,
    admission?: AccountSyncAdmission
  ): void {
    const category = accountSyncCategory(target);
    if (sidecar.adopting.includes(category) || sidecar.generations[category] !== clearGeneration)
      throw new AccountSyncError('cleared');
    if (
      admission &&
      !admission({
        phase: 'enqueue',
        target: { ...target },
        category,
        operationId: id,
        clearGeneration,
      })
    )
      throw new AccountSyncError('refused');
  }
  private async adopt(
    learned: ClearGenerationMap,
    refused?: AccountSyncCategory
  ): Promise<AccountSyncAdoption> {
    this.open();
    if (refused !== undefined && !isAccountSyncCategory(refused))
      throw new AccountSyncError('invalid');
    const clean = clearGenerationsOf(learned);
    if (!clean) throw new AccountSyncError('invalid');
    // A category the answer reports is known again.
    for (const category of ACCOUNT_SYNC_CATEGORIES)
      if (clean[category] !== undefined) this.stale.delete(category);
    const marked: AccountSyncCategory[] = [];
    try {
      for (let attempt = 0; attempt < 32; attempt++) {
        const { revision: stored, sidecar } = await this.settledSidecar();
        const { generations, changed } = adoptedClearGenerations(
          sidecar.generations,
          clean,
          refused
        );
        if (ACCOUNT_SYNC_CATEGORIES.every((key) => generations[key] === sidecar.generations[key]))
          return { changed: [], generations, dropped: [] };
        // The gate refuses a changed category from now on, before the sidecar says so.
        for (const category of changed)
          if (!marked.includes(category)) {
            marked.push(category);
            this.adoptingHere.set(category, (this.adoptingHere.get(category) ?? 0) + 1);
          }
        const next: Sidecar = { version: 1, generations, adopting: changed };
        if (!(await this.replaceSidecar(stored, next))) continue;
        this.remember(next);
        const dropped = changed.length ? (await this.finishAdoption()).dropped : [];
        return { changed, generations, dropped };
      }
      throw new AccountSyncError('contention');
    } finally {
      for (const category of marked) {
        const count = (this.adoptingHere.get(category) ?? 1) - 1;
        if (count > 0) this.adoptingHere.set(category, count);
        else this.adoptingHere.delete(category);
      }
    }
  }
  private announce(adoption: {
    changed: AccountSyncCategory[];
    generations: ClearGenerationMap;
    dropped: AccountSyncEntry[];
  }): void {
    if (!adoption.changed.length && !adoption.dropped.length) return;
    const changes: ClearGenerationMap = {};
    for (const category of adoption.changed)
      if (adoption.generations[category] !== undefined)
        changes[category] = adoption.generations[category];
    for (const listener of [...this.clearedListeners]) {
      try {
        listener({ ...changes }, structuredClone(adoption.dropped));
      } catch {
        /* A listener never stops the journal. */
      }
    }
  }
  /** Whether an answer's generations hold a category greater than (or unknown to) the ones last
   * read here: only then does adopting them change anything. */
  private teaches(learned: ClearGenerationMap): boolean {
    return ACCOUNT_SYNC_CATEGORIES.some(
      (key) =>
        learned[key] !== undefined &&
        (this.held[key] === undefined || learned[key]! > this.held[key]!)
    );
  }
  private remember(sidecar: Sidecar): void {
    this.held = { ...sidecar.generations };
    this.adoptingStored = new Set(sidecar.adopting);
  }
  /** Re-reads the shared sidecar into the send gate's snapshot (parsed again only when its
   * revision moved). */
  private async revalidate(): Promise<void> {
    const side = await this.readSidecar();
    if (side.sidecar) this.remember(side.sidecar);
  }
  private async readSidecar(): Promise<{ revision: number; sidecar: Sidecar | null }> {
    const stored = await this.storage.read(this.name, SIDECAR);
    if (!Number.isSafeInteger(stored.revision) || stored.revision < 0)
      throw new AccountSyncError('corrupt');
    if (!stored.data) return { revision: stored.revision, sidecar: null };
    const cached = this.sidecarCache;
    if (cached && cached.revision === stored.revision)
      return {
        revision: stored.revision,
        sidecar: {
          version: 1,
          generations: { ...cached.sidecar.generations },
          adopting: [...cached.sidecar.adopting],
        },
      };
    let sidecar: Sidecar;
    try {
      sidecar = JSON.parse(new TextDecoder('utf-8', { fatal: true }).decode(stored.data));
    } catch {
      throw new AccountSyncError('corrupt');
    }
    if (
      !sidecar ||
      sidecar.version !== 1 ||
      !sidecar.generations ||
      typeof sidecar.generations !== 'object' ||
      Array.isArray(sidecar.generations) ||
      !Object.entries(sidecar.generations).every(
        ([key, value]) => isAccountSyncCategory(key) && validClearGeneration(value)
      ) ||
      !Array.isArray(sidecar.adopting) ||
      !sidecar.adopting.every(isAccountSyncCategory) ||
      new Set(sidecar.adopting).size !== sidecar.adopting.length
    )
      throw new AccountSyncError('corrupt');
    this.sidecarCache = {
      revision: stored.revision,
      sidecar: {
        version: 1,
        generations: { ...sidecar.generations },
        adopting: [...sidecar.adopting],
      },
    };
    return {
      revision: stored.revision,
      sidecar: {
        version: 1,
        generations: { ...sidecar.generations },
        adopting: [...sidecar.adopting],
      },
    };
  }
  private replaceSidecar(revision: number, sidecar: Sidecar): Promise<boolean> {
    return this.storage.replace(
      this.name,
      SIDECAR,
      revision,
      new TextEncoder().encode(JSON.stringify(sidecar)),
      new Map(),
      new Set()
    );
  }
  /** The sidecar with no adoption left unfinished. A journal without one gets one; entries
   * queued before the sidecar existed (with no known generation) are dropped by adopting every
   * category. */
  private async settledSidecar(): Promise<{ revision: number; sidecar: Sidecar }> {
    for (let attempt = 0; attempt < 32; attempt++) {
      this.open();
      const side = await this.readSidecar();
      if (side.sidecar && !side.sidecar.adopting.length) {
        this.remember(side.sidecar);
        return { revision: side.revision, sidecar: side.sidecar };
      }
      await this.settle(side);
    }
    throw new AccountSyncError('contention');
  }
  private async settle(side: { revision: number; sidecar: Sidecar | null }): Promise<void> {
    if (!side.sidecar) {
      const legacy = (await this.storage.read(this.name, 'outbox')).data !== null;
      await this.replaceSidecar(side.revision, {
        version: 1,
        generations: {},
        adopting: legacy ? [...ACCOUNT_SYNC_CATEGORIES] : [],
      });
      return;
    }
    const finished = await this.finishAdoption();
    this.announce({
      changed: finished.categories.filter(
        (category) => finished.generations[category] !== undefined
      ),
      generations: finished.generations,
      dropped: finished.dropped,
    });
  }
  /** Steps 2 and 3 of an adoption. Every attempt of the drop reads the sidecar again after the
   * journal, in that attempt, and drops only what that sidecar says: changes of a category it is
   * adopting that were not queued under the generation it now holds (a change made after the
   * clear is kept), and those categories' observations. A drop whose journal write loses its CAS
   * is discarded with it, so a finisher never reuses a set it read before another owner moved
   * on. Then the adoption is marked finished, unless the sidecar changed meanwhile (then again). */
  private async finishAdoption(): Promise<{
    categories: AccountSyncCategory[];
    generations: ClearGenerationMap;
    dropped: AccountSyncEntry[];
  }> {
    const dropped: AccountSyncEntry[] = [];
    const categories: AccountSyncCategory[] = [];
    for (let attempt = 0; attempt < 32; attempt++) {
      this.open();
      const outcome = await this.mutate(
        undefined,
        (document, sidecar, sidecarRevision) => {
          if (!sidecar.adopting.length)
            return { sidecar, sidecarRevision, gone: [] as AccountSyncEntry[] };
          const purging = new Set(sidecar.adopting);
          const stale = (entry: AccountSyncEntry) => {
            const category = accountSyncCategory(entry.target);
            return (
              purging.has(category) &&
              (entry.clearGeneration === undefined ||
                entry.clearGeneration !== sidecar.generations[category])
            );
          };
          const gone = document.entries.filter(stale);
          document.entries = document.entries.filter((entry) => !stale(entry));
          // A change kept (made after the clear) may follow one dropped: its chain is repaired.
          if (gone.length) this.relink(document, document.lastTime);
          document.observations = document.observations.filter(
            (item) => !purging.has(accountSyncCategory(item.target))
          );
          return { sidecar, sidecarRevision, gone: structuredClone(gone) };
        },
        false,
        'finish'
      );
      this.remember(outcome.sidecar);
      if (!outcome.sidecar.adopting.length)
        return { categories, generations: outcome.sidecar.generations, dropped };
      dropped.push(...outcome.gone);
      for (const category of outcome.sidecar.adopting)
        if (!categories.includes(category)) categories.push(category);
      const next: Sidecar = { ...outcome.sidecar, adopting: [] };
      if (await this.replaceSidecar(outcome.sidecarRevision, next)) {
        this.remember(next);
        return { categories, generations: next.generations, dropped };
      }
    }
    throw new AccountSyncError('contention');
  }
  private async mutate<T>(
    now: number | undefined,
    action: (document: Document, sidecar: Sidecar, sidecarRevision: number) => T,
    clearing = false,
    mode: 'normal' | 'finish' = 'normal'
  ): Promise<T> {
    let settles = 0;
    for (let attempt = 0; attempt < 32; attempt++) {
      if (!clearing) this.open();
      const stored = await this.storage.read(this.name, 'outbox');
      if (!clearing) this.open();
      // The sidecar is read after the journal: an adoption writes the sidecar before the journal,
      // so a journal read before an adoption's drop is never paired with a sidecar from before it.
      let sidecar: Sidecar = { version: 1, generations: {}, adopting: [] };
      let sidecarRevision = 0;
      if (!clearing) {
        const side = await this.readSidecar();
        this.open();
        sidecarRevision = side.revision;
        if (mode === 'finish') sidecar = side.sidecar ?? sidecar;
        else if (!side.sidecar || side.sidecar.adopting.length) {
          if (++settles > 32) throw new AccountSyncError('contention');
          await this.settle(side);
          attempt--;
          continue;
        } else {
          sidecar = side.sidecar;
          this.remember(sidecar);
        }
      }
      let document: Document;
      try {
        document =
          !clearing && stored.data
            ? JSON.parse(new TextDecoder('utf-8', { fatal: true }).decode(stored.data))
            : {
                version: 1,
                retired: false,
                scope: this.scope,
                nextSequence: 0,
                lastTime: 0,
                entries: [],
                observations: [],
              };
      } catch {
        throw new AccountSyncError('corrupt');
      }
      if (
        !Number.isSafeInteger(stored.revision) ||
        stored.revision < 0 ||
        !document ||
        document.version !== 1 ||
        !document.scope ||
        document.scope.server !== this.scope.server ||
        document.scope.environment !== this.scope.environment ||
        document.scope.account !== this.scope.account ||
        !Number.isSafeInteger(document.nextSequence) ||
        document.nextSequence < 0 ||
        !Number.isSafeInteger(document.lastTime) ||
        document.lastTime < 0 ||
        !Array.isArray(document.entries) ||
        document.entries.length > 1000
      )
        throw new AccountSyncError('corrupt');
      document.observations ??= [];
      if (!Array.isArray(document.observations) || document.observations.length > 500)
        throw new AccountSyncError('corrupt');
      const observed = new Set<string>();
      for (const item of document.observations) {
        if (
          !item ||
          !validTarget(item.target) ||
          observed.has(targetKey(item.target)) ||
          (item.revision !== null && !revision(item.revision)) ||
          !Number.isSafeInteger(item.observedAt) ||
          item.observedAt < 0 ||
          typeof item.valueKnown !== 'boolean' ||
          (item.valueKnown && !item.revision) ||
          (item.readID !== null && typeof item.readID !== 'string')
        )
          throw new AccountSyncError('corrupt');
        valueCopy(item.value);
        observed.add(targetKey(item.target));
      }
      if (typeof document.retired !== 'boolean') throw new AccountSyncError('corrupt');
      if (document.retired && !clearing) throw new AccountSyncError('closed');
      const ids = new Set<string>();
      const unappliable: AccountSyncEntry[] = [];
      for (const entry of document.entries) {
        if (
          !entry ||
          typeof entry.id !== 'string' ||
          !/^[0-9a-f-]{36}$/.test(entry.id) ||
          ids.has(entry.id) ||
          !validTarget(entry.target) ||
          !['pending', 'sending', 'conflict', 'blocked', 'expired'].includes(entry.state) ||
          ![
            entry.createdAt,
            entry.attempts,
            entry.nextAttemptAt,
            entry.sequence,
            entry.leaseUntil,
          ].every((value) => Number.isSafeInteger(value) && value >= 0) ||
          (entry.expectedRevision !== null && !revision(entry.expectedRevision)) ||
          (entry.predecessor === null &&
            entry.expectedRevision === null &&
            !entry.unbased &&
            !entry.quarantined)
        )
          throw new AccountSyncError('corrupt');
        try {
          valueCopy(entry.value);
        } catch {
          throw new AccountSyncError('corrupt');
        }
        if (entry.clearGeneration !== undefined && !validClearGeneration(entry.clearGeneration))
          throw new AccountSyncError('corrupt');
        if (entry.quarantined !== undefined) {
          // An earlier version could expire a quarantined change; it stays quarantined (blocked).
          if (entry.quarantined === true && entry.state === 'expired') entry.state = 'blocked';
          if (
            entry.quarantined !== true ||
            entry.state !== 'blocked' ||
            entry.predecessor !== null ||
            entry.expectedRevision !== null
          )
            throw new AccountSyncError('corrupt');
          ids.add(entry.id);
          continue;
        }
        // A stored patch this version cannot apply is quarantined below, not fatal to every writer.
        if (
          entry.patch !== undefined &&
          (entry.target.kind !== 'setting' || !validPatch(entry.patch))
        ) {
          unappliable.push(entry);
          ids.add(entry.id);
          continue;
        }
        // A field patch, or a whole value rechained after its parent was lost, can wait unbased.
        if (
          (entry.unbased !== undefined &&
            (entry.unbased !== true ||
              entry.predecessor !== null ||
              entry.expectedRevision !== null)) ||
          (entry.rebases !== undefined &&
            (!Number.isSafeInteger(entry.rebases) || entry.rebases < 0))
        )
          throw new AccountSyncError('corrupt');
        ids.add(entry.id);
      }
      // A change whose parent is gone, or quarantined, is repaired below rather than refused.
      let broken = false;
      for (const entry of document.entries)
        if (entry.predecessor) {
          const parent = document.entries.find((item) => item.id === entry.predecessor);
          if (!parent || parent.quarantined) {
            broken = true;
            continue;
          }
          if (
            parent.sequence >= entry.sequence ||
            targetKey(parent.target) !== targetKey(entry.target)
          )
            throw new AccountSyncError('corrupt');
        }
      for (const entry of unappliable.sort((a, b) => a.sequence - b.sequence))
        this.quarantine(document, entry, now ?? document.lastTime);
      // Every load repairs a chain broken by a quarantined or removed change, however it came
      // to be stored that way.
      if (unappliable.length || broken) this.relink(document, now ?? document.lastTime);
      if (now !== undefined) {
        document.lastTime = Math.max(now, document.lastTime);
      }
      const result = action(document, sidecar, sidecarRevision);
      let data = new TextEncoder().encode(JSON.stringify(document));
      while (document.observations.length > 500 || data.length > 8 * 1024 * 1024) {
        const disposable = document.observations
          .filter(
            (item) =>
              !document.entries.some((entry) => targetKey(entry.target) === targetKey(item.target))
          )
          .sort((a, b) => a.observedAt - b.observedAt)[0];
        if (!disposable) throw new AccountSyncError('capacity');
        document.observations = document.observations.filter((item) => item !== disposable);
        data = new TextEncoder().encode(JSON.stringify(document));
      }
      if (
        await this.storage.replace(this.name, 'outbox', stored.revision, data, new Map(), new Set())
      ) {
        if (!clearing) this.open();
        return result;
      }
      // Another owner (another tab) wrote first. Retry at once, but after repeated losses back
      // off a random, growing moment so owners writing in step stop colliding, rather than
      // retrying in lockstep until contention.
      if (attempt >= 3)
        await new Promise((resolve) =>
          setTimeout(resolve, Math.random() * Math.min(64, 2 ** attempt))
        );
    }
    throw new AccountSyncError('contention');
  }
}
