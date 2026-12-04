import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { PlaybackPlan, PlaybackPlanRequest } from '../../platform/velvet/canonicalScenesSdk';
import type { PlaybackProbeSource } from '../../platform/velvet/browserPlayback';

const mocks = vi.hoisted(() => ({
  acquirePlaybackSession: vi.fn(),
  prepareBrowserPlaybackRequest: vi.fn(),
  resolvePlaybackProbeSource: vi.fn(),
}));

vi.mock('../../platform/velvet/playbackSessions', () => ({
  acquirePlaybackSession: mocks.acquirePlaybackSession,
}));
vi.mock('../../platform/velvet/browserPlayback', () => ({
  prepareBrowserPlaybackRequest: mocks.prepareBrowserPlaybackRequest,
}));
vi.mock('../../platform/velvet/playbackProbeSource', () => ({
  resolvePlaybackProbeSource: mocks.resolvePlaybackProbeSource,
}));

import { useCanonicalPlaybackSource } from '../useCanonicalPlaybackSource';

const source: PlaybackProbeSource = {
  rendition: { id: 'rendition-8k', videoCodec: 'hevc', width: 8192, height: 4096 },
  presentation: { kind: 'vr180', projection: 'equirectangular_180', stereoLayout: 'side_by_side' },
};

const plan = (action: 'copy' | 'transcode', sessionId: string) =>
  ({
    sessionId,
    rendition: { id: 'rendition-8k' },
    streamPlan: { video: { action } },
    masterManifestUrl: `/api/v1/playback-sessions/${sessionId}/master.m3u8`,
  }) as unknown as PlaybackPlan;

describe('useCanonicalPlaybackSource direct-play fallback', () => {
  beforeEach(() => {
    mocks.prepareBrowserPlaybackRequest.mockImplementation(
      async (
        _edition: string,
        _presentation: string,
        renditionId: string,
        options: { directPlayFailed?: string; failedRenditionId?: string }
      ) =>
        ({
          renditionId,
          ...(options.directPlayFailed
            ? {
                directPlayFailed: {
                  reason: options.directPlayFailed,
                  renditionId: options.failedRenditionId,
                },
              }
            : {}),
        }) as unknown as PlaybackPlanRequest
    );
    mocks.acquirePlaybackSession.mockImplementation(
      (_scene: string, request: PlaybackPlanRequest) => ({
        ready: Promise.resolve(
          request.directPlayFailed ? plan('transcode', 'fallback') : plan('copy', 'direct')
        ),
        release: vi.fn(),
      })
    );
  });
  afterEach(() => vi.clearAllMocks());

  it('probes the source and re-asks with directPlayFailed when direct play fails', async () => {
    const { result } = renderHook(() =>
      useCanonicalPlaybackSource({
        sceneId: 'scene',
        editionId: 'edition',
        presentationId: 'presentation',
        renditionId: 'rendition-8k',
        probeSource: source,
      })
    );
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('direct'));
    expect(mocks.prepareBrowserPlaybackRequest).toHaveBeenCalledWith(
      'edition',
      'presentation',
      'rendition-8k',
      { source, directPlayFailed: undefined, failedRenditionId: undefined }
    );
    expect(result.current.watchDirectPlay).toBe(true);

    let reasked = false;
    act(() => {
      reasked = result.current.reportDirectPlayFailure('no_first_frame');
    });
    expect(reasked).toBe(true);
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('fallback'));
    expect(mocks.acquirePlaybackSession).toHaveBeenLastCalledWith(
      'scene',
      {
        renditionId: 'rendition-8k',
        directPlayFailed: { reason: 'no_first_frame', renditionId: 'rendition-8k' },
      },
      expect.anything()
    );
    expect(result.current.watchDirectPlay).toBe(false);
    act(() => {
      reasked = result.current.reportDirectPlayFailure('decode_error');
    });
    expect(reasked).toBe(false);
    expect(mocks.acquirePlaybackSession).toHaveBeenCalledTimes(2);
    expect(mocks.resolvePlaybackProbeSource).not.toHaveBeenCalled();
  });

  it('offers "colors look wrong" for HDR sent as is and re-asks with hdr_display', async () => {
    mocks.acquirePlaybackSession.mockImplementation(
      (_scene: string, request: PlaybackPlanRequest) => ({
        ready: Promise.resolve({
          ...plan(
            request.directPlayFailed ? 'transcode' : 'copy',
            request.directPlayFailed ? 'fallback' : 'direct'
          ),
          streamPlan: {
            video: { action: request.directPlayFailed ? 'transcode' : 'copy' },
            deliveredHdrFormat: request.directPlayFailed ? 'sdr' : 'hdr10',
          },
        } as unknown as PlaybackPlan),
        release: vi.fn(),
      })
    );
    const { result } = renderHook(() =>
      useCanonicalPlaybackSource({
        sceneId: 'scene',
        renditionId: 'rendition-8k',
        probeSource: source,
      })
    );
    await waitFor(() => expect(result.current.offerColorFix).toBe(true));
    act(() => {
      result.current.reportDirectPlayFailure('hdr_display');
    });
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('fallback'));
    expect(mocks.acquirePlaybackSession).toHaveBeenLastCalledWith(
      'scene',
      {
        renditionId: 'rendition-8k',
        directPlayFailed: { reason: 'hdr_display', renditionId: 'rendition-8k' },
      },
      expect.anything()
    );
    expect(result.current.offerColorFix).toBe(false);
  });

  it('offers the color fix on a re-encoded HDR plan and exposes colorWarning', async () => {
    mocks.acquirePlaybackSession.mockImplementation(() => ({
      ready: Promise.resolve({
        ...plan('transcode', 'reencoded'),
        streamPlan: {
          video: { action: 'transcode' },
          deliveredHdrFormat: 'hdr10',
          colorWarning: true,
        },
      } as unknown as PlaybackPlan),
      release: vi.fn(),
    }));
    const { result } = renderHook(() =>
      useCanonicalPlaybackSource({
        sceneId: 'scene',
        renditionId: 'rendition-8k',
        probeSource: source,
      })
    );
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('reencoded'));
    expect(result.current.offerColorFix).toBe(true);
    expect(result.current.colorWarning).toBe(true);
    let reasked = false;
    act(() => {
      reasked = result.current.reportDirectPlayFailure('stalled_unverified');
    });
    expect(reasked).toBe(false);
    act(() => {
      reasked = result.current.reportDirectPlayFailure('hdr_display');
    });
    expect(reasked).toBe(true);
    await waitFor(() =>
      expect(mocks.acquirePlaybackSession).toHaveBeenLastCalledWith(
        'scene',
        expect.objectContaining({
          directPlayFailed: { reason: 'hdr_display', renditionId: 'rendition-8k' },
        }),
        expect.anything()
      )
    );
  });

  it('looks the source up for players that pass only the scene (VR route, mini player)', async () => {
    mocks.resolvePlaybackProbeSource.mockResolvedValue(source);
    const { result } = renderHook(() =>
      useCanonicalPlaybackSource({ sceneId: 'scene', preference: 'immersive' })
    );
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('direct'));
    expect(mocks.resolvePlaybackProbeSource).toHaveBeenCalledWith('scene', {
      editionId: undefined,
      presentationId: undefined,
      renditionId: undefined,
      preference: 'immersive',
    });
    expect(mocks.prepareBrowserPlaybackRequest).toHaveBeenCalledWith(
      undefined,
      undefined,
      undefined,
      { source, directPlayFailed: undefined, failedRenditionId: undefined }
    );
    expect(result.current.watchDirectPlay).toBe(true);
    act(() => {
      result.current.reportDirectPlayFailure('stalled');
    });
    await waitFor(() => expect(result.current.plan?.sessionId).toBe('fallback'));
    // The re-ask names the rendition the server actually played.
    expect(mocks.acquirePlaybackSession).toHaveBeenLastCalledWith(
      'scene',
      {
        directPlayFailed: { reason: 'stalled', renditionId: 'rendition-8k' },
      },
      expect.anything()
    );
  });
});
