export const GENERATED_CONTENT_URL =
  /^\/api\/v1\/libraries\/[a-zA-Z0-9-]+\/generated-assets\/[a-zA-Z0-9-]+\/content$/;

export interface ThumbnailCue {
  start: number;
  end: number;
  url: string;
  x: number;
  y: number;
  width: number;
  height: number;
}

// Read only generated sprite cues from the manifest's own library. Never fall
// back to screenshots from original media or request generation while browsing.
export const readGeneratedThumbnailTimeline = async (
  path: string,
  signal: AbortSignal
): Promise<ThumbnailCue[]> => {
  const response = await fetch(path, { credentials: 'include', signal });
  if (!response.ok) throw new Error('Thumbnail timeline unavailable');
  return parseGeneratedThumbnailTimeline(
    await response.text(),
    new URL(path, window.location.origin)
  );
};

/** The sprite cues of a generated timeline's text, checked as the fetching reader checks them. */
export const parseGeneratedThumbnailTimeline = (source: string, manifest: URL): ThumbnailCue[] => {
  if (source.length > 1_000_000 || !source.startsWith('WEBVTT'))
    throw new Error('Invalid thumbnail timeline');
  const libraryPrefix = manifest.pathname.split('/generated-assets/')[0] + '/generated-assets/';
  const time = (value: string) =>
    value.split(':').reduce((total, part) => total * 60 + Number(part), 0) * 1000;
  const cues: ThumbnailCue[] = [];
  for (const block of source.split(/\r?\n\s*\r?\n/)) {
    const match = block.match(
      /(?:^|\n)((?:\d{2,}:)?\d{2}:\d{2}\.\d{3}) --> ((?:\d{2,}:)?\d{2}:\d{2}\.\d{3})\s*\r?\n([^\r\n]+)/
    );
    if (!match) continue;
    const url = new URL(match[3].trim(), manifest);
    const coordinates = url.hash.match(/^#xywh=(\d+),(\d+),(\d+),(\d+)$/);
    if (
      url.origin !== manifest.origin ||
      !url.pathname.startsWith(libraryPrefix) ||
      !GENERATED_CONTENT_URL.test(url.pathname) ||
      url.search ||
      !coordinates
    )
      throw new Error('Invalid thumbnail source');
    const [x, y, width, height] = coordinates.slice(1).map(Number);
    const start = time(match[1]);
    const end = time(match[2]);
    if (
      !Number.isSafeInteger(start) ||
      !Number.isSafeInteger(end) ||
      end <= start ||
      width < 1 ||
      height < 1 ||
      x + width > 32768 ||
      y + height > 32768 ||
      (cues.length > 0 && start < cues[cues.length - 1].end)
    )
      throw new Error('Invalid thumbnail cue');
    cues.push({ start, end, url: url.pathname, x, y, width, height });
    if (cues.length > 10000) throw new Error('Thumbnail timeline too large');
  }
  if (!cues.length) throw new Error('Empty thumbnail timeline');
  return cues;
};
