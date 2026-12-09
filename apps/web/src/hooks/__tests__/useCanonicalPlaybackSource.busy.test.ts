import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import { useCanonicalPlaybackSource } from '../useCanonicalPlaybackSource';
import { acquirePlaybackSession } from '../../platform/velvet/playbackSessions';
import { PlaybackServerBusyError } from '../../platform/velvet/playbackPreparation';
import { clearPlaybackRestartBudgets } from '../../platform/velvet/playbackRestart';

vi.mock('../../platform/velvet/playbackSessions', () => ({
  acquirePlaybackSession: vi.fn(),
  markPlaybackSessionDead: vi.fn(),
}));

afterEach(() => {
  vi.clearAllMocks();
  clearPlaybackRestartBudgets();
});

const sessionPlan = (index: number) => ({
  sessionId: `session-${index}`,
  masterManifestUrl: `/api/v1/playback-sessions/session-${index}/master.m3u8`,
});

const options = { sceneId: 'scene', editionId: 'e', presentationId: 'p', renditionId: 'r' };

it('asks for a new plan after a busy server’s delay, naming the wait, and stops after two', async () => {
  let created = 0;
  vi.mocked(acquirePlaybackSession).mockImplementation(() => {
    created += 1;
    return {
      ready: Promise.reject(new PlaybackServerBusyError(200)),
      release: vi.fn(),
    } as never;
  });
  const { result } = renderHook(() => useCanonicalPlaybackSource(options));

  await waitFor(() => expect(result.current.stage).toBe('server_busy'));
  expect(result.current.failure).toBeNull();
  // Two automatic new plans, then the failure with Try again.
  await waitFor(() => expect(result.current.failure).toBe('server_busy'), { timeout: 3_000 });
  expect(created).toBe(3);
  expect(result.current.stage).toBeNull();

  // The viewer's Try again starts a fresh budget, and a free server plays.
  vi.mocked(acquirePlaybackSession).mockImplementation(() => {
    created += 1;
    return { ready: Promise.resolve(sessionPlan(created) as never), release: vi.fn() } as never;
  });
  act(() => result.current.retry());
  await waitFor(() => expect(result.current.plan?.sessionId).toBe('session-4'));
  expect(result.current.failure).toBeNull();
});

it('plays the new plan when the server frees up during the wait', async () => {
  let created = 0;
  vi.mocked(acquirePlaybackSession).mockImplementation(() => {
    created += 1;
    return {
      ready:
        created === 1
          ? Promise.reject(new PlaybackServerBusyError(20))
          : Promise.resolve(sessionPlan(created) as never),
      release: vi.fn(),
    } as never;
  });
  const { result } = renderHook(() => useCanonicalPlaybackSource(options));
  await waitFor(() => expect(result.current.plan?.sessionId).toBe('session-2'));
  expect(result.current.failure).toBeNull();
  expect(result.current.stage).toBeNull();
});

it('drops a pending busy retry when the player goes away', async () => {
  vi.mocked(acquirePlaybackSession).mockImplementation(
    () => ({ ready: Promise.reject(new PlaybackServerBusyError(300)), release: vi.fn() }) as never
  );
  const { result, unmount } = renderHook(() => useCanonicalPlaybackSource(options));
  await waitFor(() => expect(result.current.stage).toBe('server_busy'));
  expect(acquirePlaybackSession).toHaveBeenCalledTimes(1);
  unmount();
  await new Promise((resolve) => setTimeout(resolve, 450));
  expect(acquirePlaybackSession).toHaveBeenCalledTimes(1);
});

it('keeps a playing stream when an optional network step comes back busy', async () => {
  let created = 0;
  vi.mocked(acquirePlaybackSession).mockImplementation(() => {
    created += 1;
    return {
      ready:
        created === 1
          ? Promise.resolve(sessionPlan(1) as never)
          : Promise.reject(new PlaybackServerBusyError(200)),
      release: vi.fn(),
    } as never;
  });
  const { result } = renderHook(() => useCanonicalPlaybackSource(options));
  await waitFor(() => expect(result.current.plan?.sessionId).toBe('session-1'));
  act(() => {
    result.current.shiftNetwork('down', 12);
  });
  await waitFor(() => expect(created).toBe(2));
  await new Promise((resolve) => setTimeout(resolve, 400));
  // The busy step was given up: no new try, no failure, and the stream still plays.
  expect(created).toBe(2);
  expect(result.current.plan?.sessionId).toBe('session-1');
  expect(result.current.failure).toBeNull();
});
