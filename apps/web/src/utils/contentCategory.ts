import type { ContentFilter, VRFilter } from '../types/filters';
import { nameMatchKeyWords } from '../platform/velvet/nameMatchKey.ts';

const debugLog = (...args: unknown[]) => {
  if (import.meta.env?.DEV) {
    console.log(...args);
  }
};

// Tag that indicates VR content (exact match, case-insensitive)
const VR_TAGS = [
  'vr',
  'virtual reality',
  'virtual-reality',
  'virtualreality',
  '180',
  '180°',
  '180 degrees',
  '180-degree',
  '360',
  '360°',
  '360 degrees',
  '360-degree',
  'oculus',
  'quest',
  'psvr',
  'vive',
  'rift',
  'stereoscopic',
  '3d vr',
  'vr porn',
  'vrporn',
];

interface Scene {
  id: string;
  /** The server's verdict from the file itself; when present it is the answer. */
  isVr?: boolean;
  tags?: { id: string; name: string }[];
  performers?: { id: string; gender?: string }[];
}

interface Performer {
  id: string;
  gender?: string;
  tags?: { id: string; name: string }[];
}

interface Studio {
  id: string;
  tags?: { id: string; name: string }[];
}

// The content category rule v3 (2026-11-18 and 2026-11-19), the same rule Velvet
// Core stores for every scene (apps/server/internal/contentcategory). Core filters every list it serves with
// the `category` parameter; this copy covers what only the browser holds, such as device-local
// viewing history. Both sides, and the native clients, check the lists and the cases in
// src/platform/velvet/fixtures/content-category-cases.json (synced from Core's api/fixtures).
//
// Each of Straight, Gay and Trans selects scenes, and a scene can be in several; 'all' lists
// everything. Genders decide first: any trans performer (intersex and non-binary grouped with
// trans) makes it Trans; a woman and a man in any group, Straight; two or more, all women or all
// men, Gay; a solo woman or man, Straight only. When the known genders do not decide, the
// scene's category tags do, and with none it is Straight. A scene with no performers is in the
// categories its tags name, or 'all' only. Tags never override genders that decide.

type SelectingCategory = Exclude<ContentFilter, 'all'>;

const CATEGORIES: SelectingCategory[] = ['straight', 'gay', 'trans'];

/** The keywords by which a tag names each category. */
export const TAG_KEYWORDS: Record<SelectingCategory, string[]> = {
  straight: ['straight', 'heterosexual', 'male-female', 'mf', 'boy-girl', 'bg'],
  gay: ['gay', 'homosexual', 'male-male', 'mm', 'boy-boy', 'bb'],
  trans: [
    'trans',
    'transgender',
    'transsexual',
    'ts',
    'tgirl',
    'shemale',
    'ladyboy',
    'crossdresser',
    'sissy',
    'femboy',
    'mtf',
    'ftm',
  ],
};

export type GenderGroup = 'woman' | 'man' | 'trans' | 'unknown';

/** The normalized genders of each group; any other gender, and none, is unknown. */
export const GENDER_GROUPS: Record<Exclude<GenderGroup, 'unknown'>, string[]> = {
  woman: ['female', 'woman'],
  man: ['male', 'man'],
  trans: [
    'transgender_female',
    'transgender_male',
    'trans',
    'transgender',
    'trans_female',
    'trans_male',
    'trans_woman',
    'trans_man',
    'intersex',
    'non_binary',
    'nonbinary',
  ],
};

/**
 * The words of a name's match key (Core's namekey.Key, synced from the SDK): the longest runs of
 * letters, digits and combining marks. Spaces, hyphens, slashes, brackets, apostrophes and every
 * other character separate words; a standalone & reads "and".
 */
export const contentCategoryTokens = nameMatchKeyWords;

const KEYWORD_TOKENS: Record<SelectingCategory, string[][]> = {
  straight: TAG_KEYWORDS.straight.map(contentCategoryTokens),
  gay: TAG_KEYWORDS.gay.map(contentCategoryTokens),
  trans: TAG_KEYWORDS.trans.map(contentCategoryTokens),
};

// A keyword's words must appear as consecutive whole words; its last word also matches a plural s.
const containsKeyword = (tokens: string[], keyword: string[]): boolean => {
  const last = keyword.length - 1;
  for (let start = 0; start + keyword.length <= tokens.length; start++) {
    if (
      keyword.every(
        (word, offset) =>
          tokens[start + offset] === word ||
          (offset === last && tokens[start + offset] === `${word}s`)
      )
    )
      return true;
  }
  return false;
};

/** The categories a tag with this name names, in Core's order. */
export function tagContentCategories(name: string): SelectingCategory[] {
  const tokens = contentCategoryTokens(name);
  return CATEGORIES.filter((category) =>
    KEYWORD_TOKENS[category].some((keyword) => containsKeyword(tokens, keyword))
  );
}

/** Lower case, with each space or hyphen read as an underscore (as Core compares genders). */
export const normalizeContentCategoryGender = (gender: string): string =>
  gender.toLowerCase().replace(/[ -]/g, '_');

/** The group of a gender, as stored or as a provider wrote it. */
export function genderGroup(gender: string | null | undefined): GenderGroup {
  const normalized = normalizeContentCategoryGender((gender ?? '').trim());
  for (const group of ['woman', 'man', 'trans'] as const) {
    if (GENDER_GROUPS[group].includes(normalized)) return group;
  }
  return 'unknown';
}

export interface ContentCategoryDecision {
  categories: SelectingCategory[];
  /** Some performers' genders are known and some are not. */
  mixed: boolean;
  /** The performers' genders did not decide: the tags did, or with no category tag Straight. */
  fallback: boolean;
}

/** The rule applied to a scene: one gender per performer ('' or none for unknown) and its tags. */
export function decideContentCategories(
  genders: (string | null | undefined)[],
  tagNames: string[]
): ContentCategoryDecision {
  const tagged = new Set(tagNames.flatMap(tagContentCategories));
  const fromTags = CATEGORIES.filter((category) => tagged.has(category));
  if (genders.length === 0) return { categories: fromTags, mixed: false, fallback: false };
  const counts = { woman: 0, man: 0, trans: 0, unknown: 0 };
  for (const gender of genders) counts[genderGroup(gender)]++;
  const known = counts.woman + counts.man + counts.trans;
  const decided = new Set<SelectingCategory>();
  if (counts.trans > 0) decided.add('trans');
  if (counts.woman > 0 && counts.man > 0) decided.add('straight');
  if (counts.trans === 0 && known >= 2 && (counts.woman === known || counts.man === known))
    decided.add('gay');
  // A solo woman or a solo man: Straight only (rule v3).
  if (counts.unknown === 0 && known === 1 && counts.trans === 0) decided.add('straight');
  const mixed = known > 0 && counts.unknown > 0;
  if (decided.size > 0)
    return { categories: CATEGORIES.filter((c) => decided.has(c)), mixed, fallback: false };
  return { categories: fromTags.length > 0 ? fromTags : ['straight'], mixed, fallback: true };
}

/** The `category` request parameter for a content setting; 'all' sends none. */
export const contentCategoryParameter = (
  contentFilter: ContentFilter | null | undefined
): SelectingCategory | undefined =>
  contentFilter === 'straight' || contentFilter === 'gay' || contentFilter === 'trans'
    ? contentFilter
    : undefined;

/** Whether the content setting lists a scene: 'all' lists everything. */
export function isSceneInContentCategory(scene: Scene, contentFilter: ContentFilter): boolean {
  if (!contentFilter || contentFilter === 'all') return true;
  const decision = decideContentCategories(
    (scene.performers ?? []).map((performer) => performer.gender),
    (scene.tags ?? []).map((tag) => tag.name)
  );
  return decision.categories.includes(contentFilter);
}

/**
 * Whether the content setting leaves a device-local item out. A scene is decided by the rule; a
 * performer (an item with a gender and no performers) follows its scenes, which only Core knows,
 * so the browser never leaves one out.
 */
export function hasExcludedTags(
  item: Scene | Performer | Studio,
  contentFilter: ContentFilter
): boolean {
  if (!contentFilter || contentFilter === 'all') return false;
  if ('gender' in item && !('performers' in item)) return false;
  return !isSceneInContentCategory(item as Scene, contentFilter);
}

/** Filters device-local items to the content setting: scenes by the rule, others kept. */
export function filterContent<T extends Scene | Performer | Studio>(
  items: T[],
  contentFilter: ContentFilter
): T[] {
  if (!Array.isArray(items)) {
    return [];
  }
  if (!contentFilter || contentFilter === 'all') {
    return items;
  }
  return items.filter((item) => !hasExcludedTags(item, contentFilter));
}

/**
 * Checks if a scene has VR tags
 */
export function isVRContent(item: Scene | Performer | Studio, debug = false): boolean {
  // The server decides VR from the file (projection, stereo layout, frame shape), so a flat file
  // tagged "Virtual Reality" by a metadata provider stays flat. Tags are only a fallback for an
  // item that carries no verdict, such as an old stored snapshot, and then a tag must be one of
  // the VR names as a whole, not merely contain one ("vr" is not "Overwatch", "180" not "1080p").
  if ('isVr' in item && typeof item.isVr === 'boolean') return item.isVr;
  if (!item.tags?.length) {
    if (debug) {
      debugLog('🎮 isVRContent: No tags on item', (item as any).title || (item as any).name);
    }
    return false;
  }

  const tagNames = item.tags.map((tag) => tag.name.toLowerCase());
  const isVR = tagNames.some((tagName) => VR_TAGS.includes(tagName.trim()));

  if (debug && isVR) {
    const matchingTags = tagNames.filter((tagName) => VR_TAGS.includes(tagName.trim()));
    debugLog(
      '🎮 VR Match found:',
      (item as any).title || (item as any).name,
      'Tags:',
      matchingTags
    );
  }

  return isVR;
}

export function filterVRContent<T extends Scene | Performer | Studio>(
  items: T[],
  vrFilter: VRFilter
): T[] {
  // Defensive check - if items is not an array, return empty array
  if (!Array.isArray(items)) {
    console.warn('🎮 VR Filter: items is not an array', items);
    return [];
  }

  // Defensive check - if vrFilter is undefined or 'all', return all items
  if (!vrFilter || vrFilter === 'all') {
    return items;
  }

  // Debug: count VR items before filtering (with debug enabled for first item)
  const vrItems = items.filter((item, idx) => isVRContent(item, idx === 0));
  debugLog(
    `🎮 VR Filter: ${vrFilter}, Total items: ${items.length}, VR items found: ${vrItems.length}`
  );

  // Log sample of tags to debug - show ALL tags for first 3 items
  if (vrItems.length === 0 && items.length > 0) {
    debugLog('🎮 DEBUG: No VR items found. Checking tag structure...');
    const sampleItems = items.slice(0, 3);
    sampleItems.forEach((item, idx) => {
      const title = (item as any).title || (item as any).name || 'Unknown';
      debugLog(`🎮 Item ${idx + 1}: "${title}"`);
      debugLog(`   - Has tags property: ${!!item.tags}`);
      debugLog(`   - Tags array length: ${item.tags?.length || 0}`);
      if (item.tags && item.tags.length > 0) {
        debugLog(`   - Tags:`, item.tags.map((tag) => tag.name).join(', '));
      } else if (item.tags) {
        debugLog(`   - Tags array is empty`);
      } else {
        debugLog(`   - Tags property is undefined/null`);
      }
    });
    debugLog('🎮 VR_TAGS we are looking for:', VR_TAGS.slice(0, 10).join(', '), '...');
  }

  if (vrFilter === 'vr-only') {
    return vrItems;
  }

  // no-vr: exclude VR content
  return items.filter((item) => !isVRContent(item));
}

/**
 * Applies content filter to GraphQL variables
 */
export function applyContentFilterToQuery(variables: any, contentFilter: ContentFilter): any {
  if (contentFilter === 'all') {
    return variables;
  }

  // For now, we'll handle filtering client-side since the GraphQL schema
  // might not have comprehensive content filtering built-in
  return variables;
}

/**
 * Gets the content type of an item (used for debugging/logging)
 */
export function getContentType(item: Scene | Performer | Studio): string {
  if ('performers' in item) return 'scene';
  if ('gender' in item) return 'performer';
  return 'studio';
}

/**
 * Hook to get filtered content based on current settings
 */
export function useContentFilter() {
  // This will be implemented as a custom hook if needed
  return { filterContent, filterVRContent, isVRContent, getContentType, applyContentFilterToQuery };
}
