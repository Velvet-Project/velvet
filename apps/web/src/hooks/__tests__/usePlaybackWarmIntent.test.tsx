import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const mocks = vi.hoisted(() => ({
  prefetchPlaybackPlayer: vi.fn(),
  primeSceneResume: vi.fn(),
  getCanonicalScene: vi.fn(),
  warmPlaybackSession: vi.fn(),
  readSceneResume: vi.fn(),
}));

vi.mock('../../modules/playback/primeSceneResume', () => ({
  primeSceneResume: mocks.primeSceneResume,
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

vi.mock('../../modules/playback/scenePlayback', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../modules/playback/scenePlayback')>()),
  readSceneResume: mocks.readSceneResume,
}));
vi.mock('../../modules/user-data/accountState', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../modules/user-data/accountState')>();
  return { ...actual, captureAccount: () => ({ ...actual.captureAccount(), settled: true }) };
});

import { restoreClipFocus, usePlaybackWarmIntent } from '../usePlaybackWarmIntent';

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

const clip = { libraryId: 'library', renditionId: 'pinned' };
const clipScene = {
  id: 'scene-1',
  contentType: 'scene',
  library: { id: 'library' },
  editions: [
    {
      id: 'edition',
      presentations: [
        {
          ...warmableScene.editions[0].presentations[0],
          stereoLayout: 'mono',
          renditions: ['other', 'pinned'].map((id) => ({
            ...warmableScene.editions[0].presentations[0].renditions[0],
            id,
            width: 1080,
            height: 1920,
            durationMs: 120000,
          })),
        },
      ],
    },
  ],
};
const renderWarmIntent = (mode?: typeof clip) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return renderHook(() => usePlaybackWarmIntent('scene-1', undefined, mode, undefined, 'library'), {
    wrapper,
  });
};

describe('usePlaybackWarmIntent player prefetch', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    mocks.prefetchPlaybackPlayer.mockClear();
    mocks.primeSceneResume.mockClear();
    mocks.getCanonicalScene.mockReset().mockRejectedValue(new Error('offline'));
    mocks.warmPlaybackSession.mockClear();
    mocks.readSceneResume
      .mockReset()
      .mockResolvedValue({ kind: 'saved', seconds: 32, store: 'core' });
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
    await vi.waitFor(() => expect(mocks.primeSceneResume).toHaveBeenCalledTimes(1));
    expect(mocks.primeSceneResume).toHaveBeenCalledWith(
      expect.any(QueryClient),
      expect.objectContaining({ settled: true }),
      'library',
      'scene-1'
    );
    expect(mocks.warmPlaybackSession).not.toHaveBeenCalled();
  });

  it('shares the detail read from press to click without starting a second session', async () => {
    mocks.getCanonicalScene.mockResolvedValue(warmableScene);
    const { result } = renderWarmIntent();
    await act(async () => {
      result.current.onPointerDown({ button: 0, pointerType: 'mouse' } as React.PointerEvent);
      expect(mocks.getCanonicalScene).toHaveBeenCalledTimes(1);
      expect(mocks.primeSceneResume).not.toHaveBeenCalled();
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
    mocks.getCanonicalScene.mockResolvedValue(clipScene);
    const { result } = renderWarmIntent(clip);
    const opener = document.createElement('button');
    const dialog = document.createElement('dialog');
    dialog.close = () => result.current.onFocus({ currentTarget: opener } as React.FocusEvent);
    act(() => restoreClipFocus(dialog, opener));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(300);
    });
    expect(mocks.getCanonicalScene).not.toHaveBeenCalled();
    expect(mocks.warmPlaybackSession).not.toHaveBeenCalled();
  });

  it('warms the pinned clip at the saved position on a deliberate dwell', async () => {
    mocks.getCanonicalScene.mockResolvedValue(clipScene);
    const { result } = renderWarmIntent(clip);
    act(() => result.current.onMouseEnter());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(250);
    });
    await vi.waitFor(() =>
      expect(mocks.warmPlaybackSession).toHaveBeenCalledWith(
        'scene-1',
        expect.objectContaining({
          renditionId: 'pinned',
          startPositionMs: 32000,
          editionId: 'edition',
          presentationId: 'presentation',
        })
      )
    );
  });

  it('does not substitute another clip when the pinned rendition disappeared', async () => {
    mocks.getCanonicalScene.mockResolvedValue(clipScene);
    const { result } = renderWarmIntent({ ...clip, renditionId: 'gone' });
    act(() => result.current.onMouseEnter());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(250);
      await import('../useCanonicalPlaybackSource');
    });
    expect(mocks.getCanonicalScene).toHaveBeenCalledOnce();
    expect(mocks.readSceneResume).not.toHaveBeenCalled();
    expect(mocks.warmPlaybackSession).not.toHaveBeenCalled();
  });

  it('does not create a clip session for another account after a delayed resume read', async () => {
    const saved = Promise.withResolvers<unknown>();
    mocks.readSceneResume.mockReturnValue(saved.promise);
    mocks.getCanonicalScene.mockResolvedValue(clipScene);
    const { result } = renderWarmIntent(clip);
    act(() => result.current.onMouseEnter());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(250);
    });
    await vi.waitFor(() => expect(mocks.readSceneResume).toHaveBeenCalledOnce());
    const { observeOfflineAccount } = await import('../../modules/user-data/accountState');
    try {
      observeOfflineAccount('another-viewer');
      saved.resolve({ kind: 'none', store: 'core' });
      await vi.advanceTimersByTimeAsync(0);
      expect(mocks.warmPlaybackSession).not.toHaveBeenCalled();
    } finally {
      observeOfflineAccount(null);
    }
  });

  it('cancels a clip resume read when the viewer moves on', async () => {
    const saved = Promise.withResolvers<unknown>();
    mocks.readSceneResume.mockReturnValue(saved.promise);
    mocks.getCanonicalScene.mockResolvedValue(clipScene);
    const { result } = renderWarmIntent(clip);
    act(() => result.current.onMouseEnter());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(250);
    });
    await vi.waitFor(() => expect(mocks.readSceneResume).toHaveBeenCalledOnce());
    act(() => result.current.onMouseLeave());
    expect(mocks.readSceneResume.mock.calls[0][0].signal.aborted).toBe(true);
    saved.resolve({ kind: 'none', store: 'core' });
    await vi.advanceTimersByTimeAsync(0);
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

  it.each([
    ['grid settlement', true],
    ['wheel', false],
    ['covered card', false],
    ['offscreen card', false],
  ] as const)('handles focused VR warmup on %s', async (cause, shouldWarm) => {
    const scene = structuredClone(warmableScene);
    const presentation = scene.editions[0].presentations[0];
    presentation.kind = 'vr180';
    presentation.projection = 'equirectangular_180';
    mocks.getCanonicalScene.mockResolvedValue(scene);
    const link = document.body.appendChild(document.createElement('button'));
    const image = link.appendChild(document.createElement('img'));
    link.focus();
    link.getBoundingClientRect = () =>
      new DOMRect(10, cause === 'offscreen card' ? -400 : 10, 200, 120);
    const previous = Object.getOwnPropertyDescriptor(document, 'elementFromPoint');
    Object.defineProperty(document, 'elementFromPoint', {
      configurable: true,
      value: () => (cause === 'covered card' ? document.body : image),
    });
    const { result, unmount } = renderWarmIntent();
    try {
      act(() => {
        result.current.onFocus({ currentTarget: link } as unknown as React.FocusEvent);
        if (cause === 'wheel') document.dispatchEvent(new Event('wheel'));
        document.dispatchEvent(new Event('scroll'));
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(260);
      });
      if (shouldWarm) {
        await vi.waitFor(() => expect(mocks.warmPlaybackSession).toHaveBeenCalledOnce());
      } else {
        expect(mocks.getCanonicalScene).not.toHaveBeenCalled();
        expect(mocks.warmPlaybackSession).not.toHaveBeenCalled();
      }
    } finally {
      unmount();
      link.remove();
      if (previous) Object.defineProperty(document, 'elementFromPoint', previous);
      else Reflect.deleteProperty(document, 'elementFromPoint');
    }
  });

  it('does not prefetch when the pointer leaves before the dwell completes', async () => {
    const { result } = renderWarmIntent();

    act(() => result.current.onFocus({ currentTarget: document.body } as React.FocusEvent));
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
