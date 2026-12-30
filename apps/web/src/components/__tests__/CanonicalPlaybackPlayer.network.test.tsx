import React, { useLayoutEffect, useState } from 'react';
import { act, cleanup, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

import CanonicalPlaybackPlayer from '../CanonicalPlaybackPlayer';
import { clearPlaybackSessions } from '../../platform/velvet/playbackSessions';
import { clearPlaybackRestartBudgets } from '../../platform/velvet/playbackRestart';
import {
  isCanonicalPlaybackReady,
  resolveCanonicalPlayback,
  revokeCanonicalPlayback,
  type PlaybackPlan,
} from '../../platform/velvet/canonicalScenesSdk';
import { fakeMediaElement, NATIVE_HLS } from '../../test/fakeMediaElement';
import { fakeResourceTiming } from '../../test/fakeResourceTiming';
import type { NetworkShiftSource } from '../../hooks/useNetworkQuality';

const scene = '00000000-0000-4000-8000-000000000042';
const plan = (session: string, networkCap?: PlaybackPlan['networkCap']) =>
  ({
    sessionId: session,
    editionId: 'edition',
    intent: 'transcode',
    startPositionMs: 0,
    presentation: { id: 'presentation', viewMode: 'native' },
    rendition: { id: 'rendition', durationMs: 3_600_000, bitrate: 20_000_000 },
    masterManifestUrl: `/api/v1/playback-sessions/${session}/master.m3u8`,
    networkCap,
  }) as PlaybackPlan;

vi.mock('../../platform/velvet/canonicalScenesSdk', () => ({
  resolveCanonicalPlayback: vi.fn(),
  resolveCanonicalSceneAlias: vi.fn(),
  isCanonicalPlaybackReady: vi.fn(),
  revokeCanonicalPlayback: vi.fn().mockResolvedValue(undefined),
}));

interface PlayerProps {
  src: string;
  initialPosition?: number;
  network?: NetworkShiftSource;
  switchingStage?: string | null;
}

// Wires the caller's session to the network watcher as VidstackVideoPlayer does.
const player = vi.hoisted(() => ({ native: false }));
const players = new Map<string, ReturnType<typeof fakeMediaElement>>();
vi.mock('../VidstackVideoPlayer', async () => {
  const { useNetworkQuality } = await import('../../hooks/useNetworkQuality');
  const { planStreamBitrate } = await import('../../platform/velvet/networkThroughput');
  return {
    default: function MockPlayer({ src, initialPosition, network, switchingStage }: PlayerProps) {
      const [media] = useState(fakeMediaElement);
      useLayoutEffect(() => {
        players.set(src, media);
      }, [media, src]);
      useNetworkQuality(media.video, {
        enabled: Boolean(network?.plan),
        immersive: player.native,
        converted: player.native,
        canStepUp: Boolean(network?.canStepUp),
        bitrate: planStreamBitrate(network?.plan),
        hlsBandwidth: src.endsWith('.m3u8') && !player.native ? () => 3_200_000 : undefined,
        stepUp: network?.stepUp,
        onDown: (kbps) => network?.shiftNetwork('down', media.video.currentTime, kbps),
        onUp: () => network?.shiftNetwork('up', media.video.currentTime),
      });
      return (
        <div
          data-testid="player"
          data-src={src}
          data-initial={initialPosition}
          data-switching={switchingStage ?? ''}
        />
      );
    },
  };
});

const renderPlayer = (versionPinned = false) =>
  render(
    <CanonicalPlaybackPlayer
      sceneId={scene}
      editionId="edition"
      presentationId="presentation"
      renditionId="rendition"
      title="Scene"
      prominent
      versionPinned={versionPinned}
    />
  );

const findPlayer = async (session: PlaybackPlan) => {
  await vi.waitFor(() =>
    expect(screen.getByTestId('player')).toHaveAttribute('data-src', session.masterManifestUrl)
  );
  const media = players.get(session.masterManifestUrl);
  if (!media) throw new Error(`Missing media for ${session.sessionId}`);
  return media;
};

const request = (index: number) => vi.mocked(resolveCanonicalPlayback).mock.calls[index]?.[1];

beforeEach(() => {
  vi.useFakeTimers();
  vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(true);
});

afterEach(() => {
  cleanup();
  player.native = false;
  clearPlaybackSessions();
  clearPlaybackRestartBudgets();
  players.clear();
  vi.mocked(resolveCanonicalPlayback).mockReset();
  vi.clearAllMocks();
  vi.useRealTimers();
});

it('lowers quality at the viewer position, keeps the pin, and shows the switch status', async () => {
  const first = plan('first');
  const second = {
    ...plan('second', { bitrate: 1_600_000, canStepUp: true }),
    startPositionMs: 754_000,
  };
  const replacement = Promise.withResolvers<PlaybackPlan>();
  vi.mocked(resolveCanonicalPlayback)
    .mockResolvedValueOnce(first)
    .mockReturnValueOnce(replacement.promise);
  await act(async () => {
    renderPlayer(true);
  });

  const media = await findPlayer(first);
  media.state.currentTime = 754;
  await act(async () => {
    media.start();
    media.wait(100);
    media.wait(100);
    media.wait(100);
  });
  // The first stream plays on, named as switching, while the new session is prepared.
  expect(screen.getByTestId('player')).toHaveAttribute('data-src', first.masterManifestUrl);
  expect(screen.getByTestId('player')).toHaveAttribute('data-switching', 'lowering_quality');
  expect(request(1)).toMatchObject({
    network: { action: 'down', fromSessionId: 'first', measuredKbps: 3200 },
    startPositionMs: 754_000,
    renditionId: 'rendition',
  });
  expect(revokeCanonicalPlayback).not.toHaveBeenCalledWith('first');

  await act(async () => replacement.resolve(second));
  await findPlayer(second);
  expect(screen.getByTestId('player')).toHaveAttribute('data-initial', '754');
  expect(screen.getByTestId('player')).toHaveAttribute('data-switching', '');
  expect(revokeCanonicalPlayback).toHaveBeenCalledWith('first');
});

it('carries the step-up lockout through a source swap and still allows later downshifts', async () => {
  const capped = plan('capped', { bitrate: 1_600_000, canStepUp: true });
  const higher = plan('higher', { bitrate: 3_200_000, canStepUp: true });
  const lower: PlaybackPlan = {
    ...plan('lower', { bitrate: 1_600_000, canStepUp: true }),
    intent: 'direct',
    masterManifestUrl: '/api/v1/playback-sessions/lower/file.mp4',
  };
  const lowest = plan('lowest', { bitrate: 1_500_000, canStepUp: true });
  vi.mocked(resolveCanonicalPlayback)
    .mockResolvedValueOnce(capped)
    .mockResolvedValueOnce(higher)
    .mockResolvedValueOnce(lower)
    .mockResolvedValueOnce(lowest);
  await act(async () => {
    renderPlayer();
  });

  const first = await findPlayer(capped);
  act(() => {
    first.start();
    vi.advanceTimersByTime(599_000);
  });
  expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(1);
  await act(async () => vi.advanceTimersByTimeAsync(1_000));
  expect(request(1)?.network).toEqual({ action: 'up', fromSessionId: 'capped' });

  // The same player swaps to the new stream.
  const replacement = await findPlayer(higher);
  expect(replacement.video).toBe(first.video);
  await act(async () => {
    replacement.start();
    replacement.wait(100);
  });
  expect(request(2)?.network).toMatchObject({ action: 'down', fromSessionId: 'higher' });

  const afterLockout = await findPlayer(lower);
  await act(async () => {
    afterLockout.start();
    await vi.advanceTimersByTimeAsync(600_000);
  });
  expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(3);
  await act(async () => {
    for (let second = 1; second <= 12; second += 1) {
      afterLockout.state.bufferedEnd = second * 0.5;
      vi.advanceTimersByTime(1_000);
    }
    afterLockout.wait(100);
    afterLockout.wait(100);
    afterLockout.wait(100);
  });
  expect(request(3)?.network).toEqual({
    action: 'down',
    fromSessionId: 'lower',
    measuredKbps: 800,
  });
  await findPlayer(lowest);
});

it("goes down step by step in WebKit's own player until a stream begins or none is lower", async () => {
  player.native = true;
  const timing = fakeResourceTiming();
  const caps = [24_900_000, 12_400_000, 6_200_000, 4_000_000, 2_000_000, 2_000_000];
  const steps = caps.map((bitrate, index) => ({
    ...plan(`step-${index}`, { bitrate, canStepUp: true }),
    startPositionMs: 754_000,
  }));
  vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce(plan('first'));
  for (const step of steps) vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce(step);
  await act(async () => {
    renderPlayer();
  });

  const first = await findPlayer(plan('first'));
  first.state.currentSrc = NATIVE_HLS;
  first.state.currentTime = 750;
  await act(async () => {
    first.start();
    first.play(4_000);
    first.state.readyState = 3;
    await vi.advanceTimersByTimeAsync(3_000);
  });
  for (const [index, step] of steps.entries()) {
    expect(request(index + 1)).toMatchObject({
      network: { action: 'down', fromSessionId: index ? `step-${index - 1}` : 'first' },
      startPositionMs: 754_000,
    });
    const media = await findPlayer(step);
    media.state.readyState = 2;
    media.state.bufferedStart = 754;
    media.state.bufferedEnd = 756;
    act(() => {
      media.fire('emptied');
      timing.piece('s', { mbit: 1, ms: 3_000 });
    });
    await act(async () => vi.advanceTimersByTimeAsync(11_000));
  }
  // The last one is no lower than the one before: that is the end of it.
  await act(async () => vi.advanceTimersByTimeAsync(120_000));
  expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(1 + steps.length);
  vi.unstubAllGlobals();
});
