// Page logic for the Hub's lists (/api/headset/v1): opaque cursors over Core pages, the
// filtered walk that keeps 24 rows a page, and the list filters Core cannot apply itself.
import { V1_PAGE_SIZE } from './headset-v1-transform.js';

// A cursor carries Core's cursor (`c`) and the rows already used from that Core page (`s`).
const MAX_CURSOR_TEXT = 4096;
const MAX_OFFSET = 10_000;
const CURSOR_TEXT = /^[A-Za-z0-9_-]+$/;
export const V1_MAX_READS = 8;

/** The opaque cursor text for a position: Core's cursor and an offset into its page. */
export const encodeV1Cursor = ({ c = '', s = 0 } = {}) =>
  Buffer.from(JSON.stringify({ c: String(c), s: Number(s) })).toString('base64url');

/** The position a cursor names, or null when the text is not one this API made. */
export function decodeV1Cursor(text) {
  if (typeof text !== 'string' || text.length > MAX_CURSOR_TEXT || !CURSOR_TEXT.test(text)) {
    return null;
  }
  let value;
  try {
    value = JSON.parse(Buffer.from(text, 'base64url').toString('utf8'));
  } catch {
    return null;
  }
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null;
  const { c, s } = value;
  if (typeof c !== 'string' || !Number.isInteger(s) || s < 0 || s > MAX_OFFSET) return null;
  return { c, s };
}

/**
 * Up to `pageSize` rows that `accept` keeps, walking Core pages from `cursor` ({ c, s }, null for
 * the start) with at most `maxReads` reads. `read(c)` answers { items, nextCursor }. The answer's
 * `nextCursor` resumes right after the last row kept (or after the last row read), null at the end.
 */
export async function filteredPage({
  read,
  accept = () => true,
  pageSize = V1_PAGE_SIZE,
  cursor = null,
  maxReads = V1_MAX_READS,
}) {
  let c = cursor?.c || '';
  let s = cursor?.s || 0;
  const items = [];
  for (let reads = 0; reads < maxReads; reads += 1) {
    const page = await read(c);
    const rows = page?.items || [];
    const next = page?.nextCursor || null;
    for (let index = s; index < rows.length; index += 1) {
      if (!accept(rows[index])) continue;
      items.push(rows[index]);
      if (items.length < pageSize) continue;
      if (index + 1 < rows.length) return { items, nextCursor: { c, s: index + 1 } };
      return { items, nextCursor: next ? { c: next, s: 0 } : null };
    }
    if (!next) return { items, nextCursor: null };
    c = next;
    s = 0;
  }
  return { items, nextCursor: { c, s: 0 } };
}

const lower = (value) =>
  String(value || '')
    .trim()
    .toLowerCase();

/**
 * A list format's projection as the Hub filters it: '180', '360' or ''. A bare equirectangular
 * counts as 180 below 300 degrees, or without a field of view (list formats carry none).
 */
export function headsetProjectionClass(format) {
  const projection = lower(format?.projection);
  if (projection === 'equirectangular_360') return '360';
  if (projection === 'equirectangular_180' || projection.startsWith('fisheye')) return '180';
  if (projection === 'equirectangular') {
    return Number(format?.horizontalFov || 0) >= 300 ? '360' : '180';
  }
  return '';
}

const isFlat = (format) => ['', 'rectilinear', 'flat'].includes(lower(format?.projection));

/**
 * Whether a scene list item passes the Hub's filters. Core applies `video` and `tagId` to its
 * scene lists; owner lists (favorites, continue, history) are filtered here.
 */
export function v1SceneAccepts(scene, { video = '', projection = '', tagId = '' } = {}) {
  if (!scene?.id) return false;
  const formats = Array.isArray(scene.presentationFormats) ? scene.presentationFormats : [];
  if (projection && !formats.some((format) => headsetProjectionClass(format) === projection)) {
    return false;
  }
  if (video === 'vr' && !(scene.isVr === true || formats.some((format) => !isFlat(format)))) {
    return false;
  }
  if (video === 'flat' && !(formats.length ? formats.some(isFlat) : scene.isVr !== true)) {
    return false;
  }
  if (tagId && !(scene.tags || []).some((tag) => tag?.id === tagId)) return false;
  return true;
}
