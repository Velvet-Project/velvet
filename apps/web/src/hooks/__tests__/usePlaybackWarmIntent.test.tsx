import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const mocks = vi.hoisted(() => ({
  prefetchPlaybackPlayer: vi.fn(),
  getCanonicalScene: vi.fn(),
  warmPlaybackSession: vi.fn(),
}));

vi.mock('../../components/playerChunks', () => ({
  prefetchPlaybackPlayer: mocks.prefetchPlaybackPlayer,
}));
vi.mock('../../platform/velvet/canonicalScenesSdk', () => ({
  getCanonicalScene: mocks.getCanonicalScene,
}));
vi.mock('../../platform/velvet/playbackSessions', () => ({
  warmPlaybackSession: mocks.warmPlaybackSession,
}));

import { usePlaybackWarmIntent } from '../usePlaybackWarmIntent';

const warmableScene = {
  editions: [
    {
      id: 'edition',
      presentations: [
        {
          id: 'presentation',
          kind: 'flat',
          projection: 'rectilinear',
          renditions: [
            {
              id: 'default-rendition',
              width: 1920,
              height: 1080,
              videoCodec: 'h264',
              availability: [{ available: true }],
            },
          ],
        },
      ],
    },
  ],
};

const renderWarmIntent = (mode?: 'detail') => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return renderHook(() => usePlaybackWarmIntent('scene-1', undefined, mode), { wrapper });
};

describe('usePlaybackWarmIntent player prefetch', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    mocks.prefetchPlaybackPlayer.mockClear();
    mocks.getCanonicalScene.mockReset().mockRejectedValue(new Error('offline'));
    mocks.warmPlaybackSession.mockClear();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it('starts detail and player reads on a quick click without creating a speculative session', async () => {
    mocks.getCanonicalScene.mockResolvedValue(warmableScene);
    const { result } = renderWarmIntent();
    act(() => {
      result.current.onMouseEnter();
      result.current.onClickCapture({ ctrlKey: true } as React.MouseEvent);
    });
    expect(mocks.getCanonicalScene).not.toHaveBeenCalled();
    act(() => result.current.onClickCapture({ button: 0 } as React.MouseEvent));
    expect(mocks.getCanonicalScene).toHaveBeenCalledTimes(1);
    expect(mocks.prefetchPlaybackPlayer).toHaveBeenCalledTimes(1);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(300);
    });
    expect(mocks.warmPlaybackSession).not.toHaveBeenCalled();
  });

  it('shares the detail read from press to click without starting a second session', async () => {
    mocks.getCanonicalScene.mockResolvedValue(warmableScene);
    const { result } = renderWarmIntent();
    await act(async () => {
      result.current.onPointerDown({ button: 0, pointerType: 'mouse' } as React.PointerEvent);
      expect(mocks.getCanonicalScene).toHaveBeenCalledTimes(1);
      result.current.onClickCapture({ button: 0 } as React.MouseEvent);
    });
    expect(mocks.getCanonicalScene).toHaveBeenCalledTimes(1);
    expect(mocks.warmPlaybackSession).not.toHaveBeenCalled();
  });

  it('ignores a touch scroll but starts work on a tap', async () => {
    const { result } = renderWarmIntent();
    act(() => {
      result.current.onPointerDown({ button: 0, pointerType: 'touch' } as React.PointerEvent);
      result.current.onTouchStart();
      result.current.onTouchMove();
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(300);
    });
    expect(mocks.getCanonicalScene).not.toHaveBeenCalled();
    expect(mocks.prefetchPlaybackPlayer).not.toHaveBeenCalled();
    act(() => result.current.onClickCapture({ button: 0 } as React.MouseEvent));
    expect(mocks.getCanonicalScene).toHaveBeenCalledOnce();
  });

  it('restores vertical poster focus without starting another session', async () => {
    mocks.getCanonicalScene.mockResolvedValue(warmableScene);
    const { result } = renderWarmIntent('detail');
    act(() => result.current.onFocus());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(300);
    });
    expect(mocks.getCanonicalScene).toHaveBeenCalledOnce();
    expect(mocks.warmPlaybackSession).not.toHaveBeenCalled();
  });

  it('prefetches the player chunk after the 250 ms hover dwell', async () => {
    const { result } = renderWarmIntent();

    act(() => result.current.onMouseEnter());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(249);
    });
    expect(mocks.prefetchPlaybackPlayer).not.toHaveBeenCalled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(mocks.prefetchPlaybackPlayer).toHaveBeenCalledTimes(1);
  });

  it('does not prefetch when the pointer leaves before the dwell completes', async () => {
    const { result } = renderWarmIntent();

    act(() => result.current.onFocus());
    act(() => result.current.onBlur());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500);
    });

    expect(mocks.prefetchPlaybackPlayer).not.toHaveBeenCalled();
  });

  it('skips speculative code and sessions while saving data', async () => {
    vi.stubGlobal('navigator', { onLine: true, connection: { saveData: true } });
    try {
      const { result } = renderWarmIntent();
      act(() => result.current.onMouseEnter());
      await act(async () => {
        await vi.advanceTimersByTimeAsync(500);
      });
      expect(mocks.prefetchPlaybackPlayer).not.toHaveBeenCalled();
      expect(mocks.getCanonicalScene).not.toHaveBeenCalled();
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('warms the chosen presentation with Auto version selection', async () => {
    mocks.getCanonicalScene.mockResolvedValue(warmableScene);
    const { result } = renderWarmIntent();

    act(() => result.current.onMouseEnter());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(250);
    });

    // The session code loads on the dwell, alongside the scene.
    await vi.waitFor(() => expect(mocks.warmPlaybackSession).toHaveBeenCalledTimes(1));
    const [sceneId, request] = mocks.warmPlaybackSession.mock.calls[0] ?? [];
    expect(sceneId).toBe('scene-1');
    expect(request).toMatchObject({ editionId: 'edition', presentationId: 'presentation' });
    expect(request.renditionId).toBeUndefined();
  });

  it('does not warm when the pointer leaves while the scene and session code load', async () => {
    const scene = Promise.withResolvers<unknown>();
    mocks.getCanonicalScene.mockReturnValue(scene.promise);
    const { result } = renderWarmIntent();

    act(() => result.current.onMouseEnter());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(250);
    });
    expect(mocks.getCanonicalScene).toHaveBeenCalledTimes(1);
    act(() => result.current.onMouseLeave());
    await act(async () => {
      scene.resolve(warmableScene);
      await import('../useCanonicalPlaybackSource');
      await vi.advanceTimersByTimeAsync(0);
    });

    expect(mocks.warmPlaybackSession).not.toHaveBeenCalled();
  });
});
