import type { AccountSyncTarget } from '../generated/types.gen.js';

/** The user-data categories with their own clear generation, in canonical order: the
 * order of the Velvet-Clear-Generations header and of every SDK enum. */
export const ACCOUNT_SYNC_CATEGORIES = [
  'resume',
  'scene_favorites',
  'entity_favorites.performers',
  'entity_favorites.studios',
  'entity_favorites.tags',
  'playlists',
  'history',
  'settings',
  'recommendation_feedback',
  'release_following',
  'saved_searches',
  'clips',
  'ratings',
] as const;
export type AccountSyncCategory = (typeof ACCOUNT_SYNC_CATEGORIES)[number];
/** What a client holds of an account's clear generations: a category not held is unknown. */
export type ClearGenerationMap = Partial<Record<AccountSyncCategory, number>>;
export const CLEAR_GENERATIONS_HEADER = 'Velvet-Clear-Generations';
export const MAXIMUM_CLEAR_GENERATION = 999_999_999_999_999;

export const isAccountSyncCategory = (value: unknown): value is AccountSyncCategory =>
  typeof value === 'string' && (ACCOUNT_SYNC_CATEGORIES as readonly string[]).includes(value);
export const validClearGeneration = (value: unknown): value is number =>
  typeof value === 'number' &&
  Number.isSafeInteger(value) &&
  value >= 0 &&
  value <= MAXIMUM_CLEAR_GENERATION;

const entityCategory = (kind: string | undefined | null): AccountSyncCategory => {
  if (kind === 'performers' || kind === 'studios' || kind === 'tags')
    return `entity_favorites.${kind}`;
  throw new Error('Unknown entity favorite kind');
};

/** The category whose generation a sync mutation of this target carries. */
export function accountSyncCategory(
  target: Pick<AccountSyncTarget, 'kind' | 'entityKind'>
): AccountSyncCategory {
  switch (target?.kind) {
    case 'resume':
      return 'resume';
    case 'scene_favorite':
      return 'scene_favorites';
    case 'entity_favorite':
      return entityCategory(target.entityKind);
    case 'playlist':
      return 'playlists';
    case 'history':
      return 'history';
    case 'setting':
      return 'settings';
  }
  throw new Error('Unknown account sync target');
}

/** One REST operation, with what decides its category: an entity favorite's kind, a settings
 * document, a feedback action or a release-following operation. */
export type ClearGenerationOperation = {
  operationId: string;
  kind?: string;
  document?: string;
  action?: string;
  operation?: string;
};
const operationCategories: Record<
  string,
  AccountSyncCategory | ((operation: ClearGenerationOperation) => AccountSyncCategory | null)
> = {
  putSceneResume: 'resume',
  deleteSceneResume: 'resume',
  hideContinueItem: 'resume',
  putSceneFavorite: 'scene_favorites',
  deleteSceneFavorite: 'scene_favorites',
  putEntityFavorite: (operation) => entityCategory(operation.kind),
  deleteEntityFavorite: (operation) => entityCategory(operation.kind),
  putUserSettings: 'settings',
  deleteUserSettings: 'settings',
  putPlaylist: 'playlists',
  deletePlaylist: 'playlists',
  recordViewingHistory: 'history',
  removeViewingHistoryEntry: 'history',
  putSavedSearch: 'saved_searches',
  deleteSavedSearch: 'saved_searches',
  putClip: 'clips',
  deleteClip: 'clips',
  putSceneRating: 'ratings',
  deleteSceneRating: 'ratings',
  // A reset is the feedback clear, and an erase the release-following clear: they carry none.
  putRecommendationFeedback: (operation) =>
    operation.action === 'reset' ? null : 'recommendation_feedback',
  updateReleaseFollowing: (operation) =>
    operation.operation === 'erase' ? null : 'release_following',
};
/** The category whose clearGeneration a REST operation sends, or null when it sends none
 * (reads and clears). */
export function clearGenerationCategory(
  operation: ClearGenerationOperation
): AccountSyncCategory | null {
  const mapped = Object.prototype.hasOwnProperty.call(operationCategories, operation.operationId)
    ? operationCategories[operation.operationId]
    : undefined;
  if (mapped === undefined) return null;
  return typeof mapped === 'function' ? mapped(operation) : mapped;
}

/** The generation a write of `category` sends, or null when it is not held: the write must wait
 * until the client learns it (GET /api/v1/user-data, any header, or the journal sidecar). */
export const clearGenerationToSend = (
  held: ClearGenerationMap,
  category: AccountSyncCategory
): number | null => {
  const value = held[category];
  return validClearGeneration(value) ? value : null;
};

const OWS = /^[ \t]+|[ \t]+$/g;
const MEMBER = /^([a-z*][a-z0-9_.*-]*)=([0-9]{1,15})$/;
/** Parses a Velvet-Clear-Generations value (an RFC 8941 Dictionary of key=integer): unknown keys
 * are ignored, a missing known key is not learned, and a repeated key's last value wins. Any
 * malformed member, negative value or more than 15 digits makes the whole header invalid: null
 * (learn nothing). An absent or empty header learns nothing: {}. */
export function parseClearGenerationsHeader(
  value: string | null | undefined
): ClearGenerationMap | null {
  if (value === null || value === undefined) return {};
  const trimmed = value.replace(OWS, '');
  if (trimmed === '') return {};
  const learned: ClearGenerationMap = {};
  for (const member of trimmed.split(',')) {
    const match = member.replace(OWS, '').match(MEMBER);
    if (!match) return null;
    if (isAccountSyncCategory(match[1])) learned[match[1]] = Number(match[2]);
  }
  return learned;
}
/** The header value of a map, in canonical order. */
export const serializeClearGenerations = (generations: ClearGenerationMap): string =>
  ACCOUNT_SYNC_CATEGORIES.filter((key) => validClearGeneration(generations[key]))
    .map((key) => `${key}=${generations[key]}`)
    .join(', ');

/** The known categories of a body's clearGenerations object, or null when it is not a map of
 * valid generations (then nothing is learned from it). Unknown keys are ignored. */
export function clearGenerationsOf(value: unknown): ClearGenerationMap | null {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null;
  const learned: ClearGenerationMap = {};
  for (const [key, generation] of Object.entries(value)) {
    if (!validClearGeneration(generation)) return null;
    if (isAccountSyncCategory(key)) learned[key] = generation;
  }
  return learned;
}

export type ClearGenerationAdoption = {
  generations: ClearGenerationMap;
  changed: AccountSyncCategory[];
};
/**
 * What a client holds after learning `learned`. From an answer (reads, writes, clears, status
 * reads, sync results) each category is adopted when greater than the one held, or not held yet;
 * from a 409 user_data_erased refusing `refused`, that category is adopted whatever its value and
 * the others only when greater. `changed` lists, in canonical order, the held categories whose
 * value changed: their queued edits and cached server copies are dropped. A category learned for
 * the first time is not a change.
 */
export function adoptedClearGenerations(
  held: ClearGenerationMap,
  learned: ClearGenerationMap,
  refused?: AccountSyncCategory
): ClearGenerationAdoption {
  const generations: ClearGenerationMap = {};
  const changed: AccountSyncCategory[] = [];
  for (const key of ACCOUNT_SYNC_CATEGORIES) {
    const before = validClearGeneration(held[key]) ? held[key] : undefined;
    const next = validClearGeneration(learned[key]) ? learned[key] : undefined;
    let value = before;
    if (next !== undefined && (before === undefined || next > before || key === refused))
      value = next;
    if (value !== undefined) generations[key] = value;
    if (before !== undefined && value !== before) changed.push(key);
  }
  return { generations, changed };
}
