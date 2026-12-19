import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  resolveCanonicalPlayback,
  isCanonicalPlaybackReady,
  revokeCanonicalPlayback,
} from '../canonicalScenesSdk';
import {
  PLAYBACK_BUSY_DEFAULT_RETRY_MS,
  PLAYBACK_BUSY_MAX_RETRY_MS,
  PlaybackPreparationError,
  PlaybackServerBusyError,
  playbackFailureKind,
} from '../playbackPreparation';
import { PlaybackRestartRequiredError } from '../playbackRestart';
import { VelvetSdkError } from '../sdkTransport';

const master = '/api/v1/playback-sessions/session/master.m3u8';
const answer = (status: number, body?: unknown) =>
  new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });

it('allows session revocation to complete after page exit', async () => {
  const fetch = vi
    .spyOn(globalThis, 'fetch')
    .mockResolvedValue(new Response(null, { status: 204 }));
  try {
    await revokeCanonicalPlayback('session-one');
    expect(fetch.mock.calls[0][0]).toMatchObject({ method: 'DELETE', keepalive: true });
  } finally {
    fetch.mockRestore();
  }
});

describe('master manifest readiness answers', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('honors admission backoff for plans and manifests', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () =>
          new Response('{}', {
            status: 429,
            headers: { 'Retry-After': '7', 'Content-Type': 'application/json' },
          })
      )
    );
    await expect(
      resolveCanonicalPlayback('scene', {} as Parameters<typeof resolveCanonicalPlayback>[1])
    ).rejects.toMatchObject({ kind: 'server_busy', retryAfterMs: 7000 });
    await expect(isCanonicalPlaybackReady(master)).rejects.toMatchObject({
      kind: 'server_busy',
      retryAfterMs: 7000,
    });
  });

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

  it('names a busy server and carries its delay, never asking the ended session again', async () => {
    const fetch = vi
      .fn()
      .mockResolvedValueOnce(new Response(null, { status: 503, headers: { 'Retry-After': '30' } }))
      .mockResolvedValueOnce(answer(503, { error: { code: 'playback_busy' } }));
    vi.stubGlobal('fetch', fetch);
    const failure = isCanonicalPlaybackReady(master, undefined, { wait: true });
    await expect(failure).rejects.toBeInstanceOf(PlaybackServerBusyError);
    await expect(failure).rejects.toMatchObject({ kind: 'server_busy', retryAfterMs: 30_000 });
    expect(fetch).toHaveBeenCalledTimes(2);
    expect(playbackFailureKind(new PlaybackServerBusyError(1_000))).toBe('server_busy');
  });

  it('bounds a busy delay and defaults a missing one', async () => {
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValueOnce(new Response(null, { status: 503 }))
        .mockResolvedValueOnce(answer(503, { error: { code: 'playback_busy' } }))
    );
    await expect(isCanonicalPlaybackReady(master)).rejects.toMatchObject({
      retryAfterMs: PLAYBACK_BUSY_DEFAULT_RETRY_MS,
    });
    expect(new PlaybackServerBusyError(10 * 60_000).retryAfterMs).toBe(PLAYBACK_BUSY_MAX_RETRY_MS);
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
