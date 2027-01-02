import React from 'react';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { queryClient } from '../../platform/query/client';
import CanonicalPlaybackPlayer from '../CanonicalPlaybackPlayer';
import { clearPlaybackSessions } from '../../platform/velvet/playbackSessions';
import {
  isCanonicalPlaybackReady,
  resolveCanonicalPlayback,
  revokeCanonicalPlayback,
  type PlaybackPlan,
} from '../../platform/velvet/canonicalScenesSdk';
import { PlaybackPreparationError } from '../../platform/velvet/playbackPreparation';
import { PLAYBACK_STAGE_RETRY_AFTER_MS } from '../../modules/playback/loadingStage';
import { loadVidstackVideoPlayer, resetPlayerChunksForTests } from '../playerChunks';

vi.mock('../../platform/velvet/canonicalScenesSdk', () => ({
  resolveCanonicalPlayback: vi.fn(),
  resolveCanonicalSceneAlias: vi.fn(),
  isCanonicalPlaybackReady: vi.fn(),
  revokeCanonicalPlayback: vi.fn().mockResolvedValue(undefined),
}));
vi.mock('../VidstackVideoPlayer', () => ({
  default: ({ src, load, streamStart }: { src: string; load: string; streamStart: number }) => (
    <video
      data-testid="player"
      data-load={load}
      data-start={streamStart}
      src={load === 'custom' ? undefined : src}
    />
  ),
}));

const planFor = (sessionId: string, intent: PlaybackPlan['intent']) =>
  ({
    sessionId,
    sceneId: '00000000-0000-4000-8000-000000000001',
    editionId: 'edition',
    intent,
    presentation: { id: 'presentation' },
    rendition: { id: 'rendition', durationMs: 8000 },
    reasonCodes: [],
    masterManifestUrl: `/api/v1/playback-sessions/${sessionId}/master.m3u8`,
  }) as unknown as PlaybackPlan;

const renderPlayer = () =>
  render(
    <CanonicalPlaybackPlayer
      sceneId="00000000-0000-4000-8000-000000000001"
      editionId="edition"
      presentationId="presentation"
      renditionId="rendition"
      title="Fixture"
      prominent
    />
  );

// The server's open sessions: created by a plan request, closed by a revocation.
const openSessions = () =>
  vi.mocked(resolveCanonicalPlayback).mock.calls.length -
  vi.mocked(revokeCanonicalPlayback).mock.calls.length;

describe('CanonicalPlaybackPlayer loading stages', () => {
  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    vi.mocked(revokeCanonicalPlayback).mockResolvedValue(undefined);
  });
  afterEach(() => {
    cleanup();
    clearPlaybackSessions();
    resetPlayerChunksForTests();
    queryClient.clear();
    vi.clearAllMocks();
    vi.useRealTimers();
  });

  it('keeps one accessible status while the server answers 425, then the player', async () => {
    let answerPlan!: (plan: PlaybackPlan) => void;
    vi.mocked(resolveCanonicalPlayback).mockReturnValue(
      new Promise((resolve) => {
        answerPlan = resolve;
      })
    );
    let ready = false;
    vi.mocked(isCanonicalPlaybackReady).mockImplementation(async () => ready);
    renderPlayer();

    expect(await screen.findByRole('status')).toHaveTextContent('Preparing…');
    await waitFor(() => expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(1));
    await act(async () =>
      answerPlan({ ...planFor('transcode-1', 'transcode'), startPositionMs: 4000 })
    );
    await waitFor(() => expect(isCanonicalPlaybackReady).toHaveBeenCalled());
    expect(screen.getByRole('status')).toHaveTextContent('Preparing…');

    const waiting = await screen.findByTestId('player');
    expect(waiting).toHaveAttribute('data-load', 'custom');
    expect(waiting).toHaveAttribute('data-start', '4');
    expect(waiting).not.toHaveAttribute('src');
    ready = true;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(250);
    });
    expect(await screen.findByTestId('player')).toHaveAttribute(
      'src',
      '/api/v1/playback-sessions/transcode-1/master.m3u8'
    );
    expect(screen.getByTestId('player')).toBe(waiting);
    expect(waiting).toHaveAttribute('data-load', 'eager');
    expect(screen.queryByRole('status')).toBeNull();
  });

  it.each(['direct', 'remux'] as const)(
    'mounts the %s player while the first master request is held and starts it only on readiness',
    async (intent) => {
      const plan = planFor('copy-1', intent);
      vi.mocked(resolveCanonicalPlayback).mockResolvedValue(plan);
      let publish!: (ready: boolean) => void;
      vi.mocked(isCanonicalPlaybackReady).mockReturnValue(
        new Promise((resolve) => {
          publish = resolve;
        })
      );
      renderPlayer();

      const player = await screen.findByTestId('player');
      expect(isCanonicalPlaybackReady).toHaveBeenCalledExactlyOnceWith(
        plan.masterManifestUrl,
        expect.any(AbortSignal),
        { wait: true, reuseMaster: true }
      );
      expect(player).toHaveAttribute('data-load', 'custom');
      expect(player).not.toHaveAttribute('src');
      expect(screen.getByRole('status')).toHaveTextContent('Preparing…');

      await act(async () => publish(true));
      expect(screen.getByTestId('player')).toBe(player);
      expect(player).toHaveAttribute('data-load', 'eager');
      expect(player).toHaveAttribute('src', plan.masterManifestUrl);
      expect(screen.queryByRole('status')).toBeNull();
      expect(isCanonicalPlaybackReady).toHaveBeenCalledTimes(1);
    }
  );

  it('never names conversion for a session the server is not transcoding', async () => {
    vi.mocked(resolveCanonicalPlayback).mockResolvedValue(planFor('remux-1', 'remux'));
    vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(false);
    renderPlayer();
    await waitFor(() => expect(isCanonicalPlaybackReady).toHaveBeenCalled());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_000);
    });
    expect(screen.getByRole('status')).toHaveTextContent('Preparing…');
  });

  it('offers Retry after the threshold and replaces the waiting session without a second one open', async () => {
    let created = 0;
    let maxOpen = 0;
    vi.mocked(resolveCanonicalPlayback).mockImplementation(async () => {
      // Counted as the server creates each session.
      maxOpen = Math.max(maxOpen, openSessions());
      return planFor(`transcode-${++created}`, 'transcode');
    });
    vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(false);
    renderPlayer();
    await waitFor(() => expect(isCanonicalPlaybackReady).toHaveBeenCalled());
    expect(screen.getByRole('status')).toHaveTextContent('Preparing…');

    await act(async () => {
      await vi.advanceTimersByTimeAsync(PLAYBACK_STAGE_RETRY_AFTER_MS - 1_000);
    });
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_000);
    });
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));

    await waitFor(() => expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(2));
    expect(revokeCanonicalPlayback).toHaveBeenCalledWith('transcode-1');
    // The first session was revoked before the second was requested.
    expect(vi.mocked(revokeCanonicalPlayback).mock.invocationCallOrder[0]).toBeLessThan(
      vi.mocked(resolveCanonicalPlayback).mock.invocationCallOrder[1]
    );
    expect(maxOpen).toBe(1);
    await waitFor(() => expect(isCanonicalPlaybackReady).toHaveBeenCalled());
    expect(screen.getByRole('status')).toHaveTextContent('Preparing…');
    // The new stage waits the full threshold before offering Retry again.
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
  });

  it('says the file could not be converted when the server ends its transcode', async () => {
    vi.mocked(resolveCanonicalPlayback).mockResolvedValue(planFor('transcode-1', 'transcode'));
    vi.mocked(isCanonicalPlaybackReady).mockRejectedValue(
      new PlaybackPreparationError('session_failed')
    );
    vi.spyOn(console, 'warn').mockImplementation(() => undefined);
    renderPlayer();
    expect(await screen.findByRole('alert')).toHaveTextContent("This file couldn't be converted.");
    expect(screen.getByRole('button', { name: 'Retry' })).toBeInTheDocument();
  });

  it('says the server did not respond when the plan request gets no answer', async () => {
    vi.mocked(resolveCanonicalPlayback).mockRejectedValue(
      new Error('Velvet Server could not be reached.', { cause: new TypeError('fetch failed') })
    );
    vi.spyOn(console, 'warn').mockImplementation(() => undefined);
    renderPlayer();
    expect(await screen.findByRole('alert')).toHaveTextContent("The server didn't respond.");

    vi.mocked(resolveCanonicalPlayback).mockResolvedValue(planFor('direct-1', 'direct'));
    vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(true);
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    expect(await screen.findByTestId('player')).toBeInTheDocument();
  });

  it('skips the Suspense loading fallback once the Vidstack chunk is already loaded', async () => {
    await loadVidstackVideoPlayer();
    vi.mocked(resolveCanonicalPlayback).mockResolvedValue(planFor('cached-1', 'direct'));
    vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(true);
    renderPlayer();

    await waitFor(() =>
      expect(screen.getByTestId('player')).toHaveAttribute(
        'src',
        '/api/v1/playback-sessions/cached-1/master.m3u8'
      )
    );
    expect(screen.queryByText('Loading player…')).toBeNull();
  });
});
