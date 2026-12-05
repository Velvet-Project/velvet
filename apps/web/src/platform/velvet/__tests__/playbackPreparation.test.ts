import { afterEach, describe, expect, it, vi } from 'vitest';
import { isCanonicalPlaybackReady } from '../canonicalScenesSdk';
import { PlaybackPreparationError, playbackFailureKind } from '../playbackPreparation';
import { PlaybackRestartRequiredError } from '../playbackRestart';
import { VelvetSdkError } from '../sdkTransport';

const master = '/api/v1/playback-sessions/session/master.m3u8';
const answer = (status: number, body?: unknown) =>
  new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });

describe('master manifest readiness answers', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('is ready on 200 and still preparing on 425', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValueOnce(answer(200)).mockResolvedValueOnce(answer(425))
    );
    await expect(isCanonicalPlaybackReady(master)).resolves.toBe(true);
    await expect(isCanonicalPlaybackReady(master)).resolves.toBe(false);
  });

  it('asks the server to hold a not-ready answer only when told to wait', async () => {
    const fetch = vi.fn().mockResolvedValue(answer(425));
    vi.stubGlobal('fetch', fetch);
    await isCanonicalPlaybackReady(master, undefined, { wait: true });
    await isCanonicalPlaybackReady(`${master}?token=a`, undefined, { wait: true });
    await isCanonicalPlaybackReady(master);
    expect(fetch.mock.calls.map(([url]) => url)).toEqual([
      `${master}?wait=1`,
      `${master}?token=a&wait=1`,
      master,
    ]);
    expect(fetch.mock.calls[0][1]).toMatchObject({ method: 'HEAD' });
  });

  it.each([
    ['an ended session', () => answer(409), 'session_failed'],
    ['a gateway without the server', () => answer(502), 'no_response'],
    ['an unavailable server', () => answer(503), 'no_response'],
    ['a missing session', () => answer(404), 'unavailable'],
  ])('names %s', async (_name, response, kind) => {
    // A 409 is read once more (GET) to tell a restart from a failure.
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValueOnce(response())
        .mockResolvedValueOnce(answer(409, { error: { code: 'playback_failed' } }))
    );
    const failure = isCanonicalPlaybackReady(master);
    await expect(failure).rejects.toBeInstanceOf(PlaybackPreparationError);
    await expect(failure).rejects.toMatchObject({ kind, message: 'playback_unavailable' });
  });

  it('names no answer at all', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')));
    await expect(isCanonicalPlaybackReady(master)).rejects.toMatchObject({ kind: 'no_response' });
  });

  it('keeps a restart distinct and an abort an abort', async () => {
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValueOnce(answer(409))
        .mockResolvedValueOnce(answer(409, { error: { code: 'playback_restart_required' } }))
        .mockRejectedValueOnce(new DOMException('aborted', 'AbortError'))
    );
    await expect(isCanonicalPlaybackReady(master)).rejects.toBeInstanceOf(
      PlaybackRestartRequiredError
    );
    await expect(isCanonicalPlaybackReady(master)).rejects.toMatchObject({ name: 'AbortError' });
  });
});

describe('playbackFailureKind', () => {
  it('reads plan request failures', () => {
    expect(
      playbackFailureKind(new VelvetSdkError('down', undefined, { status: 504, method: 'POST' }))
    ).toBe('no_response');
    expect(
      playbackFailureKind(
        new VelvetSdkError('none', 'no_playable_rendition', { status: 422, method: 'POST' })
      )
    ).toBe('unavailable');
    expect(
      playbackFailureKind(
        new Error('Velvet Server could not be reached.', { cause: new TypeError('offline') })
      )
    ).toBe('no_response');
    expect(playbackFailureKind(new PlaybackPreparationError('timed_out'))).toBe('timed_out');
    expect(playbackFailureKind(new Error('something else'))).toBe('unavailable');
  });
});
