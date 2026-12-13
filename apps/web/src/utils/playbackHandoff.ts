export const handoffPositions = new WeakMap<HTMLMediaElement, () => number | undefined>();

/** The position a replacement player can safely start from before the media is ready. */
export function playbackHandoffPosition(media: HTMLMediaElement): number | undefined {
  const getPosition = handoffPositions.get(media);
  return getPosition ? getPosition() : media.currentTime;
}
