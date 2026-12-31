import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  MAX_ENDED_PLAYBACK_SESSIONS,
  PLAYBACK_FAILED,
  PLAYBACK_RESTART_REQUIRED,
  PlaybackRestartRequiredError,
  clearPlaybackRestartBudgets,
  holdPlaybackSession,
  playbackSessionEndedCode,
  playbackSessionRestartRequired,
  recordPlaybackSessionRestartRequired,
} from '../playbackRestart';
import { isCanonicalPlaybackReady } from '../canonicalScenesSdk';

const master = '/api/v1/playback-sessions/session-1/master.m3u8';

const answer = (status: number, body?: unknown) =>
  new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });

const restartRequired = () =>
  answer(409, { error: { code: 'playback_restart_required', message: 'Restart.' } });

describe('playback_restart_required', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('reads why a session ended, and nothing else', async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(restartRequired());
    vi.stubGlobal('fetch', fetchMock);
    expect(await playbackSessionEndedCode(master)).toBe(PLAYBACK_RESTART_REQUIRED);
    fetchMock.mockResolvedValueOnce(answer(409, { error: { code: 'playback_failed' } }));
    expect(await playbackSessionEndedCode(master)).toBe(PLAYBACK_FAILED);
    fetchMock.mockResolvedValueOnce(answer(200));
    expect(await playbackSessionEndedCode(master)).toBeNull();
    fetchMock.mockRejectedValueOnce(new TypeError('network'));
    expect(await playbackSessionEndedCode(master)).toBeNull();
  });

  it('turns a restart-required session into a distinct readiness error', async () => {
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValueOnce(answer(409))
        .mockResolvedValueOnce(restartRequired())
        .mockResolvedValueOnce(answer(409))
        .mockResolvedValueOnce(answer(409, { error: { code: 'playback_failed' } }))
    );
    await expect(isCanonicalPlaybackReady(master)).rejects.toBeInstanceOf(
      PlaybackRestartRequiredError
    );
    await expect(isCanonicalPlaybackReady(master)).rejects.toThrow('playback_unavailable');
  });
});

describe('sessions confirmed to need a restart', () => {
  afterEach(() => clearPlaybackRestartBudgets());

  it('forgets an ended session after ten minutes, on read too', () => {
    recordPlaybackSessionRestartRequired('session-old', 0);
    expect(playbackSessionRestartRequired('session-old', 60_000)).toBe(true);
    expect(playbackSessionRestartRequired('session-old', 10 * 60_000 + 1)).toBe(false);
  });

  it('keeps at most a bounded number of ended sessions, dropping the oldest', () => {
    for (let index = 0; index <= MAX_ENDED_PLAYBACK_SESSIONS; index += 1) {
      recordPlaybackSessionRestartRequired(`session-${index}`, 1_000 + index);
    }
    expect(playbackSessionRestartRequired('session-0', 2_000)).toBe(false);
    expect(playbackSessionRestartRequired('session-1', 2_000)).toBe(true);
    expect(playbackSessionRestartRequired(`session-${MAX_ENDED_PLAYBACK_SESSIONS}`, 2_000)).toBe(
      true
    );
  });

  it('keeps an ended session a player still holds, past the age and the count limits', () => {
    const release = holdPlaybackSession('held');
    recordPlaybackSessionRestartRequired('held', 0);
    for (let index = 0; index < 2 * MAX_ENDED_PLAYBACK_SESSIONS; index += 1) {
      recordPlaybackSessionRestartRequired(`session-${index}`, 60 * 60_000);
    }
    expect(playbackSessionRestartRequired('held', 60 * 60_000)).toBe(true);
    release();
    expect(playbackSessionRestartRequired('held', 60 * 60_000)).toBe(false);
  });
});
