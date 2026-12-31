import { act, render, renderHook, screen, waitFor } from '@testing-library/react';
import { createElement, useLayoutEffect } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { PlaybackPlan, PlaybackPlanRequest } from '../../platform/velvet/canonicalScenesSdk';
import { PlaybackRestartRequiredError } from '../../platform/velvet/playbackRestart';

const mocks = vi.hoisted(() => ({
  acquirePlaybackSession: vi.fn(),
  markPlaybackSessionDead: vi.fn(),
  prepareBrowserPlaybackRequest: vi.fn(),
  resolvePlaybackProbeSource: vi.fn(),
}));

vi.mock('../../platform/velvet/playbackSessions', () => ({
  acquirePlaybackSession: mocks.acquirePlaybackSession,
  markPlaybackSessionDead: mocks.markPlaybackSessionDead,
}));
vi.mock('../../platform/velvet/browserPlayback', () => ({
  prepareBrowserPlaybackRequest: mocks.prepareBrowserPlaybackRequest,
}));
vi.mock('../../platform/velvet/playbackProbeSource', () => ({
  resolvePlaybackProbeSource: mocks.resolvePlaybackProbeSource,
}));

import { useCanonicalPlaybackSource } from '../useCanonicalPlaybackSource';

const plan = (sessionId: string, networkCap?: PlaybackPlan['networkCap']) =>
  ({
    sessionId,
    rendition: { id: 'rendition' },
    streamPlan: { video: { action: 'transcode' } },
    masterManifestUrl: `/api/v1/playback-sessions/${sessionId}/master.m3u8`,
    ...(networkCap ? { networkCap } : {}),
  }) as unknown as PlaybackPlan;

const serve = (...plans: Array<PlaybackPlan | Promise<PlaybackPlan>>) =>
  plans.map((next) => {
    const lease = { ready: Promise.resolve(next), release: vi.fn() };
    mocks.acquirePlaybackSession.mockReturnValueOnce(lease);
    return lease;
  });

const selection = { sceneId: 'scene', presentationId: 'presentation' };
const mount = () => renderHook(() => useCanonicalPlaybackSource(selection));

describe('useCanonicalPlaybackSource network shifts', () => {
  beforeEach(() => {
    mocks.prepareBrowserPlaybackRequest.mockImplementation(
      async (
        _edition: string,
        _presentation: string,
        _rendition: string,
        options: Pick<PlaybackPlanRequest, 'network' | 'startPositionMs' | 'audioStreamIndex'>
      ) => ({
        network: options.network,
        startPositionMs: options.startPositionMs,
        ...(options.audioStreamIndex ? { audioStreamIndex: options.audioStreamIndex } : {}),
      })
    );
  });

  afterEach(() => {
    vi.resetAllMocks();
    vi.useRealTimers();
  });

  it('downshifts at the current position, names the switch and ends the old session after', async () => {
    const replacement = Promise.withResolvers<PlaybackPlan>();
    const [firstLease] = serve(plan('first'), replacement.promise);
    const { result } = mount();
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('first'));

    await act(async () => {
      expect(result.current.shiftNetwork('down', 754.2, 3200)).toBe(true);
      expect(result.current.shiftNetwork('down', 754.2, 3200)).toBe(false);
    });
    // The first stream plays on while the new session is prepared.
    expect(result.current.switching).toBe('lowering_quality');
    expect(result.current.stage).toBeNull();
    expect(result.current.plan?.sessionId).toBe('first');
    expect(firstLease.release).not.toHaveBeenCalled();
    expect(mocks.acquirePlaybackSession).toHaveBeenLastCalledWith(
      'scene',
      {
        startPositionMs: 754_200,
        network: { action: 'down', fromSessionId: 'first', measuredKbps: 3200 },
      },
      expect.objectContaining({ replace: false })
    );
    expect(mocks.markPlaybackSessionDead).not.toHaveBeenCalled();

    await act(async () =>
      replacement.resolve(plan('second', { bitrate: 4_000_000, canStepUp: true }))
    );
    expect(result.current.plan?.sessionId).toBe('second');
    expect(result.current.startPosition).toBe(754.2);
    expect(result.current.switching).toBeNull();
    expect(firstLease.release).toHaveBeenCalledTimes(1);
    expect(mocks.markPlaybackSessionDead).toHaveBeenCalledWith('first');
    expect(result.current.canStepUp).toBe(true);
  });

  it('swaps to a picked audio stream at the live playhead, keeping the current stream until then', async () => {
    const audioSession = Promise.withResolvers<PlaybackPlan>();
    const [firstLease] = serve(plan('first'), audioSession.promise);
    let playhead = 12;
    const { result, rerender } = renderHook(
      (props: { audioStreamIndex?: number }) =>
        useCanonicalPlaybackSource({ ...selection, ...props, currentPosition: () => playhead }),
      { initialProps: {} as { audioStreamIndex?: number } }
    );
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('first'));
    playhead = 300.5;
    rerender({ audioStreamIndex: 2 });
    await waitFor(() => expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(2));
    expect(mocks.acquirePlaybackSession).toHaveBeenLastCalledWith(
      'scene',
      { startPositionMs: 300_500, audioStreamIndex: 2 },
      expect.objectContaining({ replace: false })
    );
    expect(result.current.plan?.sessionId).toBe('first');
    expect(firstLease.release).not.toHaveBeenCalled();
    playhead = 302;
    await act(async () => audioSession.resolve(plan('second')));
    expect(result.current.plan?.sessionId).toBe('second');
    expect(result.current.startPosition).toBe(302);
    expect(firstLease.release).toHaveBeenCalledTimes(1);
  });

  it('notes a seek outside the stream while its session is prepared, and keeps its target through a version switch', async () => {
    const seekSession = Promise.withResolvers<PlaybackPlan>();
    const versionSession = Promise.withResolvers<PlaybackPlan>();
    serve(plan('first'), seekSession.promise, versionSession.promise);
    let playhead = 40;
    const { result, rerender } = renderHook(
      (props: { renditionId: string }) =>
        useCanonicalPlaybackSource({ ...selection, ...props, currentPosition: () => playhead }),
      { initialProps: { renditionId: 'one' } }
    );
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('first'));

    await act(async () => result.current.restartAt(900));
    expect(result.current.plan?.sessionId).toBe('first');
    expect(result.current.switching).toBe('preparing');
    playhead = 44;
    rerender({ renditionId: 'two' });
    await waitFor(() => expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(3));
    expect(mocks.acquirePlaybackSession).toHaveBeenLastCalledWith(
      'scene',
      expect.objectContaining({ startPositionMs: 900_000 }),
      expect.anything()
    );
    await act(async () => versionSession.resolve(plan('second')));
    expect(result.current.plan?.sessionId).toBe('second');
    expect(result.current.startPosition).toBe(900);
    expect(result.current.switching).toBeNull();
  });

  it('keeps the step-up lockout when a new session remounts the player', async () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(0);
    serve(
      plan('first'),
      plan('capped', { bitrate: 4_000_000, canStepUp: true }),
      plan('raised', { bitrate: 8_000_000, canStepUp: true }),
      plan('lowered', { bitrate: 4_000_000, canStepUp: true })
    );
    let playback!: ReturnType<typeof useCanonicalPlaybackSource>;
    function PlayerHost() {
      const source = useCanonicalPlaybackSource(selection);
      useLayoutEffect(() => {
        playback = source;
      });
      return source.plan
        ? createElement('video', {
            key: source.plan.sessionId,
            'data-testid': source.plan.sessionId,
          })
        : null;
    }
    render(createElement(PlayerHost));
    await screen.findByTestId('first');
    expect(playback.shiftNetwork('up', 1)).toBe(false);
    await act(async () => expect(playback.shiftNetwork('down', 2)).toBe(true));
    const cappedPlayer = screen.getByTestId('capped');

    await act(async () => expect(playback.shiftNetwork('up', 600)).toBe(true));
    const raisedPlayer = screen.getByTestId('raised');
    expect(raisedPlayer).not.toBe(cappedPlayer);
    expect(mocks.acquirePlaybackSession).toHaveBeenLastCalledWith(
      'scene',
      { startPositionMs: 600_000, network: { action: 'up', fromSessionId: 'capped' } },
      expect.anything()
    );

    vi.setSystemTime(60_000);
    await act(async () => expect(playback.shiftNetwork('down', 660)).toBe(true));
    expect(screen.getByTestId('lowered')).not.toBe(raisedPlayer);
    expect(playback.canStepUp).toBe(false);
    expect(playback.shiftNetwork('up', 1300)).toBe(false);
  });

  it('stops lowering once the cap no longer falls', async () => {
    serve(
      plan('first'),
      plan('floor', { bitrate: 1_500_000, canStepUp: true }),
      plan('still', { bitrate: 1_500_000, canStepUp: true })
    );
    const { result } = mount();
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('first'));

    await act(async () => expect(result.current.shiftNetwork('down', 10)).toBe(true));
    expect(result.current.plan?.sessionId).toBe('floor');
    await act(async () => expect(result.current.shiftNetwork('down', 20)).toBe(true));
    expect(result.current.plan?.sessionId).toBe('still');
    expect(result.current.shiftNetwork('down', 30)).toBe(false);
    expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(3);
  });

  it.each(['restartAt', 'retry'] as const)(
    'allows another downshift when %s replaces the emergency plan at a higher cap',
    async (restart) => {
      const emergency = { bitrate: 2_000_000, canStepUp: true };
      serve(
        plan('first', emergency),
        plan('still', emergency),
        plan('immediate', emergency),
        plan('probe', { bitrate: 4_000_000, canStepUp: true }),
        plan('lowered', emergency)
      );
      const { result } = mount();
      await waitFor(() => expect(result.current.plan?.sessionId).toBe('first'));
      await act(async () => expect(result.current.shiftNetwork('down', 10)).toBe(true));
      expect(result.current.plan?.sessionId).toBe('still');

      await act(async () => result.current[restart](20));
      expect(result.current.plan?.sessionId).toBe('immediate');
      expect(result.current.shiftNetwork('down', 30)).toBe(false);

      // The server retries full-frame VR on a later session without an explicit step-up.
      await act(async () => result.current[restart](400));
      expect(result.current.plan?.sessionId).toBe('probe');
      await act(async () => expect(result.current.shiftNetwork('down', 420)).toBe(true));
      expect(result.current.plan?.sessionId).toBe('lowered');
      expect(mocks.acquirePlaybackSession).toHaveBeenLastCalledWith(
        'scene',
        expect.objectContaining({ network: { action: 'down', fromSessionId: 'probe' } }),
        expect.anything()
      );
    }
  );

  it('allows a downshift after stepping up from the floor and locks out further step-ups', async () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(0);
    serve(
      plan('first', { bitrate: 1_500_000, canStepUp: true }),
      plan('floor', { bitrate: 1_500_000, canStepUp: true }),
      plan('raised', { bitrate: 4_000_000, canStepUp: true }),
      plan('lowered', { bitrate: 1_500_000, canStepUp: true })
    );
    const { result } = mount();
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('first'));
    await act(async () => expect(result.current.shiftNetwork('down', 10)).toBe(true));
    expect(result.current.plan?.sessionId).toBe('floor');
    expect(result.current.shiftNetwork('down', 20)).toBe(false);

    await act(async () => expect(result.current.shiftNetwork('up', 600)).toBe(true));
    expect(result.current.plan?.sessionId).toBe('raised');

    vi.setSystemTime(60_000);
    await act(async () => expect(result.current.shiftNetwork('down', 660)).toBe(true));
    expect(result.current.plan?.sessionId).toBe('lowered');
    expect(result.current.canStepUp).toBe(false);
    expect(result.current.shiftNetwork('up', 1300)).toBe(false);
  });

  it.each([
    ['disabled', { ...selection, enabled: false }],
    ['missing its scene', { ...selection, sceneId: undefined }],
  ] as const)(
    'clears the downshift stage when playback resumes after being %s',
    async (_, inactive) => {
      const replacement = Promise.withResolvers<PlaybackPlan>();
      serve(plan('first'), replacement.promise, plan('resumed'));
      const stages: Array<
        | ReturnType<typeof useCanonicalPlaybackSource>['stage']
        | ReturnType<typeof useCanonicalPlaybackSource>['switching']
      > = [];
      const { result, rerender } = renderHook(
        (options: Parameters<typeof useCanonicalPlaybackSource>[0]) => {
          const source = useCanonicalPlaybackSource(options);
          useLayoutEffect(() => {
            stages.push(source.stage, source.switching);
          });
          return source;
        },
        { initialProps: selection }
      );
      await waitFor(() => expect(result.current.plan?.sessionId).toBe('first'));
      await act(async () => expect(result.current.shiftNetwork('down', 10)).toBe(true));
      expect(result.current.switching).toBe('lowering_quality');

      rerender(inactive);
      expect(result.current.stage).toBeNull();
      expect(result.current.switching).toBeNull();
      stages.length = 0;
      rerender(selection);

      await waitFor(() => expect(result.current.plan?.sessionId).toBe('resumed'));
      expect(stages).toContain('preparing');
      expect(stages).not.toContain('lowering_quality');
    }
  );

  it.each([
    ['down', new Error('Playback plan request failed')],
    ['up', new Error('Playback plan request failed')],
    ['down', new PlaybackRestartRequiredError()],
  ] as const)(
    'replans at the current position when a %s shift fails (%s)',
    async (action, error) => {
      const interrupted = Promise.withResolvers<PlaybackPlan>();
      const recovered = Promise.withResolvers<PlaybackPlan>();
      serve(
        plan('first', { bitrate: 4_000_000, canStepUp: true }),
        interrupted.promise,
        recovered.promise
      );
      const { result } = mount();
      await waitFor(() => expect(result.current.plan?.sessionId).toBe('first'));

      await act(async () => expect(result.current.shiftNetwork(action, 754.2)).toBe(true));
      if (action === 'down') expect(result.current.switching).toBe('lowering_quality');
      await act(async () => interrupted.reject(error));

      // The first stream still plays while the plain replan is prepared.
      expect(result.current.failed).toBe(false);
      expect(result.current.stage).toBeNull();
      expect(result.current.plan?.sessionId).toBe('first');
      expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(3);
      expect(mocks.acquirePlaybackSession).toHaveBeenLastCalledWith(
        'scene',
        { startPositionMs: 754_200, network: undefined },
        expect.anything()
      );

      await act(async () => recovered.resolve(plan('recovered')));
      expect(result.current.plan?.sessionId).toBe('recovered');
      expect(result.current.startPosition).toBe(754.2);
      expect(result.current.failure).toBeNull();
      expect(result.current.stage).toBeNull();
      expect(mocks.markPlaybackSessionDead).not.toHaveBeenCalled();
    }
  );
});
