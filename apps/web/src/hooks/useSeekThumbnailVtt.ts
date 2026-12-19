import { useEffect, useState } from 'react';

import { rewriteSeekThumbnailVtt } from '../platform/velvet/canonicalPlaybackSelection';
import { oneEyeThumbnailVtt, type PackedEye } from '../platform/velvet/stereoEye';

// Giving Vidstack the track also loads and decodes a full sprite sheet. Keep
// that work behind the opening frame, even when 'playing' arrives early.
function afterOpeningFrame(video: HTMLVideoElement, load: () => void) {
  let frame: number | undefined;
  let fallback: number | undefined;
  let done = false;
  const stop = () => {
    if (done) return;
    done = true;
    video.removeEventListener('loadeddata', decoded);
    video.removeEventListener('playing', decoded);
    if (frame !== undefined) video.cancelVideoFrameCallback(frame);
    window.clearTimeout(fallback);
  };
  const start = () => {
    if (done) return;
    stop();
    load();
  };
  const decoded = () => {
    if (frame === undefined) start();
    // A paused or background video may never deliver the callback. Bound
    // the wait from frame availability, not from the start of a cold encode.
    else fallback ??= window.setTimeout(start, 1000);
  };
  if (typeof video.requestVideoFrameCallback === 'function') {
    frame = video.requestVideoFrameCallback(() => {
      frame = undefined;
      start();
    });
  }
  video.addEventListener('loadeddata', decoded);
  video.addEventListener('playing', decoded);
  if (video.readyState >= HTMLMediaElement.HAVE_CURRENT_DATA) decoded();
  return stop;
}

/**
 * The player's seek thumbnail track. With `eye`, each sprite cue shows only that eye of the
 * stereo-packed cell; the sprites themselves are unchanged.
 */
export function useSeekThumbnailVtt(
  vttPath: string | undefined,
  eye?: PackedEye,
  openingVideo?: HTMLVideoElement
): string | undefined {
  const [resolved, setResolved] = useState<{ source: string; value: string } | undefined>();
  const eyeLayout = eye?.stereoLayout;
  const eyeIndex = eye?.index;
  // A track belongs to its timeline and the eye it was cut to: a new eye on the same timeline
  // must not show the previous eye's track for even one commit.
  const identity = `${vttPath ?? ''}|${eyeLayout ?? 'whole'}|${eyeIndex ?? ''}`;

  useEffect(() => {
    if (!vttPath) {
      setResolved(undefined);
      return;
    }

    setResolved(undefined);
    let cancelled = false;
    const controller = new AbortController();
    let blobUrl = '';

    const load = async () => {
      try {
        const response = await fetch(vttPath, {
          credentials: 'include',
          priority: 'low',
          signal: controller.signal,
        });
        if (!response.ok) {
          throw new Error('scrubber track unavailable');
        }
        const text = await response.text();
        if (cancelled) return;
        const rewritten = oneEyeThumbnailVtt(
          rewriteSeekThumbnailVtt(text, new URL(vttPath, window.location.href).href),
          eyeLayout && eyeIndex !== undefined
            ? { stereoLayout: eyeLayout, index: eyeIndex }
            : undefined
        );
        blobUrl = URL.createObjectURL(new Blob([rewritten], { type: 'text/vtt' }));
        setResolved({ source: identity, value: blobUrl });
      } catch {
        // The player would fetch the raw track itself and show both eyes of a stereo scene.
        if (!cancelled && !eyeLayout) setResolved({ source: identity, value: vttPath });
      }
    };

    const cancelOpening = openingVideo ? afterOpeningFrame(openingVideo, load) : undefined;
    if (!openingVideo) void load();

    return () => {
      cancelled = true;
      cancelOpening?.();
      controller.abort();
      if (blobUrl) URL.revokeObjectURL(blobUrl);
    };
  }, [vttPath, eyeLayout, eyeIndex, identity, openingVideo]);

  return resolved && resolved.source === identity ? resolved.value : undefined;
}
