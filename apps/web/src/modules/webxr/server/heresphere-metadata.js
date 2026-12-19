// Add the current Web API fields alongside the legacy millisecond representation.
// One dictionary per document. Use the same IDs across scans and video requests.
import { createHash, randomUUID } from 'node:crypto';
import { setImmediate } from 'node:timers/promises';
import { headsetCover } from './headset-media.js';

export function addHereSphereMetadata(entry, definitions) {
  if (entry.duration > 0) entry.fullDuration = entry.duration / 1000;
  if (entry.rating != null) entry.userRating = entry.rating;
  entry.tagMarkers = entry.tags.map(({ name, track, start, end }) => {
    const category = ['Marker', 'Talent', 'Studio'][track];
    const label = category ? name.slice(category.length + 1) : name;
    const tagId = `${track}:${label}`;
    definitions[tagId] ??= category ? { name: label, category } : { name: label };
    return track === 0
      ? { tagId, track, start: start / 1000, ...(end > start ? { end: end / 1000 } : {}) }
      : { tagId };
  });
}

const assetPath = /^\/api\/v1\/libraries\/[a-zA-Z0-9-]+\/generated-assets\/[a-zA-Z0-9-]+\/content$/;
const unsigned = { resource: (path) => path };

// Keep only Core paths until validation. Never hash randomized grants or reuse a
// response containing another credential's grants.
export function addScanCard(entry, item, definitions) {
  addHereSphereMetadata(entry, definitions);
  const cover = headsetCover(item, unsigned);
  if (cover && (assetPath.test(cover) || item.artworkState !== 'ready'))
    entry.thumbnailImage = cover;
  if (item.previewState === 'ready' && assetPath.test(item.previewUrl))
    entry.thumbnailVideo = item.previewUrl;
  entry.hasScript = Boolean(item.interactive);
  if (item.updatedAt) entry.dateModified = item.updatedAt;
}

// A restart (including a rotated grant key) or half a grant lifetime requires
// new URLs. A weak validator describes the catalog, not the encrypted URL bytes.
const instance = randomUUID();
export async function sendHereSphereScan(req, res, scan, { access, baseUrl, now, ttlMs }) {
  const { userId, accountId, tokenId } = req.heresphereUser;
  const epoch = Math.floor(now / Math.max(1, Math.floor(ttlMs / 2)));
  const hash = createHash('sha256');
  hash.update(JSON.stringify([instance, userId, accountId, tokenId, baseUrl, epoch]));
  const { scanData, ...metadata } = scan;
  hash.update(JSON.stringify(metadata));
  for (const entry of scanData) hash.update(JSON.stringify(entry));
  const tag = `W/"${hash.digest('base64url')}"`;
  res.setHeader('ETag', tag);
  res.setHeader('Cache-Control', 'private, no-cache');
  res.vary('auth-token');
  // Express only performs its own freshness check on GET and HEAD.
  if (
    req
      .get('if-none-match')
      ?.split(',')
      .some((value) => value.trim().replace(/^W\//, '') === tag.slice(2))
  ) {
    return res.status(304).end();
  }
  // A large library can need tens of thousands of individual grants.
  // Give playback requests a turn between batches and stop on disconnect.
  for (const [index, entry] of scanData.entries()) {
    if (index % 250 === 0) {
      if (index) await setImmediate();
      if (res.destroyed) return;
    }
    entry.thumbnailImage = entry.thumbnailImage
      ? access.resource(entry.thumbnailImage, 'cover.jpg')
      : `${baseUrl}/velvet-192.png`;
    if (entry.thumbnailVideo)
      entry.thumbnailVideo = access.resource(entry.thumbnailVideo, 'preview.mp4');
  }
  return res.json(scan);
}
