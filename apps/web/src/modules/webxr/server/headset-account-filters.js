// The account's content category and blocked content, as Web applies them to lists Core cannot
// filter (continue, history). A server copy of src/utils/contentCategory.ts (rule v3) and
// src/platform/settings/entityExclusions.ts; headset-account-filters.test.js runs both on the
// same scenes and Core's content-category-cases.json.

const CATEGORIES = ['straight', 'gay', 'trans'];

const TAG_KEYWORDS = {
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

const GENDER_GROUPS = {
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

// Core's match key steps (nameMatchKey.ts): typographic quotes and dashes as ASCII, NFKC, full
// case folding (lower case plus the folds that reach ASCII), then a standalone & reads "and".
// The engine's Unicode tables stand in for Core's; no keyword (all ASCII) depends on the gap.
const STYLES = { '’': "'", '‘': "'", ʼ: "'", '“': '"', '”': '"', '″': '"' };
const styles = (value) =>
  value.replace(/[’‘ʼ“”″]/g, (character) => STYLES[character]).replace(/[‐–—−]/g, '-');
const FOLDS = { ß: 'ss', ẞ: 'ss', ŉ: 'ʼn' };
const fold = (value) => value.toLowerCase().replace(/[ßẞŉ]/g, (character) => FOLDS[character]);
const WORD = /[\p{L}\p{N}\p{M}]+/gu;
const words = (name) =>
  styles(fold(styles(String(name || '').normalize('NFKC'))).normalize('NFKC'))
    .split(/\p{White_Space}+/u)
    .map((word) => (word === '&' ? 'and' : word))
    .join(' ')
    .match(WORD) || [];

const KEYWORD_WORDS = Object.fromEntries(
  CATEGORIES.map((category) => [category, TAG_KEYWORDS[category].map(words)])
);

// A keyword's words appear as consecutive whole words; its last word also matches a plural s.
const containsKeyword = (tokens, keyword) => {
  const last = keyword.length - 1;
  for (let start = 0; start + keyword.length <= tokens.length; start += 1) {
    if (
      keyword.every(
        (word, offset) =>
          tokens[start + offset] === word ||
          (offset === last && tokens[start + offset] === `${word}s`)
      )
    ) {
      return true;
    }
  }
  return false;
};

/** The categories a tag name names, in Core's order. */
export function headsetTagCategories(name) {
  const tokens = words(name);
  return CATEGORIES.filter((category) =>
    KEYWORD_WORDS[category].some((keyword) => containsKeyword(tokens, keyword))
  );
}

const genderGroup = (gender) => {
  const normalized = String(gender ?? '')
    .trim()
    .toLowerCase()
    .replace(/[ -]/g, '_');
  for (const group of ['woman', 'man', 'trans']) {
    if (GENDER_GROUPS[group].includes(normalized)) return group;
  }
  return 'unknown';
};

// Rule v3: genders decide first; when they do not, the category tags, else Straight.
const sceneCategories = (genders, tagNames) => {
  const tagged = new Set(tagNames.flatMap(headsetTagCategories));
  const fromTags = CATEGORIES.filter((category) => tagged.has(category));
  if (genders.length === 0) return fromTags;
  const counts = { woman: 0, man: 0, trans: 0, unknown: 0 };
  for (const gender of genders) counts[genderGroup(gender)] += 1;
  const known = counts.woman + counts.man + counts.trans;
  const decided = new Set();
  if (counts.trans > 0) decided.add('trans');
  if (counts.woman > 0 && counts.man > 0) decided.add('straight');
  if (counts.trans === 0 && known >= 2 && (counts.woman === known || counts.man === known)) {
    decided.add('gay');
  }
  if (counts.unknown === 0 && known === 1 && counts.trans === 0) decided.add('straight');
  if (decided.size > 0) return CATEGORIES.filter((category) => decided.has(category));
  return fromTags.length > 0 ? fromTags : ['straight'];
};

/** Whether the account's content category (all, straight, gay, trans) lists a scene. */
export function headsetSceneInCategory(scene, category) {
  if (!CATEGORIES.includes(category)) return true;
  return sceneCategories(
    (scene?.performers || []).map((performer) => performer?.gender),
    (scene?.tags || []).map((tag) => tag?.name)
  ).includes(category);
}

const KINDS = ['scenes', 'studios', 'performers', 'tags'];

const entityList = (value) => {
  if (!Array.isArray(value)) return [];
  const seen = new Set();
  const list = [];
  for (const item of value) {
    if (!item || typeof item !== 'object') continue;
    if (typeof item.id !== 'string' || typeof item.name !== 'string') continue;
    const id = item.id.trim();
    const name = item.name.trim();
    if (!id || !name || seen.has(id)) continue;
    seen.add(id);
    list.push({ id, name });
  }
  return list;
};

/** The visual settings' blocked content (`excludedEntities`), normalized as Web does. */
export function headsetExcludedEntities(value) {
  const source = value && typeof value === 'object' ? value : {};
  return Object.fromEntries(KINDS.map((kind) => [kind, entityList(source[kind])]));
}

/** Whether blocked content hides a scene: the scene, a studio, a performer or a tag. */
export function headsetSceneBlocked(scene, excluded) {
  const ids = (kind) => new Set((excluded?.[kind] || []).map((entity) => entity.id));
  const [scenes, studios, performers, tags] = KINDS.map(ids);
  if (scene?.id && scenes.has(scene.id)) return true;
  const sceneStudios = scene?.studios ?? (scene?.studio ? [scene.studio] : []);
  if (sceneStudios.some((studio) => studios.has(studio?.id))) return true;
  if ((scene?.performers || []).some((performer) => performers.has(performer?.id))) return true;
  return (scene?.tags || []).some((tag) => tags.has(tag?.id));
}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;
// Core's bounds on its scene list's exclusions; anything past them is filtered after the read.
const CORE_EXCLUSIONS = [
  ['scenes', 'excludeSceneId', 200],
  ['performers', 'excludePerformerId', 50],
  ['studios', 'excludeStudioId', 50],
  ['tags', 'excludeTagId', 50],
];

/** Whether a performer, studio or tag is itself blocked. */
export function headsetEntityBlocked(kind, id, excluded) {
  return (excluded?.[`${kind}s`] || []).some((entity) => entity.id === id);
}

/** The blocked IDs a Core scene list or search takes, as Web's browse sends them. */
export function headsetBlockedFilters(excluded) {
  const filters = {};
  for (const [kind, name, bound] of CORE_EXCLUSIONS) {
    const ids = (excluded?.[kind] || [])
      .map((entity) => entity.id)
      .filter((id) => UUID.test(id))
      .slice(0, bound);
    if (ids.length) filters[name] = ids;
  }
  return filters;
}
