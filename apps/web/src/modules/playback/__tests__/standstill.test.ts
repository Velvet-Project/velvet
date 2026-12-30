import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { fakeMediaElement, NATIVE_HLS } from '../../../test/fakeMediaElement';
import { watchStandstill } from '../standstill';

const setup = (source = NATIVE_HLS) => {
  const media = fakeMediaElement();
  media.state.currentSrc = source;
  const onStand = vi.fn();
  const onMove = vi.fn();
  const onRelease = vi.fn();
  const onStuckStart = vi.fn();
  const stop = watchStandstill(media.video, { onStand, onMove, onRelease, onStuckStart });
  return { media, onStand, onMove, onRelease, onStuckStart, stop };
};
/** Playing well, as before each case. */
const playing = () => {
  const watched = setup();
  watched.media.start();
  watched.media.play(3_000);
  watched.media.state.readyState = 3;
  watched.onRelease.mockClear();
  return watched;
};
const hide = (state: DocumentVisibilityState) =>
  vi.spyOn(document, 'visibilityState', 'get').mockReturnValue(state);

describe('watchStandstill', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(0);
  });
  afterEach(() => {
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  it('tells once that the position stands, since when, and when it moves again', () => {
    const { media, onStand, onMove, onRelease } = playing();
    vi.advanceTimersByTime(750);
    expect(onStand).not.toHaveBeenCalled();
    vi.advanceTimersByTime(60_000);
    expect(onStand).toHaveBeenCalledTimes(1);
    expect(onStand).toHaveBeenCalledWith(3_000);
    onMove.mockClear();
    media.play(250);
    expect(onMove).toHaveBeenCalledTimes(1);
    expect(onRelease).not.toHaveBeenCalled();
  });

  it.each(['blob:https://velvet.test/1', 'https://velvet.test/original.mp4', ''])(
    'leaves another player alone: %s',
    (source) => {
      const { media, onStand, onMove } = setup(source);
      media.start();
      media.play(3_000);
      vi.advanceTimersByTime(60_000);
      expect(onStand).not.toHaveBeenCalled();
      expect(onMove).not.toHaveBeenCalled();
    }
  );

  it('is no standstill while paused, by the person or the browser', () => {
    const { media, onStand } = playing();
    media.state.paused = true;
    media.fire('pause');
    vi.advanceTimersByTime(60_000);
    expect(onStand).not.toHaveBeenCalled();
  });

  it('is no standstill when the browser refused to start it', () => {
    const { media, onStand, onStuckStart } = setup();
    media.state.readyState = 3;
    vi.advanceTimersByTime(60_000);
    expect(onStand).not.toHaveBeenCalled();
    expect(onStuckStart).not.toHaveBeenCalled();
  });

  it('is no standstill during a seek, nor before the picture moves after it', () => {
    const { media, onStand } = playing();
    media.state.seeking = true;
    media.fire('seeking');
    media.state.currentTime = 100;
    vi.advanceTimersByTime(60_000);
    media.state.seeking = false;
    media.fire('seeked');
    vi.advanceTimersByTime(60_000);
    expect(onStand).not.toHaveBeenCalled();
    media.play(500);
    vi.advanceTimersByTime(1_000);
    expect(onStand).toHaveBeenCalledTimes(1);
  });

  it('is no standstill in a hidden page, nor right after it is shown', () => {
    const { media, onStand } = playing();
    const visibility = hide('hidden');
    vi.advanceTimersByTime(60_000);
    visibility.mockReturnValue('visible');
    vi.advanceTimersByTime(60_000);
    expect(onStand).not.toHaveBeenCalled();
    media.play(500);
    vi.advanceTimersByTime(1_000);
    expect(onStand).toHaveBeenCalledTimes(1);
  });

  it('is no standstill at the end', () => {
    const { media, onStand } = playing();
    media.state.ended = true;
    media.fire('ended');
    vi.advanceTimersByTime(60_000);
    expect(onStand).not.toHaveBeenCalled();
  });

  it('is no standstill while a decoder starts slowly', () => {
    const { media, onStand, onStuckStart } = setup();
    media.start();
    vi.advanceTimersByTime(60_000);
    expect(onStand).not.toHaveBeenCalled();
    expect(onStuckStart).not.toHaveBeenCalled();
  });

  it('gives another speed a new second, and a speed of zero is no standstill', () => {
    const { media, onStand } = playing();
    vi.advanceTimersByTime(750);
    media.video.playbackRate = 2;
    media.fire('ratechange');
    vi.advanceTimersByTime(750);
    expect(onStand).not.toHaveBeenCalled();
    media.video.playbackRate = 0;
    vi.advanceTimersByTime(60_000);
    expect(onStand).not.toHaveBeenCalled();
  });

  it('is no standstill while it is cast to another device', () => {
    const { media, onStand } = playing();
    Object.assign(media.video, { webkitCurrentPlaybackTargetIsWireless: true });
    vi.advanceTimersByTime(60_000);
    expect(onStand).not.toHaveBeenCalled();
  });

  it('is no standstill when the device slept', () => {
    const { media, onStand } = playing();
    vi.setSystemTime(Date.now() + 3_600_000);
    vi.advanceTimersByTime(5_000);
    expect(onStand).not.toHaveBeenCalled();
    media.play(500);
    vi.advanceTimersByTime(1_000);
    expect(onStand).toHaveBeenCalledTimes(1);
  });

  it('takes what it moved before it said that it waits for no movement after it', () => {
    const { media, onStand, onMove } = playing();
    onMove.mockClear();
    vi.advanceTimersByTime(100);
    media.state.currentTime += 0.105;
    media.fire('waiting');
    expect(onMove).toHaveBeenCalledTimes(1);
    vi.advanceTimersByTime(10_000);
    expect(onMove).toHaveBeenCalledTimes(1);
    expect(onStand).toHaveBeenCalledExactlyOnceWith(3_100);
  });

  it('takes the small step back after it stopped for no movement', () => {
    const { media, onStand, onMove, onRelease } = playing();
    onMove.mockClear();
    vi.advanceTimersByTime(500);
    media.state.currentTime -= 0.097;
    vi.advanceTimersByTime(250);
    expect(onStand).not.toHaveBeenCalled();
    // The standstill goes on from when it stopped.
    vi.advanceTimersByTime(250);
    expect(onStand).toHaveBeenCalledExactlyOnceWith(3_000);
    media.state.currentTime -= 0.097;
    vi.advanceTimersByTime(5_000);
    expect(onStand).toHaveBeenCalledTimes(1);
    expect(onMove).not.toHaveBeenCalled();
    expect(onRelease).not.toHaveBeenCalled();
    // The least movement from there ends it.
    media.state.currentTime += 0.01;
    vi.advanceTimersByTime(250);
    expect(onMove).toHaveBeenCalledTimes(1);
  });

  it('starts over at a short jump back by the person or a short loop', () => {
    const { media, onStand, onRelease } = playing();
    vi.advanceTimersByTime(500);
    media.state.currentTime -= 0.3;
    media.fire('seeking');
    media.fire('seeked');
    expect(onRelease).toHaveBeenCalled();
    vi.advanceTimersByTime(5_000);
    expect(onStand).not.toHaveBeenCalled();
  });

  it('takes the jump back at the end of a loop for movement', () => {
    const { media, onStand } = playing();
    vi.advanceTimersByTime(750);
    media.state.currentTime = 1;
    vi.advanceTimersByTime(750);
    expect(onStand).not.toHaveBeenCalled();
  });

  it('is no standstill while it has enough data: then the decoder is slow', () => {
    const { media, onStand } = playing();
    media.state.readyState = 4;
    vi.advanceTimersByTime(60_000);
    expect(onStand).not.toHaveBeenCalled();
  });

  it('is no standstill at the end of a cut-off clip, nor on the way back to its start', () => {
    const { media, onStand, onStuckStart } = playing();
    media.state.paused = true;
    media.fire('pause');
    vi.advanceTimersByTime(60_000);
    media.state.seeking = true;
    media.state.currentTime = 1;
    media.fire('seeking');
    vi.advanceTimersByTime(500);
    media.state.seeking = false;
    media.fire('seeked');
    media.state.paused = false;
    media.fire('play');
    vi.advanceTimersByTime(3_000);
    media.play(5_000);
    expect(onStand).not.toHaveBeenCalled();
    expect(onStuckStart).not.toHaveBeenCalled();
  });

  it.each([
    [
      'pause and play',
      (media: ReturnType<typeof fakeMediaElement>) => {
        media.state.paused = true;
        media.fire('pause');
        vi.advanceTimersByTime(1_000);
        media.state.paused = false;
        media.fire('play');
        media.fire('playing');
      },
    ],
    [
      'another tab and back',
      () => {
        const visibility = hide('hidden');
        vi.advanceTimersByTime(1_000);
        visibility.mockReturnValue('visible');
      },
    ],
    [
      'a jump',
      (media: ReturnType<typeof fakeMediaElement>) => {
        media.fire('seeking');
        media.state.currentTime = 100;
        media.fire('seeked');
      },
    ],
  ])('still tells of a picture that stands after %s, ten seconds later', (_name, meanwhile) => {
    const { media, onStuckStart } = playing();
    vi.advanceTimersByTime(3_000);
    meanwhile(media);
    vi.advanceTimersByTime(9_500);
    expect(onStuckStart).not.toHaveBeenCalled();
    vi.advanceTimersByTime(750);
    expect(onStuckStart).toHaveBeenCalledTimes(1);
  });

  it('gives a player whose data runs short again a new second', () => {
    const { media, onStand } = playing();
    media.state.readyState = 4;
    vi.advanceTimersByTime(3_000);
    media.state.readyState = 3;
    vi.advanceTimersByTime(750);
    expect(onStand).not.toHaveBeenCalled();
    vi.advanceTimersByTime(500);
    expect(onStand).toHaveBeenCalledExactlyOnceWith(Date.now() - 1_250);
  });

  it('is no standstill after a failure', () => {
    const { media, onStand } = playing();
    Object.defineProperty(media.video, 'error', { value: { code: 2 } });
    vi.advanceTimersByTime(60_000);
    expect(onStand).not.toHaveBeenCalled();
  });

  it.each(['pause', 'seeking', 'emptied'])('ends with %s', (name) => {
    const { media, onStand, onRelease } = playing();
    vi.advanceTimersByTime(2_000);
    expect(onStand).toHaveBeenCalledTimes(1);
    expect(onRelease).not.toHaveBeenCalled();
    media.fire(name);
    expect(onRelease).toHaveBeenCalledWith(Date.now());
    vi.advanceTimersByTime(60_000);
    expect(onStand).toHaveBeenCalledTimes(1);
  });

  it('tells of a start that has its first picture but does not begin, every ten seconds', () => {
    const { media, onStuckStart } = setup();
    media.state.paused = false;
    media.fire('play');
    vi.advanceTimersByTime(30_000);
    media.state.readyState = 1;
    vi.advanceTimersByTime(30_000);
    expect(onStuckStart).not.toHaveBeenCalled();
    media.state.readyState = 2;
    vi.advanceTimersByTime(9_750);
    expect(onStuckStart).not.toHaveBeenCalled();
    vi.advanceTimersByTime(250);
    expect(onStuckStart).toHaveBeenCalledTimes(1);
    vi.advanceTimersByTime(10_000);
    expect(onStuckStart).toHaveBeenCalledTimes(2);
    media.state.readyState = 4;
    media.play(1_000);
    media.state.readyState = 2;
    vi.advanceTimersByTime(60_000);
    expect(onStuckStart).toHaveBeenCalledTimes(2);
    media.fire('emptied');
    vi.advanceTimersByTime(10_000);
    expect(onStuckStart).toHaveBeenCalledTimes(3);
  });

  it('stops when told to', () => {
    const { onStand, stop } = playing();
    stop();
    vi.advanceTimersByTime(60_000);
    expect(onStand).not.toHaveBeenCalled();
  });
});
