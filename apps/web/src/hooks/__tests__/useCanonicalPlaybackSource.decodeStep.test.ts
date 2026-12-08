import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { PlaybackPlan, PlaybackPlanRequest } from '../../platform/velvet/canonicalScenesSdk';
import type { PlaybackProbeSource } from '../../platform/velvet/browserPlayback';

const mocks = vi.hoisted(() => ({
  acquirePlaybackSession: vi.fn(),
  prepareBrowserPlaybackRequest: vi.fn(),
}));

vi.mock('../../platform/velvet/playbackSessions', () => ({
  acquirePlaybackSession: mocks.acquirePlaybackSession,
}));
vi.mock('../../platform/velvet/browserPlayback', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../platform/velvet/browserPlayback')>()),
  prepareBrowserPlaybackRequest: mocks.prepareBrowserPlaybackRequest,
}));
vi.mock('../../platform/velvet/playbackProbeSource', () => ({
  resolvePlaybackProbeSource: vi.fn(),
}));

import { useCanonicalPlaybackSource } from '../useCanonicalPlaybackSource';

const source: PlaybackProbeSource = {
  rendition: { id: 'rendition-7k', videoCodec: 'hevc', width: 7260, height: 3630 },
  presentation: { kind: 'vr180', projection: 'equirectangular_180', stereoLayout: 'side_by_side' },
};

describe('useCanonicalPlaybackSource decode step-down', () => {
  let sessions = 0;
  beforeEach(() => {
    sessions = 0;
    mocks.prepareBrowserPlaybackRequest.mockImplementation(
      async (_edition: string, _presentation: string, renditionId: string, options: object) =>
        ({ renditionId, options }) as unknown as PlaybackPlanRequest
    );
    mocks.acquirePlaybackSession.mockImplementation(() => {
      sessions += 1;
      const id = `session-${sessions}`;
      return {
        ready: Promise.resolve({
          sessionId: id,
          rendition: { id: 'rendition-7k', width: 7260, height: 3630 },
          // The first session copies the 7K original; every step-down converts.
          streamPlan: { video: { action: sessions === 1 ? 'copy' : 'transcode' } },
          masterManifestUrl: `/api/v1/playback-sessions/${id}/master.m3u8`,
        } as unknown as PlaybackPlan),
        release: vi.fn(),
      };
    });
  });
  afterEach(() => vi.clearAllMocks());

  const lastCeiling = () =>
    (mocks.prepareBrowserPlaybackRequest.mock.lastCall?.[3] as { decodeCeiling?: number })
      .decodeCeiling;

  it('steps below the failed frame, then below each step, and stops at 720p', async () => {
    const { result } = renderHook(() =>
      useCanonicalPlaybackSource({
        sceneId: 'scene',
        editionId: 'edition',
        presentationId: 'presentation',
        renditionId: 'rendition-7k',
        probeSource: source,
      })
    );
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('session-1'));
    expect(lastCeiling()).toBeUndefined();
    // The copied plan's own frame decides the first step when the player has none.
    expect(result.current.canStepDownDecode()).toBe(true);

    for (const [expected, session] of [
      [51, 'session-2'],
      [41, 'session-3'],
      [31, 'session-4'],
    ] as const) {
      let stepped = false;
      act(() => {
        stepped = result.current.stepDownDecode(undefined, 42);
      });
      expect(stepped).toBe(true);
      await waitFor(() => expect(result.current.plan?.sessionId).toBe(session));
      expect(lastCeiling()).toBe(expected);
      expect(mocks.prepareBrowserPlaybackRequest.mock.lastCall?.[3]).toMatchObject({
        startPositionMs: 42_000,
      });
    }

    expect(result.current.canStepDownDecode()).toBe(false);
    let stepped = true;
    act(() => {
      stepped = result.current.stepDownDecode(undefined, 42);
    });
    expect(stepped).toBe(false);
    expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(4);
  });

  it('restarts where the session began when the player lost its position', async () => {
    const { result } = renderHook(() =>
      useCanonicalPlaybackSource({
        sceneId: 'scene',
        editionId: 'edition',
        presentationId: 'presentation',
        renditionId: 'rendition-7k',
        probeSource: source,
        startPosition: 90,
      })
    );
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('session-1'));
    act(() => {
      result.current.stepDownDecode(undefined, undefined);
    });
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('session-2'));
    expect(mocks.prepareBrowserPlaybackRequest.mock.lastCall?.[3]).toMatchObject({
      decodeCeiling: 51,
      startPositionMs: 90_000,
    });
  });

  it('names a direct-play re-ask while its session prepares', async () => {
    let release: () => void = () => undefined;
    const { result } = renderHook(() =>
      useCanonicalPlaybackSource({
        sceneId: 'scene',
        editionId: 'edition',
        presentationId: 'presentation',
        renditionId: 'rendition-7k',
        probeSource: source,
      })
    );
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('session-1'));
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    const ready = mocks.acquirePlaybackSession.getMockImplementation();
    mocks.acquirePlaybackSession.mockImplementationOnce((...args: unknown[]) => {
      const lease = ready?.(...args);
      return { ...lease, ready: held.then(() => lease.ready) };
    });

    act(() => {
      result.current.reportDirectPlayFailure('decode_error');
    });

    await waitFor(() => expect(result.current.switching).toBe('preparing'));
    expect(result.current.plan?.sessionId).toBe('session-1');
    release();
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('session-2'));
    expect(result.current.switching).toBeNull();
  });
});
