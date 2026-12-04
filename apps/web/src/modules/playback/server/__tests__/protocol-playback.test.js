import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  createProtocolLifecycleTailStore,
  normalizePlaybackProgress,
  reportProtocolPlaybackProgress,
  resetProtocolPlaybackLifecycleForTests,
  toNormalizedProtocolPlaybackEvent,
} from '../protocol-playback.js';

const CANONICAL_ID = '0d2da385-4494-4fb4-a853-9768f4f62991';
const noTail = async () => null;
const flush = () => new Promise((resolve) => setTimeout(resolve, 0));

describe('protocol playback reporting', () => {
  beforeEach(() => resetProtocolPlaybackLifecycleForTests());
  it('normalizes and sequences protocol lifecycle events before persistence', async () => {
    const updatePlaybackProgress = vi.fn(() => true);
    const resolveCanonicalSceneId = vi.fn(async () => CANONICAL_ID);

    await expect(
      reportProtocolPlaybackProgress({ updatePlaybackProgress }, 'user-1', '42', 50, 20, {
        kind: 'progress',
        resolveCanonicalSceneId,
        loadLifecycleTail: noTail,
      })
    ).resolves.toBe(true);
    expect(updatePlaybackProgress).toHaveBeenCalledWith(
      'user-1',
      CANONICAL_ID,
      20,
      20,
      expect.objectContaining({ kind: 'started', sequence: 1, canonicalSceneId: CANONICAL_ID })
    );
  });

  it('returns a safe zero-duration fact for malformed protocol values', () => {
    expect(normalizePlaybackProgress(-4, 'invalid')).toEqual({
      positionSeconds: 0,
      durationSeconds: 0,
    });
  });

  it('normalizes Jellyfin, Emby, DeoVR, and WebXR into the shared lifecycle shape', () => {
    expect(
      toNormalizedProtocolPlaybackEvent(CANONICAL_ID, 12, 100, 'progress', {
        eventId: 'event-1',
        sequence: 3,
      })
    ).toEqual({
      eventId: 'event-1',
      sequence: 3,
      kind: 'progress',
      canonicalSceneId: CANONICAL_ID,
      positionMs: 12_000,
      durationMs: 100_000,
      playbackRate: 1,
      reason: 'protocol',
    });
  });

  it('keeps legacy protocol IDs local instead of relabeling them as canonical IDs', async () => {
    const updatePlaybackProgress = vi.fn(() => true);
    await expect(
      reportProtocolPlaybackProgress({ updatePlaybackProgress }, 'user-1', '42', 12, 100)
    ).resolves.toBe(true);
    expect(updatePlaybackProgress).toHaveBeenCalledWith('user-1', '42', 12, 100);
  });

  it('treats a version 7 scene id as canonical without resolving it', async () => {
    const v7Id = '0195f3a2-1111-7000-8000-000000000001';
    const updatePlaybackProgress = vi.fn(() => true);
    await reportProtocolPlaybackProgress({ updatePlaybackProgress }, 'user-1', v7Id, 12, 100, {
      loadLifecycleTail: noTail,
    });
    expect(updatePlaybackProgress).toHaveBeenCalledWith(
      'user-1',
      v7Id,
      12,
      100,
      expect.objectContaining({ canonicalSceneId: v7Id })
    );
  });

  it('does not advance sequence until persistence accepts the event', async () => {
    const updatePlaybackProgress = vi
      .fn()
      .mockRejectedValueOnce(new Error('interrupted'))
      .mockResolvedValueOnce(true);
    const resolveCanonicalSceneId = vi.fn(async () => CANONICAL_ID);

    await expect(
      reportProtocolPlaybackProgress({ updatePlaybackProgress }, 'user-1', '42', 12, 100, {
        resolveCanonicalSceneId,
        loadLifecycleTail: noTail,
      })
    ).rejects.toThrow('interrupted');
    await reportProtocolPlaybackProgress({ updatePlaybackProgress }, 'user-1', '42', 13, 100, {
      resolveCanonicalSceneId,
      loadLifecycleTail: noTail,
    });

    expect(updatePlaybackProgress.mock.calls.map((call) => call[4].sequence)).toEqual([1, 1]);
    expect(updatePlaybackProgress.mock.calls.map((call) => call[4].eventId)).toEqual([
      updatePlaybackProgress.mock.calls[0][4].eventId,
      updatePlaybackProgress.mock.calls[0][4].eventId,
    ]);
  });

  it('rejects invalid lifecycle kinds, loops, and unknown-duration normalized events', async () => {
    const updatePlaybackProgress = vi.fn(() => true);
    const resolveCanonicalSceneId = vi.fn(async () => CANONICAL_ID);

    expect(
      reportProtocolPlaybackProgress({ updatePlaybackProgress }, 'user-1', '42', 0, 100, {
        kind: 'invented',
        resolveCanonicalSceneId,
        loadLifecycleTail: noTail,
      })
    ).toBe(false);
    expect(
      reportProtocolPlaybackProgress({ updatePlaybackProgress }, 'user-1', '42', 0, 100, {
        loopStartMs: 20,
        loopEndMs: 10,
        resolveCanonicalSceneId,
        loadLifecycleTail: noTail,
      })
    ).toBe(false);
    await expect(
      reportProtocolPlaybackProgress({ updatePlaybackProgress }, 'user-1', '42', 0, 0, {
        resolveCanonicalSceneId,
        loadLifecycleTail: noTail,
      })
    ).resolves.toBe(false);
    expect(
      reportProtocolPlaybackProgress({ updatePlaybackProgress }, 'user-1', '42', 0, 100, {
        loopStartMs: 90_000,
        loopEndMs: 110_000,
        resolveCanonicalSceneId,
      })
    ).toBe(false);
    expect(updatePlaybackProgress).not.toHaveBeenCalled();
  });

  it('serializes overlapping reports for one canonical session', async () => {
    const releases = [];
    const updatePlaybackProgress = vi.fn(
      () => new Promise((resolve) => releases.push(() => resolve(true)))
    );
    const resolveCanonicalSceneId = vi.fn(async () => CANONICAL_ID);

    const first = reportProtocolPlaybackProgress(
      { updatePlaybackProgress },
      'user-1',
      '42',
      12,
      100,
      { resolveCanonicalSceneId, loadLifecycleTail: noTail }
    );
    const second = reportProtocolPlaybackProgress(
      { updatePlaybackProgress },
      'user-1',
      '42',
      13,
      100,
      { resolveCanonicalSceneId, loadLifecycleTail: noTail }
    );
    await flush();
    expect(updatePlaybackProgress).toHaveBeenCalledTimes(1);
    releases.shift()();
    await flush();
    expect(updatePlaybackProgress).toHaveBeenCalledTimes(2);
    releases.shift()();
    await Promise.all([first, second]);
    expect(updatePlaybackProgress.mock.calls.map((call) => call[4].sequence)).toEqual([1, 2]);
  });

  it('hydrates the authoritative tail after process-local state is lost', async () => {
    const updatePlaybackProgress = vi.fn(() => true);
    const resolveCanonicalSceneId = vi.fn(async () => CANONICAL_ID);
    const loadLifecycleTail = vi.fn(async () => ({ sequence: 8, kind: 'progress' }));

    await reportProtocolPlaybackProgress({ updatePlaybackProgress }, 'user-1', '42', 20, 100, {
      resolveCanonicalSceneId,
      loadLifecycleTail,
    });

    expect(updatePlaybackProgress.mock.calls[0][4]).toMatchObject({
      sequence: 9,
      kind: 'progress',
    });
  });

  it('persists a bounded operational tail for protocol reconnects', async () => {
    const values = new Map();
    const keyValueStore = {
      get: vi.fn(async (key) => values.get(key) || null),
      set: vi.fn(async (key, value, _ttl) => {
        values.set(key, value);
        return true;
      }),
    };
    const lifecycleTailStore = createProtocolLifecycleTailStore(keyValueStore);
    const updatePlaybackProgress = vi.fn(() => true);

    await reportProtocolPlaybackProgress(
      { updatePlaybackProgress },
      'viewer@example.test',
      CANONICAL_ID,
      20,
      100,
      { lifecycleTailStore }
    );
    resetProtocolPlaybackLifecycleForTests();
    await reportProtocolPlaybackProgress(
      { updatePlaybackProgress },
      'viewer@example.test',
      CANONICAL_ID,
      21,
      100,
      { lifecycleTailStore }
    );

    expect(updatePlaybackProgress.mock.calls.map((call) => call[4].sequence)).toEqual([1, 2]);
    expect(keyValueStore.set).toHaveBeenCalledWith(
      expect.stringMatching(/^playback:protocol-tail:[0-9a-f]{64}$/),
      expect.objectContaining({ sequence: 2, kind: 'progress' }),
      6 * 60 * 60
    );
  });

  it('rejects new protocol sessions when the bounded in-flight queue is saturated', async () => {
    const releases = [];
    const lifecycleTailStore = {
      load: vi.fn(async () => null),
      save: vi.fn(() => new Promise((resolve) => releases.push(() => resolve(true)))),
    };
    const updatePlaybackProgress = vi.fn(async () => true);
    const reports = Array.from({ length: 128 }, (_, index) => {
      const canonicalSceneId = `00000000-0000-4000-8000-${String(index).padStart(12, '0')}`;
      return reportProtocolPlaybackProgress(
        { updatePlaybackProgress },
        'user-1',
        canonicalSceneId,
        1,
        100,
        { lifecycleTailStore }
      );
    });
    await flush();

    await expect(
      reportProtocolPlaybackProgress(
        { updatePlaybackProgress },
        'user-1',
        '00000000-0000-4000-8000-000000000999',
        1,
        100,
        { lifecycleTailStore }
      )
    ).resolves.toBe(false);

    releases.splice(0).forEach((release) => release());
    await Promise.all(reports);
  });

  it('bounds queued reports for one protocol session', async () => {
    let release;
    const lifecycleTailStore = {
      load: vi.fn(async () => null),
      save: vi.fn(() => new Promise((resolve) => (release = () => resolve(true)))),
    };
    const updatePlaybackProgress = vi.fn(async () => true);
    const reports = Array.from({ length: 9 }, () =>
      reportProtocolPlaybackProgress({ updatePlaybackProgress }, 'user-1', CANONICAL_ID, 1, 100, {
        lifecycleTailStore,
      })
    );
    await flush();

    await expect(reports.at(-1)).resolves.toBe(false);
    release();
    for (let index = 0; index < 7; index += 1) {
      await flush();
      release();
    }
    await Promise.all(reports.slice(0, 8));
  });
});
