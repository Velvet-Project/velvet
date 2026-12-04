import { NAME_MATCH_KEY_FOLD_RUNS, NAME_MATCH_KEY_FOLD_STRINGS } from './nameMatchKeyFold.ts';
import { NAME_MATCH_KEY_CLASSES, NAME_MATCH_KEY_NON_STARTERS } from './nameMatchKeyUnicode.ts';

// Velvet Core's name match key (internal/namekey), step for step, so a client decides that two
// names are the same name exactly as Core does. api/fixtures/content-category-cases.json lists
// Core's keys for the cases both sides check, and api/fixtures/name-match-key-conformance.json
// Core's words for every Unicode scalar. For matching only: display names never change.
//
// What depends on the Unicode version comes from tables generated from Core's Go build
// (nameMatchKeyFold.ts, nameMatchKeyUnicode.ts), not from the JavaScript engine: case folding,
// which code points are assigned, which are word characters, and the stream-safe non-starter
// counts. NFKC itself is the engine's String.prototype.normalize, applied only to code points Core
// assigns, so an engine on a later Unicode version gives the same key. An engine on an earlier
// Unicode version than Core's can still differ for code points assigned in between.

const STYLES: Readonly<Record<string, string>> = {
  '’': "'",
  '‘': "'",
  ʼ: "'",
  '“': '"',
  '”': '"',
  '″': '"',
  '‐': '-',
  '–': '-',
  '—': '-',
  '−': '-',
};
const STYLE_PATTERN = /[’‘ʼ“”″‐–—−]/g;
const styles = (value: string): string =>
  value.replace(STYLE_PATTERN, (character) => STYLES[character]);

const FOLD_STRINGS = new Map(NAME_MATCH_KEY_FOLD_STRINGS);

const foldCodePoint = (codePoint: number): string => {
  const multiple = FOLD_STRINGS.get(codePoint);
  if (multiple !== undefined) return multiple;
  let low = 0;
  let high = NAME_MATCH_KEY_FOLD_RUNS.length - 1;
  while (low <= high) {
    const middle = (low + high) >> 1;
    const [start, count, stride, delta] = NAME_MATCH_KEY_FOLD_RUNS[middle];
    if (codePoint < start) high = middle - 1;
    else if (codePoint > start + (count - 1) * stride) low = middle + 1;
    else
      return (codePoint - start) % stride === 0
        ? String.fromCodePoint(codePoint + delta)
        : String.fromCodePoint(codePoint);
  }
  return String.fromCodePoint(codePoint);
};

// Unicode full case folding, then lower case (Go's cases.Fold and strings.ToLower).
const fold = (value: string): string => {
  let result = '';
  for (const character of value) result += foldCodePoint(character.codePointAt(0) as number);
  return result;
};

// Classes as [first code point, class] boundaries, for binary search.
const CLASS_STARTS: number[] = [];
const CLASS_VALUES: number[] = [];
for (let index = 0, start = 0; index < NAME_MATCH_KEY_CLASSES.length; index += 2) {
  CLASS_STARTS.push(start);
  CLASS_VALUES.push(NAME_MATCH_KEY_CLASSES[index + 1]);
  start += NAME_MATCH_KEY_CLASSES[index];
}
const UNASSIGNED = 0;
const WORD_CHARACTER = 2;

const findRun = (starts: ArrayLike<number>, length: number, codePoint: number): number => {
  let low = 0;
  let high = length - 1;
  while (low < high) {
    const middle = (low + high + 1) >> 1;
    if (starts[middle] <= codePoint) low = middle;
    else high = middle - 1;
  }
  return low;
};

const codePointClass = (codePoint: number): number =>
  CLASS_VALUES[findRun(CLASS_STARTS, CLASS_STARTS.length, codePoint)];

const NON_STARTER_STARTS: number[] = [];
for (let index = 0; index < NAME_MATCH_KEY_NON_STARTERS.length; index += 4)
  NON_STARTER_STARTS.push(NAME_MATCH_KEY_NON_STARTERS[index]);

// [leading, trailing] non-starters of a code point's NFKC decomposition.
const nonStarters = (codePoint: number): [number, number] => {
  if (NON_STARTER_STARTS.length === 0 || codePoint < NON_STARTER_STARTS[0]) return [0, 0];
  const run = findRun(NON_STARTER_STARTS, NON_STARTER_STARTS.length, codePoint) * 4;
  return codePoint < NAME_MATCH_KEY_NON_STARTERS[run] + NAME_MATCH_KEY_NON_STARTERS[run + 1]
    ? [NAME_MATCH_KEY_NON_STARTERS[run + 2], NAME_MATCH_KEY_NON_STARTERS[run + 3]]
    : [0, 0];
};

const MAX_NON_STARTERS = 30;
const GRAPHEME_JOINER = '\u034f';

/**
 * NFKC as Go's norm computes it. A code point Go leaves unassigned passes through unchanged and
 * splits the text, as it does in Go (an unassigned code point is a starter that never composes),
 * whatever the engine's Unicode version. Go's stream-safe rule is applied first: when a code point
 * would make more than 30 non-starters in a row, U+034F COMBINING GRAPHEME JOINER goes before it.
 */
const nfkc = (value: string): string => {
  let result = '';
  let segment = '';
  let run = 0;
  for (const character of value) {
    const codePoint = character.codePointAt(0) as number;
    if (codePointClass(codePoint) === UNASSIGNED) {
      result += segment.normalize('NFKC') + character;
      segment = '';
      run = 0;
      continue;
    }
    const [leading, trailing] = nonStarters(codePoint);
    run += leading;
    if (run > MAX_NON_STARTERS) {
      // The joiner starts a new run, which this code point's non-starters begin.
      segment += GRAPHEME_JOINER;
      run = leading;
    } else if (leading === 0) {
      run = trailing;
    }
    segment += character;
  }
  return result + segment.normalize('NFKC');
};

// Go's unicode.IsSpace is the White_Space property.
const SPACE_RUN = /\p{White_Space}+/gu;
const TRAILING = /[.,!?;:]+$/;
const TRAILING_SPACE = /\p{White_Space}+$/u;
const LONE_SURROGATE = /[\ud800-\udbff](?![\udc00-\udfff])|(?<![\ud800-\udbff])[\udc00-\udfff]/g;

const normalize = (name: string): string => {
  let folded = styles(name);
  folded = styles(nfkc(folded));
  folded = styles(nfkc(fold(folded)));
  // Whitespace runs become one space and the ends are trimmed (Go's FieldsFunc and Join).
  let key = folded.replace(SPACE_RUN, ' ').replace(/^ | $/g, '');
  for (;;) {
    const trimmed = key.replace(TRAILING, '').replace(TRAILING_SPACE, '');
    if (trimmed === key) break;
    key = trimmed;
  }
  return key
    .split(' ')
    .map((word) => (word === '&' ? 'and' : word))
    .join(' ');
};

/** Core's namekey.Key: the same value for names Core treats as the same name. */
export const nameMatchKey = (name: string): string => {
  let key = name.replace(LONE_SURROGATE, '�');
  for (let pass = 0; pass < 4; pass++) {
    const next = normalize(key);
    if (next === key) break;
    key = next;
  }
  return key;
};

/**
 * The words of a name's match key: the longest runs of letters, digits and combining marks, as
 * Core's Go build classifies them (a code point it leaves unassigned separates words).
 */
export const nameMatchKeyWords = (name: string): string[] => {
  const words: string[] = [];
  let word = '';
  for (const character of nameMatchKey(name)) {
    if (codePointClass(character.codePointAt(0) as number) === WORD_CHARACTER) {
      word += character;
    } else if (word) {
      words.push(word);
      word = '';
    }
  }
  if (word) words.push(word);
  return words;
};
