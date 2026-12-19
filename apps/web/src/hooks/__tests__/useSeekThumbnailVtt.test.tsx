import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

import { useSeekThumbnailVtt } from '../useSeekThumbnailVtt';
import type { PackedEye } from '../../platform/velvet/stereoEye';

const track = 'WEBVTT\n\n00:00.000 --> 00:10.000\nsprite.jpg#xywh=0,0,160,90\n';

beforeEach(() => {
  vi.stubGlobal(
    'URL',
    class extends URL {
      static createObjectURL = vi.fn(() => 'blob:track');
      static revokeObjectURL = vi.fn();
    }
  );
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('waits through a cold start and bounds the wait for a missing frame callback after decode', () => {
  vi.useFakeTimers();
  const video = document.createElement('video');
  let present!: VideoFrameRequestCallback;
  video.requestVideoFrameCallback = (callback) => {
    present = callback;
    return 0;
  };
  video.cancelVideoFrameCallback = vi.fn();
  const fetchTrack = vi.fn(() => new Promise<Response>(() => {}));
  vi.stubGlobal('fetch', fetchTrack);
  renderHook(() => useSeekThumbnailVtt('/seek.vtt', undefined, video));
  vi.advanceTimersByTime(10_000);
  expect(fetchTrack).not.toHaveBeenCalled();
  video.dispatchEvent(new Event('loadeddata'));
  vi.advanceTimersByTime(750);
  video.dispatchEvent(new Event('playing'));
  vi.advanceTimersByTime(250);
  expect(video.cancelVideoFrameCallback).toHaveBeenCalledWith(0);
  present(0, {} as VideoFrameCallbackMetadata);
  expect(fetchTrack).toHaveBeenCalledTimes(1);
});

it('cancels a retired opening and falls back to decoded data without frame callbacks', () => {
  vi.useFakeTimers();
  const first = document.createElement('video');
  let late!: VideoFrameRequestCallback;
  first.requestVideoFrameCallback = (callback) => {
    late = callback;
    return 3;
  };
  first.cancelVideoFrameCallback = vi.fn();
  const fetchTrack = vi.fn(() => new Promise<Response>(() => {}));
  vi.stubGlobal('fetch', fetchTrack);
  const { rerender } = renderHook(
    ({ path, video }) => useSeekThumbnailVtt(path, undefined, video),
    {
      initialProps: { path: '/old.vtt', video: first },
    }
  );
  first.dispatchEvent(new Event('loadeddata'));
  const replacement = document.createElement('video');
  rerender({ path: '/new.vtt', video: replacement });
  expect(first.cancelVideoFrameCallback).toHaveBeenCalledWith(3);
  late(0, {} as VideoFrameCallbackMetadata);
  vi.advanceTimersByTime(2000);
  expect(fetchTrack).not.toHaveBeenCalled();
  replacement.dispatchEvent(new Event('loadeddata'));
  expect(fetchTrack).toHaveBeenCalledExactlyOnceWith(
    '/new.vtt',
    expect.objectContaining({ priority: 'low' })
  );
});

it('retires the previous scene track while the replacement is loading', async () => {
  let finishReplacement!: (response: Response) => void;
  const fetchTrack = vi
    .fn<Parameters<typeof fetch>, ReturnType<typeof fetch>>()
    .mockResolvedValueOnce(new Response(track))
    .mockImplementationOnce(
      () =>
        new Promise<Response>((resolve) => {
          finishReplacement = resolve;
        })
    );
  vi.stubGlobal('fetch', fetchTrack);
  vi.spyOn(URL, 'createObjectURL')
    .mockReturnValueOnce('blob:first')
    .mockReturnValueOnce('blob:second');
  const revoke = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
  const { result, rerender, unmount } = renderHook(({ path }) => useSeekThumbnailVtt(path), {
    initialProps: { path: '/first.vtt' },
  });
  await waitFor(() => expect(result.current).toBe('blob:first'));
  const firstSignal = fetchTrack.mock.calls[0][1]?.signal as AbortSignal;

  rerender({ path: '/second.vtt' });
  expect(result.current).toBeUndefined();
  expect(firstSignal.aborted).toBe(true);
  expect(revoke).toHaveBeenCalledWith('blob:first');
  await act(async () => {
    finishReplacement(new Response(track));
  });
  await waitFor(() => expect(result.current).toBe('blob:second'));
  unmount();
  expect(revoke).toHaveBeenCalledWith('blob:second');
});

it('aborts retired requests and ignores a late response even if transport ignores abort', async () => {
  let finish!: (response: Response) => void;
  const fetchTrack = vi.fn<Parameters<typeof fetch>, ReturnType<typeof fetch>>().mockImplementation(
    () =>
      new Promise<Response>((resolve) => {
        finish = resolve;
      })
  );
  vi.stubGlobal('fetch', fetchTrack);
  const create = vi.spyOn(URL, 'createObjectURL');
  const { unmount } = renderHook(() => useSeekThumbnailVtt('/retired.vtt'));
  const signal = fetchTrack.mock.calls[0][1]?.signal as AbortSignal;
  unmount();
  await act(async () => {
    finish(new Response(track));
  });
  expect(signal.aborted).toBe(true);
  expect(create).not.toHaveBeenCalled();
});

const readBlob = (blob: Blob) =>
  new Promise<string>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result));
    reader.onerror = () => reject(reader.error);
    reader.readAsText(blob);
  });

it('hands the player one eye of each stereo-packed sprite cell', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn().mockImplementation(async () => new Response(track))
  );
  const blobs: Blob[] = [];
  vi.spyOn(URL, 'createObjectURL').mockImplementation((blob) => {
    blobs.push(blob as Blob);
    return `blob:${blobs.length}`;
  });
  vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
  const { result, rerender } = renderHook(({ eye }) => useSeekThumbnailVtt('/scene.vtt', eye), {
    initialProps: {
      eye: { stereoLayout: 'side_by_side', index: 1 } as PackedEye | undefined,
    },
  });
  await waitFor(() => expect(result.current).toBe('blob:1'));
  expect(await readBlob(blobs[0])).toContain('sprite.jpg#xywh=80,0,80,90');

  rerender({ eye: undefined });
  await waitFor(() => expect(result.current).toBe('blob:2'));
  expect(await readBlob(blobs[1])).toContain('sprite.jpg#xywh=0,0,160,90');
});

it("never returns the previous eye's track for a new eye on the same timeline", async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn().mockImplementation(async () => new Response(track))
  );
  let created = 0;
  vi.spyOn(URL, 'createObjectURL').mockImplementation(() => `blob:${++created}`);
  vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
  const seen: Array<[number | undefined, string | undefined]> = [];
  const { result, rerender } = renderHook(
    ({ eye }) => {
      const value = useSeekThumbnailVtt('/scene.vtt', eye);
      seen.push([eye?.index, value]);
      return value;
    },
    { initialProps: { eye: { stereoLayout: 'side_by_side', index: 0 } as PackedEye } }
  );
  await waitFor(() => expect(result.current).toBe('blob:1'));
  rerender({ eye: { stereoLayout: 'side_by_side', index: 1 } });
  await waitFor(() => expect(result.current).toBe('blob:2'));
  expect(seen.filter(([index, value]) => index === 1 && value === 'blob:1')).toEqual([]);
});

it('shows no thumbnails rather than doubled ones when a stereo track cannot be read', async () => {
  const fetchTrack = vi.fn().mockRejectedValue(new Error('offline'));
  vi.stubGlobal('fetch', fetchTrack);
  const { result } = renderHook(() =>
    useSeekThumbnailVtt('/scene.vtt', { stereoLayout: 'top_bottom', index: 0 })
  );
  await waitFor(() => expect(fetchTrack).toHaveBeenCalled());
  await act(async () => {});
  expect(result.current).toBeUndefined();
});
