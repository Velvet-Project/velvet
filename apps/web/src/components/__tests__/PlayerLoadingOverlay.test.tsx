import React from 'react';
import { act, fireEvent, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import PlayerLoadingOverlay from '../PlayerLoadingOverlay';
import { fakeMediaElement, NATIVE_HLS } from '../../test/fakeMediaElement';
import {
  PLAYBACK_MEDIA_STAGE_LABEL_AFTER_MS,
  PLAYBACK_STAGE_RETRY_AFTER_MS,
} from '../../modules/playback/loadingStage';

const media = () => {
  const video = document.createElement('video');
  let readyState = 0;
  let paused = true;
  Object.defineProperty(video, 'readyState', { get: () => readyState, configurable: true });
  Object.defineProperty(video, 'paused', { get: () => paused, configurable: true });
  return {
    video,
    set: (next: { readyState?: number; paused?: boolean }) => {
      if (next.readyState !== undefined) readyState = next.readyState;
      if (next.paused !== undefined) paused = next.paused;
    },
  };
};

const announcement = () => screen.getByTestId('video-recovery-announcement').textContent;
const shownStage = () => screen.queryByTestId('player-loading-stage')?.textContent ?? '';
const advance = (ms: number) =>
  act(() => {
    vi.advanceTimersByTime(ms);
  });

describe('PlayerLoadingOverlay stages', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it('names session stages at once, in one polite live region', () => {
    const { rerender } = render(
      <PlayerLoadingOverlay
        video={null}
        source=""
        autoPlay
        sessionStage="preparing"
        recovering={false}
        recoveryFailed={false}
        onRetry={vi.fn()}
      />
    );
    const region = screen.getByTestId('video-recovery-announcement');
    expect(region).toHaveAttribute('role', 'status');
    expect(screen.getAllByRole('status')).toHaveLength(1);
    expect(announcement()).toBe('Preparing…');

    rerender(
      <PlayerLoadingOverlay
        video={null}
        source=""
        autoPlay
        sessionStage="starting_conversion"
        recovering={false}
        recoveryFailed={false}
        onRetry={vi.fn()}
      />
    );
    expect(announcement()).toBe('Preparing…');
    expect(shownStage()).toBe('');
  });

  it('moves from connecting to playing to buffering and back from media events', () => {
    const { video, set } = media();
    render(
      <PlayerLoadingOverlay
        video={video}
        source="/api/v1/playback-sessions/s/master.m3u8"
        autoPlay
        recovering={false}
        recoveryFailed={false}
        onRetry={vi.fn()}
      />
    );
    // The player's own spinner covers a fast start; the stage is named after a second.
    expect(announcement()).toBe('');
    advance(PLAYBACK_MEDIA_STAGE_LABEL_AFTER_MS);
    expect(announcement()).toBe('Connecting…');
    expect(screen.getByTestId('player-loading-stage')).toHaveAttribute('data-stage', 'connecting');

    act(() => {
      set({ readyState: 4, paused: false });
      fireEvent(video, new Event('playing'));
    });
    expect(announcement()).toBe('');
    expect(screen.queryByTestId('player-loading-stage')).toBeNull();

    act(() => {
      set({ readyState: 2 });
      fireEvent(video, new Event('waiting'));
    });
    advance(PLAYBACK_MEDIA_STAGE_LABEL_AFTER_MS - 1);
    expect(announcement()).toBe('');
    advance(1);
    expect(announcement()).toBe('Buffering…');

    act(() => {
      set({ readyState: 4 });
      fireEvent(video, new Event('playing'));
    });
    expect(announcement()).toBe('');

    // A pause while waiting is the viewer's choice, not buffering.
    act(() => {
      set({ readyState: 2 });
      fireEvent(video, new Event('waiting'));
      set({ paused: true });
      fireEvent(video, new Event('pause'));
    });
    advance(PLAYBACK_MEDIA_STAGE_LABEL_AFTER_MS);
    expect(announcement()).toBe('');
  });

  it('does not claim connecting for a source nobody asked to play', () => {
    const { video } = media();
    render(
      <PlayerLoadingOverlay
        video={video}
        source="/master.m3u8"
        autoPlay={false}
        recovering={false}
        recoveryFailed={false}
        onRetry={vi.fn()}
      />
    );
    advance(PLAYBACK_STAGE_RETRY_AFTER_MS);
    expect(announcement()).toBe('');
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
    act(() => {
      fireEvent(video, new Event('play'));
    });
    advance(PLAYBACK_MEDIA_STAGE_LABEL_AFTER_MS);
    expect(announcement()).toBe('Connecting…');
  });

  it('offers a keyboard-reachable Retry once one stage lasts the threshold', async () => {
    const onRetry = vi.fn();
    const { video, set } = media();
    render(
      <PlayerLoadingOverlay
        video={video}
        source="/master.m3u8"
        autoPlay
        recovering={false}
        recoveryFailed={false}
        onRetry={onRetry}
      />
    );
    advance(PLAYBACK_STAGE_RETRY_AFTER_MS - 1);
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
    advance(1);
    const retry = screen.getByRole('button', { name: 'Retry' });

    vi.useRealTimers();
    const user = userEvent.setup();
    await user.tab();
    expect(retry).toHaveFocus();
    await user.keyboard('{Enter}');
    expect(onRetry).toHaveBeenCalledTimes(1);
    vi.useFakeTimers();

    // A new stage starts a new stretch: Retry waits the full threshold again.
    act(() => {
      set({ readyState: 4, paused: false });
      fireEvent(video, new Event('playing'));
      set({ readyState: 2 });
      fireEvent(video, new Event('waiting'));
    });
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
    advance(PLAYBACK_STAGE_RETRY_AFTER_MS);
    expect(screen.getByRole('button', { name: 'Retry' })).toBeInTheDocument();
  });

  it('leaves the player to stream recovery while it reconnects', () => {
    const { video } = media();
    render(
      <PlayerLoadingOverlay
        video={video}
        source="/master.m3u8"
        autoPlay
        recovering
        recoveryFailed={false}
        onRetry={vi.fn()}
      />
    );
    advance(PLAYBACK_STAGE_RETRY_AFTER_MS);
    expect(announcement()).toBe('Reconnecting stream…');
    expect(screen.queryByTestId('player-loading-stage')).toBeNull();
  });

  it("says that it buffers, with Retry, while WebKit's own player stands still but says it plays", () => {
    const media = fakeMediaElement();
    media.state.currentSrc = NATIVE_HLS;
    const onRetry = vi.fn();
    render(
      <PlayerLoadingOverlay
        video={media.video}
        source={NATIVE_HLS}
        autoPlay
        recovering={false}
        recoveryFailed={false}
        onRetry={onRetry}
      />
    );
    act(() => {
      media.start();
      media.play(3_000);
      media.state.readyState = 2;
      media.fire('waiting');
      vi.advanceTimersByTime(300);
      media.state.readyState = 3;
      media.fire('playing');
    });
    expect(shownStage()).toBe('');
    advance(1_000);
    advance(PLAYBACK_MEDIA_STAGE_LABEL_AFTER_MS);
    expect(shownStage()).toBe('Buffering…');
    expect(announcement()).toBe('Buffering…');
    // It goes on saying so.
    act(() => media.fire('playing'));
    advance(PLAYBACK_STAGE_RETRY_AFTER_MS);
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    expect(onRetry).toHaveBeenCalledTimes(1);
    act(() => media.play(500));
    expect(shownStage()).toBe('');
    expect(announcement()).toBe('');
  });

  it('says so again, with Retry, when the person pauses and plays and it still stands', () => {
    const media = fakeMediaElement();
    media.state.currentSrc = NATIVE_HLS;
    render(
      <PlayerLoadingOverlay
        video={media.video}
        source={NATIVE_HLS}
        autoPlay
        recovering={false}
        recoveryFailed={false}
        onRetry={vi.fn()}
      />
    );
    act(() => {
      media.start();
      media.play(3_000);
      media.state.readyState = 2;
      media.fire('waiting');
      vi.advanceTimersByTime(300);
      media.state.readyState = 3;
      media.fire('playing');
      vi.advanceTimersByTime(3_000);
      media.state.paused = true;
      media.fire('pause');
      vi.advanceTimersByTime(2_000);
      // As WebKit did: both at once, and no `waiting` after them.
      media.state.paused = false;
      media.fire('play');
      media.fire('playing');
    });
    expect(shownStage()).toBe('');
    advance(6_500);
    act(() => media.fire('stalled'));
    advance(3_750);
    advance(PLAYBACK_MEDIA_STAGE_LABEL_AFTER_MS);
    expect(shownStage()).toBe('Buffering…');
    advance(PLAYBACK_STAGE_RETRY_AFTER_MS);
    expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy();
    act(() => media.play(500));
    expect(shownStage()).toBe('');
  });

  it("says that it buffers, with Retry, while a seek hangs in WebKit's own player, and after it", () => {
    const media = fakeMediaElement();
    media.state.currentSrc = NATIVE_HLS;
    render(
      <PlayerLoadingOverlay
        video={media.video}
        source={NATIVE_HLS}
        autoPlay
        recovering={false}
        recoveryFailed={false}
        onRetry={vi.fn()}
      />
    );
    // The order of events is WebKit's, on a line that became too slow.
    act(() => {
      media.start();
      media.play(3_000);
      media.state.readyState = 3;
      vi.advanceTimersByTime(1_500);
      media.state.seeking = true;
      media.state.currentTime += 1;
      media.fire('seeking');
      media.state.readyState = 2;
      media.fire('timeupdate');
      media.fire('waiting');
      vi.advanceTimersByTime(90);
      media.state.readyState = 3;
      media.fire('canplay');
      media.fire('timeupdate');
    });
    advance(PLAYBACK_MEDIA_STAGE_LABEL_AFTER_MS);
    expect(shownStage()).toBe('Buffering…');
    advance(PLAYBACK_STAGE_RETRY_AFTER_MS);
    expect(shownStage()).toContain('Buffering…');
    expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy();
    act(() => {
      media.state.seeking = false;
      media.fire('timeupdate');
      media.fire('seeked');
      media.fire('playing');
    });
    expect(shownStage()).toBe('');
    advance(10_250);
    advance(PLAYBACK_MEDIA_STAGE_LABEL_AFTER_MS);
    expect(shownStage()).toBe('Buffering…');
    advance(PLAYBACK_STAGE_RETRY_AFTER_MS);
    expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy();
    act(() => media.play(500));
    expect(shownStage()).toBe('');
  });

  it("keeps saying that it buffers when WebKit's own player steps back a little", () => {
    const media = fakeMediaElement();
    media.state.currentSrc = NATIVE_HLS;
    render(
      <PlayerLoadingOverlay
        video={media.video}
        source={NATIVE_HLS}
        autoPlay
        recovering={false}
        recoveryFailed={false}
        onRetry={vi.fn()}
      />
    );
    act(() => {
      media.start();
      media.play(3_000);
      media.state.readyState = 3;
    });
    advance(1_000);
    advance(PLAYBACK_MEDIA_STAGE_LABEL_AFTER_MS);
    expect(shownStage()).toBe('Buffering…');
    media.state.currentTime -= 0.097;
    for (let look = 0; look < 8; look += 1) {
      advance(250);
      expect(shownStage()).toContain('Buffering…');
    }
    act(() => media.play(500));
    expect(shownStage()).toBe('');
  });
});
