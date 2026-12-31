import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { PlaybackPlan, PlaybackPlanRequest } from '../../platform/velvet/canonicalScenesSdk';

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
import { PlaybackPreparationError } from '../../platform/velvet/playbackPreparation';
import { clearPlaybackRestartBudgets } from '../../platform/velvet/playbackRestart';

type Session = PlaybackPlan | PlaybackPreparationError;

const plan = (action: 'copy' | 'transcode', sessionId: string) =>
  ({
    sessionId,
    rendition: { id: 'rendition' },
    streamPlan: { video: { action } },
    masterManifestUrl: `/api/v1/playback-sessions/${sessionId}/master.m3u8`,
  }) as unknown as PlaybackPlan;

const refusedCopy = () => {
  const error = new PlaybackPreparationError('session_failed', { cause: 'playback_failed' });
  error.refusedCopy = 'rendition';
  return error;
};

/** The sessions the server gives, in order: copies as asked, conversions once a copy failed. */
let copies: Session[];
let conversions: Session[];
const asked = () =>
  mocks.prepareBrowserPlaybackRequest.mock.calls.map(([, , , options]) => ({
    failed: options.directPlayFailed,
    rendition: options.failedRenditionId,
    start: options.startPositionMs,
  }));

const answer = (status: number, code?: string) =>
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => new Response(code ? JSON.stringify({ error: { code } }) : '', { status }))
  );

const open = (options: Partial<Parameters<typeof useCanonicalPlaybackSource>[0]> = {}) =>
  renderHook(() =>
    useCanonicalPlaybackSource({
      sceneId: 'scene',
      editionId: 'edition',
      presentationId: 'presentation',
      renditionId: 'rendition',
      ...options,
    })
  );
type Hook = ReturnType<typeof open>['result'];

const streamFails = async (hook: Hook, position?: number) => {
  let replacing: boolean | undefined;
  await act(async () => {
    replacing = await hook.current.handleSourceFailure(position);
  });
  return replacing;
};

describe('useCanonicalPlaybackSource with a copy the server refused', () => {
  beforeEach(() => {
    copies = [plan('copy', 'copy-1'), plan('copy', 'copy-2')];
    conversions = [plan('transcode', 'converted-1'), plan('transcode', 'converted-2')];
    mocks.resolvePlaybackProbeSource.mockResolvedValue(undefined);
    mocks.prepareBrowserPlaybackRequest.mockImplementation(
      async (_edition, _presentation, renditionId, options) =>
        ({ renditionId, directPlayFailed: options.directPlayFailed }) as PlaybackPlanRequest
    );
    mocks.acquirePlaybackSession.mockImplementation(
      (_scene: string, request: PlaybackPlanRequest) => {
        const next = (request.directPlayFailed ? conversions : copies).shift();
        const ready =
          next instanceof Error ? Promise.reject(next) : Promise.resolve(next as PlaybackPlan);
        ready.catch(() => undefined);
        return { ready, release: vi.fn() };
      }
    );
    answer(409, 'playback_failed');
    vi.spyOn(console, 'warn').mockImplementation(() => undefined);
  });
  afterEach(() => {
    vi.clearAllMocks();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    clearPlaybackRestartBudgets();
  });

  it('goes on converted from the place reached, showing that it waits', async () => {
    let playhead = 41;
    const { result } = open({ currentPosition: () => playhead, audioStreamIndex: 1 });
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('copy-1'));

    let finish: (plan: PlaybackPlan) => void = () => undefined;
    mocks.acquirePlaybackSession.mockImplementationOnce(() => ({
      ready: new Promise<PlaybackPlan>((resolve) => (finish = resolve)),
      release: vi.fn(),
    }));
    // The same failure can be reported twice: one conversion.
    let replacing: boolean[] = [];
    await act(async () => {
      replacing = await Promise.all([
        result.current.handleSourceFailure(41.5),
        result.current.handleSourceFailure(41.5),
      ]);
    });
    expect(replacing).toEqual([true, true]);
    await waitFor(() => expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(2));
    // The page neither covers the picture nor shows a message while it waits.
    expect(result.current.switching).toBe('preparing');
    expect(result.current.failed).toBe(false);
    expect(result.current.plan?.sessionId).toBe('copy-1');
    expect(asked()[1]).toEqual({
      failed: 'stalled_unverified', // Never remembered for the device.
      rendition: 'rendition',
      start: 41_500,
    });
    expect(mocks.prepareBrowserPlaybackRequest.mock.calls[1][3].audioStreamIndex).toBe(1);

    playhead = 42;
    await act(async () => finish(plan('transcode', 'converted-1')));
    expect(result.current.plan?.sessionId).toBe('converted-1');
    expect(result.current.startPosition).toBe(42);
    expect(result.current.switching).toBeNull();
  });

  it('converts a copy refused before its list came, from the saved place', async () => {
    copies = [refusedCopy()];
    const { result } = open({ startPosition: 8 });
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('converted-1'));
    expect(asked()).toEqual([
      { failed: undefined, rendition: undefined, start: 8_000 },
      { failed: 'stalled_unverified', rendition: 'rendition', start: 8_000 },
    ]);
    expect(result.current.failed).toBe(false);
    expect(result.current.startPosition).toBe(8);
  });

  it('tries one conversion while the storage is away, then shows the failure', async () => {
    copies = [refusedCopy()];
    conversions = [new PlaybackPreparationError('conversion_failed')];
    const { result } = open();
    await waitFor(() => expect(result.current.failure).toBe('conversion_failed'));
    expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(2);

    // The storage is back: "Try Again" plays the copy.
    copies = [plan('copy', 'copy-again')];
    act(() => result.current.retry());
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('copy-again'));
    expect(asked()[2]).toEqual({ failed: undefined, rendition: undefined, start: undefined });
    expect(result.current.watchDirectPlay).toBe(true);
    expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(3);
  });

  it('asks for the copy again when a film refused midway fails converted too', async () => {
    const { result } = open();
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('copy-1'));
    expect(await streamFails(result, 41)).toBe(true);
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('converted-1'));
    expect(await streamFails(result, 50)).toBe(false);
    act(() => result.current.retry(50));
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('copy-2'));
    expect(asked()[2]).toEqual({ failed: undefined, rendition: undefined, start: 50_000 });
  });

  it('converts once more for each "Try Again" while the copy stays refused, without a loop', async () => {
    copies = [refusedCopy(), refusedCopy(), refusedCopy()];
    conversions = [
      new PlaybackPreparationError('conversion_failed'),
      new PlaybackPreparationError('conversion_failed'),
      plan('transcode', 'converted'),
    ];
    const { result } = open();
    await waitFor(() => expect(result.current.failure).toBe('conversion_failed'));
    act(() => result.current.retry());
    await waitFor(() => expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(4));
    await waitFor(() => expect(result.current.failure).toBe('conversion_failed'));
    expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(4);
    act(() => result.current.retry());
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('converted'));
    expect(asked().map(({ failed }) => Boolean(failed))).toEqual([
      false,
      true,
      false,
      true,
      false,
      true,
    ]);
  });

  it('keeps a film converted on "Try Again" when the browser could not play its copy', async () => {
    const { result } = open();
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('copy-1'));
    act(() => void result.current.reportDirectPlayFailure('decode_error'));
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('converted-1'));
    act(() => result.current.retry(5));
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('converted-2'));
    expect(asked()[2].failed).toBe('decode_error');
  });

  it('never converts for a hover preview', async () => {
    copies = [refusedCopy()];
    const { result } = open({ consumer: 'preview' });
    await waitFor(() => expect(result.current.failed).toBe(true));
    expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(1);
  });

  it('waits for the conversion the check for a first picture asked for', async () => {
    const { result } = open();
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('copy-1'));
    let finish: (plan: PlaybackPlan) => void = () => undefined;
    mocks.acquirePlaybackSession.mockImplementationOnce(() => ({
      ready: new Promise<PlaybackPlan>((resolve) => (finish = resolve)),
      release: vi.fn(),
    }));
    act(() => void result.current.reportDirectPlayFailure('no_first_frame'));
    await waitFor(() => expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(2));
    // True: the player shows no message while the conversion prepares.
    expect(await streamFails(result, 0)).toBe(true);
    expect(result.current.failed).toBe(false);
    await act(async () => finish(plan('transcode', 'converted-1')));
    expect(result.current.plan?.sessionId).toBe('converted-1');
    expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(2);
  });

  it("ignores an older play's late refusal", async () => {
    let reply: (response: Response) => void = () => undefined;
    vi.stubGlobal(
      'fetch',
      vi.fn(() => new Promise<Response>((resolve) => (reply = resolve)))
    );
    const { result, rerender } = renderHook(
      ({ sceneId }) => useCanonicalPlaybackSource({ sceneId, renditionId: 'rendition' }),
      { initialProps: { sceneId: 'scene' } }
    );
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('copy-1'));
    const late = result.current.handleSourceFailure(5);
    rerender({ sceneId: 'next' });
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('copy-2'));
    let replacing: boolean | undefined;
    await act(async () => {
      reply(new Response(JSON.stringify({ error: { code: 'playback_failed' } }), { status: 409 }));
      replacing = await late;
    });
    expect(replacing).toBe(false);
    expect(result.current.plan?.sessionId).toBe('copy-2');
    expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(2);
  });

  it('shows the failure once when a client may not convert', async () => {
    copies = [refusedCopy()];
    conversions = [new PlaybackPreparationError('unavailable')];
    const { result } = open();
    await waitFor(() => expect(result.current.failure).toBe('unavailable'));
    expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(2);
  });

  it('asks for the copy again at the next opening', async () => {
    copies = [refusedCopy(), plan('copy', 'copy-2')];
    const first = open();
    await waitFor(() => expect(first.result.current.plan?.sessionId).toBe('converted-1'));
    first.unmount();
    const second = open();
    await waitFor(() => expect(second.result.current.plan?.sessionId).toBe('copy-2'));
    expect(asked().at(-1)?.failed).toBeUndefined();
  });

  it('asks for the copy of the next scene, and may convert that one too', async () => {
    const { result, rerender } = renderHook(
      ({ sceneId }) => useCanonicalPlaybackSource({ sceneId, renditionId: 'rendition' }),
      { initialProps: { sceneId: 'scene' } }
    );
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('copy-1'));
    expect(await streamFails(result, 5)).toBe(true);
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('converted-1'));
    rerender({ sceneId: 'next' });
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('copy-2'));
    expect(await streamFails(result, 5)).toBe(true);
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('converted-2'));
  });

  it('never converts a converted picture again', async () => {
    copies = [plan('transcode', 'converted')];
    const { result } = open();
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('converted'));
    expect(await streamFails(result, 5)).toBe(false);
    expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(1);
  });

  it.each([
    ['a busy server', 503, 'playback_busy'],
    ['an expired session', 404, 'playback_not_found'],
    ['a gateway without the server', 502, undefined],
    ['a slow gateway', 504, undefined],
    ['another refusal', 409, 'playback_other'],
    ['a list that still answers', 200, undefined],
  ])('recovers as usual after %s', async (_name, status, code) => {
    answer(status, code);
    const { result } = open();
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('copy-1'));
    expect(await streamFails(result, 5)).toBe(false);
    expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(1);
  });

  it('recovers as usual when nobody answers', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')));
    const { result } = open();
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('copy-1'));
    expect(await streamFails(result, 5)).toBe(false);
    expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(1);
  });

  it('replaces a copy by another copy when the server restarted', async () => {
    answer(409, 'playback_restart_required');
    const { result } = open();
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('copy-1'));
    expect(await streamFails(result, 5)).toBe(true);
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('copy-2'));
    expect(asked()[1].failed).toBeUndefined();
  });
});
