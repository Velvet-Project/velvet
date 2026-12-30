import { useEffect, useState } from 'react';
import type { PlaybackLoadingStage } from './loadingStage';
import { playsNativeHls, watchStandstill } from './standstill';

type MediaStage = Extract<PlaybackLoadingStage, 'connecting' | 'buffering'>;

/**
 * The media element's loading stage, from its own events, so it holds for hls.js
 * (MSE on the same element) and native HLS alike:
 *
 * - `connecting` from a source the viewer wants played (autoplay, or a `play` request) until the
 *   element can play (`canplay`, `playing`, or readiness already at HAVE_FUTURE_DATA).
 * - `buffering` when it fires `waiting` while playing after that, until `playing`, `canplay`,
 *   `pause`, `ended`, or time advancing with data again. In WebKit's own HLS player also while the
 *   position stands still, whatever the events say, and until a seek it waits in is done.
 *
 * A new load (`emptied`, `loadstart`) starts over at `connecting`.
 */
export function useMediaElementStage(
  video: HTMLVideoElement | null,
  source: string,
  autoPlay: boolean
): MediaStage | null {
  const [stage, setStage] = useState<MediaStage | null>(null);
  useEffect(() => {
    if (!video || !source) {
      setStage(null);
      return;
    }
    const canPlay = () => video.readyState >= HTMLMediaElement.HAVE_FUTURE_DATA;
    // WebKit's own HLS player says `canplay` at once in a seek that then hangs without data.
    const seeksOn = () => video.seeking && playsNativeHls(video);
    let wantsPlay = autoPlay || !video.paused;
    let started = canPlay();
    let waiting = false;
    let standing = false;
    const update = () =>
      setStage(
        !started ? (wantsPlay ? 'connecting' : null) : waiting || standing ? 'buffering' : null
      );
    const setStanding = (next: boolean) => {
      if (standing === next) return;
      standing = next;
      update();
    };
    const stopWatching = watchStandstill(video, {
      onStand: () => setStanding(true),
      onStuckStart: () => setStanding(true),
      onMove: () => setStanding(false),
      onRelease: () => setStanding(false),
    });
    const onPlay = () => {
      wantsPlay = true;
      update();
    };
    const onPause = () => {
      wantsPlay = false;
      waiting = false;
      update();
    };
    const onCanPlay = () => {
      started = true;
      if (!seeksOn()) waiting = false;
      update();
    };
    const onWaiting = () => {
      if (started && !video.paused) waiting = true;
      update();
    };
    const onTimeUpdate = () => {
      if (waiting && canPlay() && !video.paused && !seeksOn()) {
        waiting = false;
        update();
      }
    };
    const onEnded = () => {
      waiting = false;
      update();
    };
    const onNewLoad = () => {
      started = canPlay();
      waiting = false;
      update();
    };
    const listeners: Array<[string, () => void]> = [
      ['play', onPlay],
      ['pause', onPause],
      ['canplay', onCanPlay],
      ['playing', onCanPlay],
      ['waiting', onWaiting],
      ['timeupdate', onTimeUpdate],
      ['ended', onEnded],
      ['emptied', onNewLoad],
      ['loadstart', onNewLoad],
    ];
    for (const [type, listener] of listeners) video.addEventListener(type, listener);
    update();
    return () => {
      stopWatching();
      for (const [type, listener] of listeners) video.removeEventListener(type, listener);
    };
  }, [autoPlay, source, video]);
  return stage;
}
