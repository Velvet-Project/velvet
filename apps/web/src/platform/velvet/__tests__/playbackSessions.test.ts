import { clearPlaybackSessions as clearFromShell } from '../playbackCleanup';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  acquirePlaybackSession,
  readinessPollDelay,
  clearPlaybackSessions,
  isSeekableVodPlan,
  markPlaybackSessionDead,
  warmPlaybackSession,
} from '../playbackSessions';
import {
  isCanonicalPlaybackReady,
  resolveCanonicalPlayback,
  revokeCanonicalPlayback,
} from '../canonicalScenesSdk';
import { browserPlaybackRequest } from '../browserPlayback';
import { rememberManifest } from '../readyManifest';
import { PlaybackPreparationError } from '../playbackPreparation';

vi.mock('../canonicalScenesSdk', () => ({
  resolveCanonicalPlayback: vi.fn(),
  resolveCanonicalSceneAlias: vi.fn(),
  revokeCanonicalPlayback: vi.fn().mockResolvedValue(undefined),
  isCanonicalPlaybackReady: vi.fn(),
}));

const scene = '00000000-0000-4000-8000-000000000001';
const plan = {
  sessionId: 'session-one',
  sceneId: scene,
  editionId: 'edition',
  presentation: { id: 'presentation' },
  rendition: { id: 'rendition' },
  masterManifestUrl: '/master.m3u8',
} as Awaited<ReturnType<typeof resolveCanonicalPlayback>>;

describe('browser playback session leases', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.mocked(resolveCanonicalPlayback).mockResolvedValue(plan);
    vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(true);
  });
  afterEach(async () => {
    clearPlaybackSessions();
    await vi.advanceTimersByTimeAsync(0);
    vi.useRealTimers();
    vi.clearAllMocks();
  });

  it.each(['transcode', 'remux', 'direct'] as const)(
    'holds the first %s master request without a preliminary poll',
    async (intent) => {
      const session = { ...plan, intent };
      vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce(session);
      const lease = acquirePlaybackSession(scene, browserPlaybackRequest());
      await lease.ready;
      expect(isCanonicalPlaybackReady).toHaveBeenCalledExactlyOnceWith(
        session.masterManifestUrl,
        expect.any(AbortSignal),
        { wait: true, reuseMaster: true }
      );
      lease.release();
    }
  );

  it('prepares VR immediately and holds the first manifest check', async () => {
    const vr = {
      ...plan,
      intent: 'transcode',
      presentation: { ...plan.presentation, projection: 'equirectangular_180' },
    } as typeof plan;
    vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce(vr);
    const onPreparing = vi.fn();
    const lease = acquirePlaybackSession(scene, browserPlaybackRequest(), { onPreparing });
    await lease.ready;
    expect(onPreparing).toHaveBeenCalledWith(vr);
    expect(isCanonicalPlaybackReady).toHaveBeenCalledExactlyOnceWith(
      vr.masterManifestUrl,
      expect.any(AbortSignal),
      { wait: true, reuseMaster: true }
    );
    lease.release();
  });

  it('replaces a stale pending VR warm without waiting for its first segment', async () => {
    const vr = {
      ...plan,
      intent: 'transcode',
      presentation: { ...plan.presentation, projection: 'equirectangular_180' },
    } as typeof plan;
    const later = { ...vr, sessionId: 'resumed', startPositionMs: 90000 };
    vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce(vr).mockResolvedValueOnce(later);
    vi.mocked(isCanonicalPlaybackReady).mockImplementationOnce(
      (_url, signal) =>
        new Promise((_, reject) => signal?.addEventListener('abort', () => reject(signal.reason)))
    );
    warmPlaybackSession(scene, browserPlaybackRequest());
    const onPreparing = vi.fn();
    const lease = acquirePlaybackSession(
      scene,
      browserPlaybackRequest('edition', undefined, undefined, { startPositionMs: 90000 }),
      { onPreparing }
    );
    await vi.advanceTimersByTimeAsync(1);
    expect(revokeCanonicalPlayback).toHaveBeenCalledWith(vr.sessionId);
    expect(await lease.ready).toEqual(later);
    expect(onPreparing).toHaveBeenCalledExactlyOnceWith(later);
    lease.release();
  });

  it('retires the last VR viewer before starting a different title without waiting indefinitely', async () => {
    const vr = {
      ...plan,
      presentation: { ...plan.presentation, projection: 'equirectangular_180' },
    };
    vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce(vr);
    const first = acquirePlaybackSession(scene, browserPlaybackRequest());
    await first.ready;
    first.release();
    const remount = acquirePlaybackSession(scene, browserPlaybackRequest());
    expect(await remount.ready).toEqual(vr);
    expect(revokeCanonicalPlayback).not.toHaveBeenCalled();
    remount.release();
    let finish!: () => void;
    vi.mocked(revokeCanonicalPlayback).mockReturnValueOnce(
      new Promise<void>((resolve) => {
        finish = resolve;
      })
    );
    const next = acquirePlaybackSession(
      '00000000-0000-4000-8000-000000000002',
      browserPlaybackRequest()
    );
    expect(revokeCanonicalPlayback).toHaveBeenCalledWith(plan.sessionId);
    expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(350);
    await next.ready;
    expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(2);
    finish();
    next.release();
  });

  it('leaves a shared VR player alone when another title starts', async () => {
    vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce({
      ...plan,
      presentation: { ...plan.presentation, projection: 'equirectangular_180' },
    });
    const first = acquirePlaybackSession(scene, browserPlaybackRequest());
    const mini = acquirePlaybackSession(scene, browserPlaybackRequest());
    await Promise.all([first.ready, mini.ready]);
    first.release();
    const next = acquirePlaybackSession(
      '00000000-0000-4000-8000-000000000002',
      browserPlaybackRequest()
    );
    await next.ready;
    expect(revokeCanonicalPlayback).not.toHaveBeenCalled();
    mini.release();
    next.release();
  });

  it('stops a started conversion at the end while Personalization is off', async () => {
    localStorage.setItem('sessionMode', 'ghost');
    try {
      const player = acquirePlaybackSession(
        scene,
        browserPlaybackRequest('edition', 'presentation', 'rendition')
      );
      const { sessionId } = await player.ready;
      player.release();
      await vi.advanceTimersByTimeAsync(30_000);
      expect(revokeCanonicalPlayback).toHaveBeenCalledExactlyOnceWith(sessionId);
    } finally {
      localStorage.removeItem('sessionMode');
    }
  });

  it('hands a speculative session to the selected player and reuses it across a remount', async () => {
    warmPlaybackSession(scene, browserPlaybackRequest());
    const first = acquirePlaybackSession(
      scene,
      browserPlaybackRequest('edition', 'presentation', 'rendition')
    );
    expect(await first.ready).toEqual(plan);
    first.release();
    const second = acquirePlaybackSession(
      scene,
      browserPlaybackRequest('edition', 'presentation', 'rendition')
    );
    expect(await second.ready).toEqual(plan);
    expect(isCanonicalPlaybackReady).toHaveBeenLastCalledWith(
      plan.masterManifestUrl,
      expect.any(AbortSignal),
      { reuseMaster: true }
    );
    expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(1);
    expect(revokeCanonicalPlayback).not.toHaveBeenCalled();
    second.release();
    await vi.advanceTimersByTimeAsync(30_000);
    expect(revokeCanonicalPlayback).toHaveBeenCalledWith('session-one');
  });

  it('does not hand off a differently selected rendition', async () => {
    warmPlaybackSession(scene, browserPlaybackRequest());
    const lease = acquirePlaybackSession(
      scene,
      browserPlaybackRequest('edition', 'presentation', 'other')
    );
    await lease.ready;
    expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(2);
    lease.release();
  });

  it('plans Auto again when returning from a manually pinned rendition', async () => {
    const fixed = acquirePlaybackSession(
      scene,
      browserPlaybackRequest('edition', 'presentation', 'rendition')
    );
    await fixed.ready;
    fixed.release();
    const autoPlan = { ...plan, sessionId: 'auto', rendition: { ...plan.rendition, id: 'best' } };
    vi.mocked(resolveCanonicalPlayback).mockResolvedValue(autoPlan);

    const auto = acquirePlaybackSession(scene, browserPlaybackRequest('edition', 'presentation'));

    expect(await auto.ready).toEqual(autoPlan);
    auto.release();
  });

  it('prepares a retained transcode while its master is revalidated', async () => {
    const transcode = { ...plan, intent: 'transcode' } as typeof plan;
    vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce(transcode);
    const first = acquirePlaybackSession(scene, browserPlaybackRequest());
    await first.ready;
    first.release();
    const check = Promise.withResolvers<boolean>();
    vi.mocked(isCanonicalPlaybackReady).mockReturnValueOnce(check.promise);
    const onPreparing = vi.fn();
    const next = acquirePlaybackSession(scene, browserPlaybackRequest(), { onPreparing });
    await Promise.resolve();
    expect(onPreparing).toHaveBeenCalledExactlyOnceWith(transcode);
    check.resolve(true);
    expect(await next.ready).toEqual(transcode);
    next.release();
  });

  it('makes both holders wait for the same retained-session check', async () => {
    const first = acquirePlaybackSession(scene, browserPlaybackRequest());
    await first.ready;
    first.release();
    const check = Promise.withResolvers<boolean>();
    vi.mocked(isCanonicalPlaybackReady).mockReturnValueOnce(check.promise);
    const page = acquirePlaybackSession(scene, browserPlaybackRequest());
    const mini = acquirePlaybackSession(scene, browserPlaybackRequest());
    const ready = vi.fn();
    void page.ready.then(ready);
    void mini.ready.then(ready);
    await vi.advanceTimersByTimeAsync(0);
    expect(ready).not.toHaveBeenCalled();
    expect(isCanonicalPlaybackReady).toHaveBeenCalledTimes(2);
    check.resolve(true);
    expect(await Promise.all([page.ready, mini.ready])).toEqual([plan, plan]);
    expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(1);
    page.release();
    mini.release();
  });

  it('shares one replacement and revokes only once when a retained session fails validation', async () => {
    const first = acquirePlaybackSession(scene, browserPlaybackRequest());
    await first.ready;
    first.release();
    const replacement = {
      ...plan,
      sessionId: 'replacement',
      masterManifestUrl: '/replacement.m3u8',
    };
    const check = Promise.withResolvers<boolean>();
    vi.mocked(isCanonicalPlaybackReady).mockReturnValueOnce(check.promise);
    vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce(replacement);
    const page = acquirePlaybackSession(scene, browserPlaybackRequest());
    const mini = acquirePlaybackSession(scene, browserPlaybackRequest());
    check.resolve(false);
    expect(await Promise.all([page.ready, mini.ready])).toEqual([replacement, replacement]);
    expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(2);
    expect(revokeCanonicalPlayback).toHaveBeenCalledExactlyOnceWith(plan.sessionId);
    page.release();
    await vi.advanceTimersByTimeAsync(30_000);
    expect(revokeCanonicalPlayback).toHaveBeenCalledTimes(1);
    mini.release();
    await vi.advanceTimersByTimeAsync(30_000);
    expect(revokeCanonicalPlayback).toHaveBeenLastCalledWith(replacement.sessionId);
  });

  it('does not recreate a retained session after an account switch during validation', async () => {
    const first = acquirePlaybackSession(scene, browserPlaybackRequest());
    await first.ready;
    first.release();
    const check = Promise.withResolvers<boolean>();
    vi.mocked(isCanonicalPlaybackReady).mockReturnValueOnce(check.promise);
    const page = acquirePlaybackSession(scene, browserPlaybackRequest());
    const mini = acquirePlaybackSession(scene, browserPlaybackRequest());
    clearFromShell();
    check.resolve(false);
    const result = await Promise.allSettled([page.ready, mini.ready]);
    expect(result.map((item) => item.status)).toEqual(['rejected', 'rejected']);
    expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(1);
    page.release();
    mini.release();
  });

  it('replaces a retained progressive session that failed after initial readiness', async () => {
    const first = acquirePlaybackSession(scene, browserPlaybackRequest());
    await first.ready;
    first.release();
    vi.mocked(isCanonicalPlaybackReady).mockRejectedValueOnce(new Error('Session failed'));
    const replacement = { ...plan, sessionId: 'replacement' };
    vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce(replacement);
    const second = acquirePlaybackSession(scene, browserPlaybackRequest());
    expect(await second.ready).toEqual(replacement);
    expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(2);
    expect(revokeCanonicalPlayback).toHaveBeenCalledWith(plan.sessionId);
    second.release();
  });

  it('checks readiness every 100ms in the first second, then less often', async () => {
    vi.mocked(isCanonicalPlaybackReady).mockResolvedValueOnce(false).mockResolvedValue(true);
    const lease = acquirePlaybackSession(scene, browserPlaybackRequest());
    let ready = false;
    void lease.ready.then(() => (ready = true));
    await vi.advanceTimersByTimeAsync(99);
    expect(ready).toBe(false);
    await vi.advanceTimersByTimeAsync(1);
    expect(await lease.ready).toEqual(plan);
    lease.release();
    expect([0, 9, 10, 25, 26, 60].map(readinessPollDelay)).toEqual([
      100, 100, 250, 250, 1_000, 1_000,
    ]);
  });

  it('asks again at once after the server held a not-ready answer', async () => {
    // The server holds each answer up to its deadline: no pause is added between them.
    const held = () => new Promise<boolean>((done) => setTimeout(() => done(false), 10_000));
    vi.mocked(isCanonicalPlaybackReady)
      .mockImplementationOnce(held)
      .mockImplementationOnce(held)
      .mockResolvedValue(true);
    const lease = acquirePlaybackSession(scene, browserPlaybackRequest());
    let ready = false;
    void lease.ready.then(() => (ready = true));
    await vi.advanceTimersByTimeAsync(20_000);
    expect(ready).toBe(true);
    expect(vi.mocked(isCanonicalPlaybackReady).mock.calls.map(([, , options]) => options)).toEqual([
      { wait: true, reuseMaster: true },
      { wait: true, reuseMaster: true },
      { wait: true, reuseMaster: true },
    ]);
    lease.release();
  });

  it('revokes a late creation response after identity cache clearing', async () => {
    let resolve!: (value: typeof plan) => void;
    vi.mocked(resolveCanonicalPlayback).mockReturnValue(
      new Promise((done) => {
        resolve = done;
      })
    );
    warmPlaybackSession(scene, browserPlaybackRequest());
    clearPlaybackSessions();
    resolve(plan);
    await vi.advanceTimersByTimeAsync(0);
    expect(revokeCanonicalPlayback).toHaveBeenCalledWith('session-one');
    expect(isCanonicalPlaybackReady).not.toHaveBeenCalled();
  });

  it('waits for a superseded speculative session to be revoked before creating another', async () => {
    let finish!: (value: typeof plan) => void;
    vi.mocked(resolveCanonicalPlayback).mockReturnValueOnce(
      new Promise((done) => {
        finish = done;
      })
    );
    warmPlaybackSession(scene, browserPlaybackRequest());
    await vi.advanceTimersByTimeAsync(0);
    warmPlaybackSession('00000000-0000-4000-8000-000000000002', browserPlaybackRequest());
    await vi.advanceTimersByTimeAsync(0);
    expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(1);
    finish(plan);
    await vi.advanceTimersByTimeAsync(0);
    expect(revokeCanonicalPlayback).toHaveBeenCalledWith(plan.sessionId);
    expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(2);
  });

  it('keeps only one speculative session and never evicts active playback', async () => {
    warmPlaybackSession(scene, browserPlaybackRequest());
    await vi.advanceTimersByTimeAsync(0);
    warmPlaybackSession('00000000-0000-4000-8000-000000000002', browserPlaybackRequest());
    await vi.advanceTimersByTimeAsync(0);
    expect(revokeCanonicalPlayback).toHaveBeenCalledTimes(1);
    clearPlaybackSessions();
    const active = acquirePlaybackSession(scene, browserPlaybackRequest());
    await active.ready;
    const count = vi.mocked(resolveCanonicalPlayback).mock.calls.length;
    warmPlaybackSession('00000000-0000-4000-8000-000000000003', browserPlaybackRequest());
    expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(count);
    active.release();
  });

  it('drops a session that must restart for every consumer and shares one replacement', async () => {
    const replacement = { ...plan, sessionId: 'session-two', masterManifestUrl: '/two.m3u8' };
    vi.mocked(resolveCanonicalPlayback)
      .mockResolvedValueOnce(plan)
      .mockResolvedValueOnce(replacement as typeof plan);
    const request = browserPlaybackRequest('edition', 'presentation', 'rendition');
    // The page player and the mini-player share one session.
    const page = acquirePlaybackSession(scene, request);
    const mini = acquirePlaybackSession(scene, request);
    expect(await page.ready).toEqual(plan);
    expect(await mini.ready).toEqual(plan);

    // The page player learns the session must restart and replaces it.
    markPlaybackSessionDead('session-one');
    page.release();
    const pageReplacement = acquirePlaybackSession(scene, request);
    expect((await pageReplacement.ready).sessionId).toBe('session-two');

    // The mini-player, still holding the dead lease, moves to that same replacement.
    mini.release();
    const miniReplacement = acquirePlaybackSession(scene, request);
    expect((await miniReplacement.ready).sessionId).toBe('session-two');
    expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(2);
    pageReplacement.release();
    miniReplacement.release();
  });

  it('reuses confirmed VOD for forward seeks without fetching the old opening segment', async () => {
    const vod = { ...plan, intent: 'transcode', startPositionMs: 12000 } as typeof plan;
    vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce(vod);
    const fetchMock = vi.fn().mockResolvedValue(new Response());
    vi.stubGlobal('fetch', fetchMock);
    try {
      vi.mocked(isCanonicalPlaybackReady).mockImplementation(async (url, signal) => {
        rememberManifest(
          url,
          '#EXTM3U',
          signal,
          new Headers({
            'Velvet-Playback-Vod': '1',
            'Velvet-Playback-Init': 'a'.repeat(32),
            'Velvet-Playback-Segment': 'b'.repeat(32),
          })
        );
        return true;
      });
      const first = acquirePlaybackSession(
        scene,
        browserPlaybackRequest('edition', undefined, undefined, { startPositionMs: 12000 })
      );
      expect(isSeekableVodPlan(await first.ready)).toBe(true);
      expect(fetchMock).toHaveBeenCalledTimes(2);
      first.release();
      fetchMock.mockClear();
      const later = acquirePlaybackSession(
        scene,
        browserPlaybackRequest('edition', undefined, undefined, { startPositionMs: 32000 })
      );
      expect(await later.ready).toBe(vod);
      expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(1);
      expect(fetchMock.mock.calls.map(([url]) => url.pathname)).toEqual([
        '/resources/' + 'a'.repeat(32),
      ]);
      later.release();
      const earlier = acquirePlaybackSession(scene, browserPlaybackRequest('edition'));
      await earlier.ready;
      expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(2);
      earlier.release();
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('does not fetch opening files for a speculative session or a released lease', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response());
    vi.stubGlobal('fetch', fetchMock);
    try {
      vi.mocked(isCanonicalPlaybackReady).mockImplementation(async (url, signal) => {
        rememberManifest(
          url,
          '#EXTM3U',
          signal,
          new Headers({ 'Velvet-Playback-Init': 'a'.repeat(32) })
        );
        return true;
      });
      warmPlaybackSession(scene, browserPlaybackRequest());
      await vi.advanceTimersByTimeAsync(0);
      expect(fetchMock).not.toHaveBeenCalled();
      const lease = acquirePlaybackSession(scene, browserPlaybackRequest());
      lease.release();
      await lease.ready;
      expect(fetchMock).not.toHaveBeenCalled();
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('does not reuse a transcode that starts elsewhere than the requested position', async () => {
    const transcode = { ...plan, intent: 'transcode', startPositionMs: 0 } as typeof plan;
    const later = { ...transcode, sessionId: 'session-later', startPositionMs: 1_800_000 };
    vi.mocked(resolveCanonicalPlayback)
      .mockResolvedValueOnce(transcode)
      .mockResolvedValueOnce(later as typeof plan);
    const fromStart = acquirePlaybackSession(scene, browserPlaybackRequest('edition'));
    expect(await fromStart.ready).toEqual(transcode);
    fromStart.release();
    const resume = acquirePlaybackSession(
      scene,
      browserPlaybackRequest('edition', undefined, undefined, { startPositionMs: 1_801_000 })
    );
    expect((await resume.ready).sessionId).toBe('session-later');
    expect(vi.mocked(resolveCanonicalPlayback).mock.calls[1]?.[1]).toMatchObject({
      startPositionMs: 1_801_000,
    });
    resume.release();
  });

  it('reuses a direct session only for starts at or after its keyframe start', async () => {
    const direct = { ...plan, intent: 'direct', startPositionMs: 1_795_000 } as typeof plan;
    const earlier = { ...direct, sessionId: 'session-earlier', startPositionMs: 0 };
    vi.mocked(resolveCanonicalPlayback)
      .mockResolvedValueOnce(direct)
      .mockResolvedValueOnce(earlier as typeof plan);
    const resume = acquirePlaybackSession(
      scene,
      browserPlaybackRequest('edition', undefined, undefined, { startPositionMs: 1_801_000 })
    );
    expect(await resume.ready).toEqual(direct);
    resume.release();
    const later = acquirePlaybackSession(
      scene,
      browserPlaybackRequest('edition', undefined, undefined, { startPositionMs: 2_400_000 })
    );
    expect((await later.ready).sessionId).toBe(direct.sessionId);
    later.release();
    const fromStart = acquirePlaybackSession(scene, browserPlaybackRequest('edition'));
    expect((await fromStart.ready).sessionId).toBe('session-earlier');
    fromStart.release();
  });

  it.each([
    { startPositionMs: 0, expected: 0 },
    { startPositionMs: 24_600, expected: 1 },
    { startPositionMs: 24_000, expected: 0 },
  ])(
    'checks the confirmed opening at $startPositionMs before prefetching',
    async ({ startPositionMs, expected }) => {
      const complete = {
        ...plan,
        intent: 'transcode',
        startPositionMs,
      } as typeof plan;
      vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce(complete);
      const fetchMock = vi.fn().mockResolvedValue(new Response());
      vi.stubGlobal('fetch', fetchMock);
      try {
        rememberManifest(
          plan.masterManifestUrl,
          '#EXTM3U',
          undefined,
          new Headers({
            'Velvet-Playback-Vod': '1',
            'Velvet-Playback-Segment': 'b'.repeat(32),
          })
        );
        const request = browserPlaybackRequest('edition', undefined, undefined, {
          startPositionMs: 25_000,
        });
        const lease = acquirePlaybackSession(scene, request);
        expect(isSeekableVodPlan(await lease.ready)).toBe(true);
        expect(fetchMock).toHaveBeenCalledTimes(expected);
        lease.release();
      } finally {
        vi.unstubAllGlobals();
      }
    }
  );

  it('keeps a complete cached package the server chose for a later start, for page and mini', async () => {
    // Asked for 600 s, the server serves a complete cached package from the beginning.
    const complete = {
      ...plan,
      intent: 'transcode',
      startPositionMs: 0,
      reasonCodes: ['eligible_hardware_selected', 'complete_package_cached'],
    } as typeof plan;
    vi.mocked(resolveCanonicalPlayback).mockResolvedValue(complete);
    const request = browserPlaybackRequest('edition', undefined, undefined, {
      startPositionMs: 600_000,
    });
    const page = acquirePlaybackSession(scene, request);
    const mini = acquirePlaybackSession(scene, request);
    expect(await page.ready).toEqual(complete);
    expect(await mini.ready).toEqual(complete);
    expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(1);
    page.release();
    mini.release();
  });
  describe('loading stages', () => {
    it('tells each holder once when the server answers 425 for the manifest', async () => {
      const transcode = { ...plan, intent: 'transcode' } as typeof plan;
      vi.mocked(resolveCanonicalPlayback).mockResolvedValue(transcode);
      vi.mocked(isCanonicalPlaybackReady)
        .mockResolvedValueOnce(false)
        .mockResolvedValueOnce(false)
        .mockResolvedValue(true);
      const onPreparing = vi.fn();
      const page = acquirePlaybackSession(scene, browserPlaybackRequest(), { onPreparing });
      await vi.advanceTimersByTimeAsync(0);
      expect(onPreparing).toHaveBeenCalledTimes(1);
      expect(onPreparing).toHaveBeenCalledWith(transcode);
      // A second holder of the same waiting session hears at once.
      const lateHolder = vi.fn();
      const mini = acquirePlaybackSession(scene, browserPlaybackRequest(), {
        onPreparing: lateHolder,
      });
      expect(lateHolder).toHaveBeenCalledWith(transcode);
      await vi.advanceTimersByTimeAsync(500);
      expect(await page.ready).toEqual(transcode);
      expect(onPreparing).toHaveBeenCalledTimes(1);
      page.release();
      mini.release();
    });

    it('prepares a new copy once and skips preparation for an already active master', async () => {
      const copy = { ...plan, intent: 'direct' } as typeof plan;
      vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce(copy);
      const onPreparing = vi.fn();
      const lease = acquirePlaybackSession(scene, browserPlaybackRequest(), { onPreparing });
      await lease.ready;
      expect(onPreparing).toHaveBeenCalledExactlyOnceWith(copy);
      const lateHolder = vi.fn();
      const mini = acquirePlaybackSession(scene, browserPlaybackRequest(), {
        onPreparing: lateHolder,
      });
      expect(await mini.ready).toBe(copy);
      expect(lateHolder).not.toHaveBeenCalled();
      mini.release();
      lease.release();
    });

    it('names an ended transcode a conversion failure and an ended direct session a playback failure', async () => {
      vi.mocked(isCanonicalPlaybackReady).mockRejectedValue(
        new PlaybackPreparationError('session_failed')
      );
      vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce({
        ...plan,
        intent: 'transcode',
      } as typeof plan);
      const transcode = acquirePlaybackSession(scene, browserPlaybackRequest());
      await expect(transcode.ready).rejects.toMatchObject({ kind: 'conversion_failed' });
      transcode.release();
      vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce({
        ...plan,
        sessionId: 'direct',
        intent: 'direct',
      } as typeof plan);
      const direct = acquirePlaybackSession(scene, browserPlaybackRequest());
      await expect(direct.ready).rejects.toMatchObject({ kind: 'session_failed' });
      direct.release();
    });

    it('names the rendition of a refused copy, never of a converted picture or another failure', async () => {
      const refusal = async (intent: string, action: string, cause: unknown) => {
        vi.mocked(isCanonicalPlaybackReady).mockRejectedValue(
          new PlaybackPreparationError('session_failed', { cause })
        );
        vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce({
          ...plan,
          intent,
          rendition: { id: 'rendition' },
          streamPlan: { video: { action } },
        } as typeof plan);
        const lease = acquirePlaybackSession(scene, browserPlaybackRequest());
        const error = await lease.ready.catch((reason: unknown) => reason);
        lease.release();
        return (error as PlaybackPreparationError).refusedCopy;
      };
      expect(await refusal('direct', 'copy', 'playback_failed')).toBe('rendition');
      expect(await refusal('remux', 'copy', 'playback_failed')).toBe('rendition');
      expect(await refusal('transcode', 'copy', 'playback_failed')).toBe('rendition');
      expect(await refusal('transcode', 'transcode', 'playback_failed')).toBeUndefined();
      expect(await refusal('direct', 'copy', null)).toBeUndefined();
    });

    it('names a session that never became ready a timeout', async () => {
      vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(false);
      const lease = acquirePlaybackSession(scene, browserPlaybackRequest());
      const outcome = expect(lease.ready).rejects.toMatchObject({ kind: 'timed_out' });
      await vi.advanceTimersByTimeAsync(121_000);
      await outcome;
      lease.release();
    });

    it('replaces an unheld waiting session only after it is revoked', async () => {
      vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(false);
      const first = acquirePlaybackSession(scene, browserPlaybackRequest());
      void first.ready.catch(() => undefined);
      await vi.advanceTimersByTimeAsync(0);
      first.release();

      let revoked!: () => void;
      vi.mocked(revokeCanonicalPlayback).mockReturnValueOnce(
        new Promise((done) => {
          revoked = () => done(undefined);
        })
      );
      vi.mocked(resolveCanonicalPlayback).mockResolvedValueOnce({
        ...plan,
        sessionId: 'replacement',
      });
      vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(true);
      const second = acquirePlaybackSession(scene, browserPlaybackRequest(), { replace: true });
      await vi.advanceTimersByTimeAsync(0);
      expect(revokeCanonicalPlayback).toHaveBeenCalledWith('session-one');
      expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(1);
      revoked();
      expect((await second.ready).sessionId).toBe('replacement');
      expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(2);
      second.release();
    });

    it('stops waiting for a revocation that cannot happen yet', async () => {
      // The first plan request never answers, so its session cannot be revoked yet.
      vi.mocked(resolveCanonicalPlayback).mockReturnValueOnce(new Promise(() => undefined));
      const first = acquirePlaybackSession(scene, browserPlaybackRequest());
      void first.ready.catch(() => undefined);
      first.release();
      const second = acquirePlaybackSession(scene, browserPlaybackRequest(), { replace: true });
      await vi.advanceTimersByTimeAsync(2_999);
      expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(1);
      await vi.advanceTimersByTimeAsync(1);
      expect(await second.ready).toEqual(plan);
      expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(2);
      second.release();
    });

    it('never retires a session another player holds', async () => {
      const mini = acquirePlaybackSession(scene, browserPlaybackRequest());
      await mini.ready;
      const page = acquirePlaybackSession(scene, browserPlaybackRequest(), { replace: true });
      expect(await page.ready).toEqual(plan);
      expect(revokeCanonicalPlayback).not.toHaveBeenCalled();
      expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(1);
      page.release();
      mini.release();
    });
  });
});
