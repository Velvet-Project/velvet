import React from 'react';
import { i18n } from '@lingui/core';
import { generateMessageId } from '@lingui/message-utils/generateMessageId';
import { cleanup, fireEvent, render, renderHook, screen } from '@testing-library/react';
import { beforeEach, afterEach, describe, expect, it, vi } from 'vitest';
import VR180ProjectionSurface from '../VR180ProjectionSurface';
import { useDirectPlayWatchdog } from '../../hooks/useDirectPlayWatchdog';
import { isVRTextureLimitError, projectionScopeForMode } from '../../utils/vrProjection';

const draw = vi.hoisted(() => vi.fn());
const glState = vi.hoisted(() => ({ maxTexture: 16384, error: 0 }));
const remote = vi.hoisted(() => ({ pauseControls: vi.fn(), resumeControls: vi.fn() }));
const player = vi.hoisted(() => ({ fullscreen: false }));
vi.mock('@vidstack/react', () => ({
  useMediaRemote: () => remote,
  useMediaState: (key: keyof typeof player) => player[key],
}));
const uniform = vi.fn();
const extent = vi.fn();
const upload = vi.fn();
const update = vi.fn();
beforeEach(() => {
  const gl = {
    MAX_TEXTURE_SIZE: 3379,
    NO_ERROR: 0,
    getParameter: () => glState.maxTexture,
    getError: () => glState.error,
    createProgram: () => ({}),
    createShader: () => ({}),
    createTexture: () => ({}),
    getProgramParameter: () => true,
    getUniformLocation: (_: unknown, name: string) => name,
    uniform3f: uniform,
    texImage2D: upload,
    texSubImage2D: update,
    drawArrays: draw,
    shaderSource: vi.fn(),
    compileShader: vi.fn(),
    attachShader: vi.fn(),
    deleteShader: vi.fn(),
    deleteTexture: vi.fn(),
    deleteProgram: vi.fn(),
    useProgram: vi.fn(),
    linkProgram: vi.fn(),
    bindTexture: vi.fn(),
    texParameteri: vi.fn(),
    uniform1i: vi.fn(),
    uniform2f: extent,
    viewport: vi.fn(),
  };
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(
    gl as unknown as WebGL2RenderingContext
  );
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.clearAllMocks();
  glState.maxTexture = 16384;
  glState.error = 0;
  player.fullscreen = false;
});

function mountReporting(onError: (error: Error) => void) {
  const video = document.createElement('video');
  Object.defineProperties(video, {
    readyState: { value: 4 },
    videoWidth: { value: 8192 },
    videoHeight: { value: 4096 },
    paused: { configurable: true, value: true },
  });
  render(
    <VR180ProjectionSurface
      video={video}
      scope={projectionScopeForMode('vr180-sbs-left')!}
      onError={onError}
    />
  );
}

it('reports a frame above MAX_TEXTURE_SIZE as a texture limit, so playback can re-ask', () => {
  glState.maxTexture = 4096;
  const onError = vi.fn();
  mountReporting(onError);
  expect(onError).toHaveBeenCalledTimes(1);
  expect(isVRTextureLimitError(onError.mock.calls[0][0])).toBe(true);
});

it('reports a failed texture upload as a texture limit', () => {
  glState.error = 0x0505;
  const onError = vi.fn();
  mountReporting(onError);
  expect(onError).toHaveBeenCalled();
  expect(isVRTextureLimitError(onError.mock.calls[0][0])).toBe(true);
});

function mount(paused = false, width = 4096, height = 2048) {
  const video = document.createElement('video');
  const callbacks = new Map<number, VideoFrameRequestCallback>();
  let next = 0;
  Object.defineProperties(video, {
    readyState: { value: 4 },
    videoWidth: { configurable: true, value: width },
    videoHeight: { configurable: true, value: height },
    paused: { configurable: true, value: paused },
    requestVideoFrameCallback: {
      configurable: true,
      value: (callback: VideoFrameRequestCallback) => {
        callbacks.set(++next, callback);
        return next;
      },
    },
    cancelVideoFrameCallback: {
      configurable: true,
      writable: true,
      value: (id: number) => callbacks.delete(id),
    },
  });
  const scope = projectionScopeForMode('vr180-sbs-left');
  const onError = (error: Error) => {
    throw error;
  };
  const surface = (docked: boolean) => (
    <VR180ProjectionSurface video={video} scope={scope} onError={onError} docked={docked} />
  );
  const { rerender } = render(surface(false));
  const frame = (mediaTime = 1) => {
    for (const [id, callback] of [...callbacks]) {
      callbacks.delete(id);
      callback(1, {
        presentationTime: 1,
        expectedDisplayTime: 1,
        width: video.videoWidth,
        height: video.videoHeight,
        mediaTime,
        presentedFrames: 1,
        processingDuration: 0,
      });
    }
  };
  return { video, callbacks, frame, setDocked: (docked: boolean) => rerender(surface(docked)) };
}

it('keeps the camera and frame loop while the dock takes over gestures', () => {
  vi.stubGlobal('ResizeObserver', undefined);
  vi.stubGlobal('devicePixelRatio', 1);
  const { setDocked, frame } = mount();
  const canvas = screen.getByRole('application');
  const surface = screen.getByTestId('vr180-projection-surface');
  const marker = screen
    .getByRole('button', { name: 'Recenter view' })
    .querySelector('circle:last-child')!;
  fireEvent.keyDown(canvas, { key: 'ArrowRight' });
  const yaw = Number(marker.getAttribute('cx'));
  expect(yaw).toBeGreaterThan(12);

  setDocked(true);
  Object.defineProperties(surface, { clientWidth: { value: 356 }, clientHeight: { value: 200 } });
  fireEvent(window, new Event('resize'));
  expect(canvas).toHaveAttribute('width', '356');
  expect(canvas).toHaveAttribute('height', '200');
  const [, horizontal, vertical] = extent.mock.lastCall!;
  expect(horizontal / vertical).toBeCloseTo(356 / 200);
  expect(surface).toHaveAttribute('inert');
  expect(screen.queryByRole('button')).toBeNull();
  expect(fireEvent.keyDown(document.body, { key: 'ArrowRight' })).toBe(true);
  draw.mockClear();
  frame();
  expect(draw).toHaveBeenCalledTimes(1);

  player.fullscreen = true;
  setDocked(true);
  expect(surface).not.toHaveAttribute('inert');
  expect(screen.getByRole('button', { name: 'Recenter view' })).toBeVisible();
  player.fullscreen = false;
  setDocked(false);
  expect(screen.getByRole('application')).toBe(canvas);
  expect(Number(marker.getAttribute('cx'))).toBe(yaw);
  expect(HTMLCanvasElement.prototype.getContext).toHaveBeenCalledTimes(1);
});

it('prepares WebGL before metadata and allocates again only when dimensions change', () => {
  const video = document.createElement('video');
  const onError = vi.fn();
  render(
    <VR180ProjectionSurface
      video={video}
      scope={projectionScopeForMode('vr180-sbs-left')}
      onError={onError}
    />
  );
  expect(HTMLCanvasElement.prototype.getContext).toHaveBeenCalledWith('webgl2', expect.anything());
  expect(upload).not.toHaveBeenCalled();
  Object.defineProperties(video, {
    readyState: { value: 4 },
    videoWidth: { configurable: true, value: 4096 },
    videoHeight: { value: 2048 },
  });
  fireEvent.loadedData(video);
  fireEvent.pause(video);
  expect(upload).toHaveBeenCalledTimes(1);
  expect(update).toHaveBeenCalledTimes(1);
  Object.defineProperty(video, 'videoWidth', { value: 8192 });
  fireEvent.loadedData(video);
  expect(upload).toHaveBeenCalledTimes(2);
  Object.defineProperty(video, 'videoWidth', { value: 20000 });
  fireEvent.loadedData(video);
  expect(upload).toHaveBeenCalledTimes(2);
  expect(isVRTextureLimitError(onError.mock.calls[0][0])).toBe(true);
});

it('paints at loadeddata without waiting for the compositor and coalesces the matching callback', () => {
  const { video, callbacks, frame } = mount();
  const raf = vi.spyOn(window, 'requestAnimationFrame');
  draw.mockClear();
  update.mockClear();
  fireEvent.loadedData(video);
  fireEvent.loadedData(video);
  expect(draw).toHaveBeenCalledOnce();
  expect(raf).not.toHaveBeenCalled();
  frame(video.currentTime);
  expect(draw).toHaveBeenCalledOnce();
  expect(update).toHaveBeenCalledOnce();
  expect(callbacks.size).toBe(1);
  frame(video.currentTime + 1 / 60);
  expect(draw).toHaveBeenCalledTimes(2);
});

it('keeps a distinct first video frame and cancels the loop on pause', () => {
  const { video, callbacks, frame } = mount();
  draw.mockClear();
  fireEvent.loadedData(video);
  frame(1);
  expect(draw).toHaveBeenCalledTimes(2);
  fireEvent.pause(video);
  expect(callbacks.size).toBe(0);
});

it('does not paint the old position while a seek is pending', () => {
  const { video } = mount();
  Object.defineProperty(video, 'seeking', { value: true });
  draw.mockClear();
  fireEvent.loadedData(video);
  expect(draw).not.toHaveBeenCalled();
});

it('retains one render loop across repeated play notifications', () => {
  const { video, callbacks, frame } = mount();
  for (let i = 0; i < 8; i++) fireEvent.play(video);
  expect(callbacks.size).toBe(1);
  frame();
  expect(callbacks.size).toBe(1);
});

it('lightens a struggling high-DPI projection in place and restores it gradually', () => {
  const clock = vi.spyOn(performance, 'now').mockReturnValue(0);
  vi.stubGlobal('devicePixelRatio', 2);
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(1200);
  vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(675);
  const { video, frame, callbacks } = mount(false, 8192, 4096);
  const canvas = screen.getByRole('application') as HTMLCanvasElement;
  let totalVideoFrames = 0;
  let droppedVideoFrames = 0;
  let bufferedEnd = 25;
  Object.defineProperties(video, {
    buffered: { get: () => ({ length: 1, start: () => 0, end: () => bufferedEnd }) },
    getVideoPlaybackQuality: { value: () => ({ totalVideoFrames, droppedVideoFrames }) },
  });
  const tick = (lost: number) => {
    clock.mockReturnValue(performance.now() + 1000);
    totalVideoFrames += 60;
    droppedVideoFrames += lost;
    frame();
  };
  tick(0);
  expect(canvas.width).toBe(2400);
  tick(18);
  expect(canvas.width).toBe(1800);
  tick(40);
  tick(40);
  expect([canvas.width, canvas.height]).toEqual([1200, 675]);
  for (let i = 0; i < 10; i++) tick(0);
  expect(canvas.width).toBe(1800);
  for (let i = 0; i < 10; i++) tick(0);
  expect(canvas.width).toBe(2400);
  bufferedEnd = 0.5;
  tick(40);
  expect(canvas.width).toBe(2400);
  bufferedEnd = 25;
  // Lost frames during the seek must not count against the new picture.
  totalVideoFrames += 60;
  droppedVideoFrames += 40;
  fireEvent.seeked(video);
  tick(0);
  expect(canvas.width).toBe(2400);
  tick(40);
  expect(canvas.width).toBe(1200);
  expect(upload).toHaveBeenCalledTimes(1);
  expect(callbacks.size).toBe(1);
});

it('sizes a stereo projection from one eye and follows in-place resolution changes', () => {
  vi.stubGlobal('devicePixelRatio', 2);
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(1164);
  vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(654);
  const { video, frame, callbacks } = mount(false, 1080, 540);
  const canvas = screen.getByRole('application') as HTMLCanvasElement;
  expect([canvas.width, canvas.height]).toEqual([1164, 654]);
  const move = (width: number, height: number) => {
    Object.defineProperties(video, {
      videoWidth: { value: width },
      videoHeight: { value: height },
    });
    frame();
  };
  move(2972, 1486);
  expect(canvas.width).toBe(1486);
  expect(canvas.height).toBe(Math.round((1486 * 654) / 1164));
  move(8192, 4096);
  expect([canvas.width, canvas.height]).toEqual([2328, 1308]);
  move(1080, 540);
  expect(canvas.width).toBe(1164);
  expect(callbacks.size).toBe(1);
  expect(upload).toHaveBeenCalledTimes(4);
});

it('sheds the extra pixels on the first severely lossy interval even at emergency resolution', () => {
  const clock = vi.spyOn(performance, 'now').mockReturnValue(0);
  vi.stubGlobal('devicePixelRatio', 2);
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(1164);
  vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(654);
  const { video, frame } = mount(false, 1080, 540);
  const canvas = screen.getByRole('application') as HTMLCanvasElement;
  const quality = vi
    .fn()
    .mockReturnValueOnce({ totalVideoFrames: 0, droppedVideoFrames: 0 })
    .mockReturnValue({ totalVideoFrames: 60, droppedVideoFrames: 40 });
  Object.defineProperties(video, {
    buffered: { value: { length: 1, start: () => 0, end: () => 20 } },
    getVideoPlaybackQuality: { value: quality },
  });
  frame();
  clock.mockReturnValue(1000);
  frame();
  expect(canvas.width).toBe(873);
  expect(upload).toHaveBeenCalledOnce();
});

it('uploads only new fallback frames and repaints if frame counters freeze', () => {
  const clock = vi.spyOn(performance, 'now').mockReturnValue(0);
  const { video } = mount();
  fireEvent.pause(video);
  Reflect.deleteProperty(video, 'requestVideoFrameCallback');
  let totalVideoFrames = 1;
  Object.defineProperty(video, 'getVideoPlaybackQuality', {
    value: () => ({ totalVideoFrames, droppedVideoFrames: 0 }),
  });
  const raf = vi.spyOn(window, 'requestAnimationFrame').mockImplementation(() => 1);
  fireEvent.play(video);
  const tick = () => raf.mock.calls.at(-1)![0](performance.now());
  update.mockClear();
  tick();
  tick();
  expect(update).toHaveBeenCalledOnce();
  totalVideoFrames++;
  tick();
  expect(update).toHaveBeenCalledTimes(2);
  clock.mockReturnValue(151);
  tick();
  tick();
  expect(update).toHaveBeenCalledTimes(4);
  totalVideoFrames++;
  tick();
  tick();
  expect(update).toHaveBeenCalledTimes(5);
  fireEvent.pause(video);
});

it('paints the decoded seek frame even when the video remains paused', () => {
  const { video, frame } = mount(true);
  fireEvent.seeked(video);
  draw.mockClear();
  frame();
  expect(draw).toHaveBeenCalledTimes(1);
});

it('pans without canvas focus, preserves Shift and leaves other shortcuts alone', () => {
  mount(true);
  const canvas = screen.getByRole('application');
  const marker = screen
    .getByRole('button', { name: 'Recenter view' })
    .querySelector('circle:last-child')!;
  expect(fireEvent.keyDown(document.body, { key: 'ArrowRight' })).toBe(false);
  const yaw = Number(marker.getAttribute('cx'));
  expect(yaw).toBeGreaterThan(12);
  expect(fireEvent.keyUp(document.body, { key: 'ArrowRight' })).toBe(false);
  expect(Number(marker.getAttribute('cx'))).toBe(yaw);
  expect(fireEvent.keyDown(canvas, { key: 'ArrowUp' })).toBe(false);
  expect(Number(marker.getAttribute('cy'))).toBeLessThan(12);
  expect(fireEvent.keyDown(canvas, { key: 'ArrowDown' })).toBe(false);
  expect(Number(marker.getAttribute('cy'))).toBe(12);
  expect(fireEvent.keyDown(canvas, { key: 'ArrowLeft', altKey: true })).toBe(true);
  expect(fireEvent.keyDown(canvas, { key: 'j' })).toBe(true);
  const input = document.body.appendChild(document.createElement('input'));
  expect(fireEvent.keyDown(input, { key: 'ArrowRight' })).toBe(true);
  input.remove();
  fireEvent.keyDown(document.body, { key: 'r' });
  expect(Number(marker.getAttribute('cx'))).toBe(12);
  expect(fireEvent.keyDown(canvas, { key: 'ArrowRight', shiftKey: true })).toBe(false);
});

it('localizes the view and recenter labels', () => {
  i18n.load('xx', {
    [generateMessageId('VR180 view')]: 'VR180-Ansicht',
    [generateMessageId('Recenter view')]: 'Ansicht zentrieren',
  });
  i18n.activate('xx');
  try {
    mount(true);
    expect(screen.getByRole('application', { name: 'VR180-Ansicht' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Ansicht zentrieren' })).toBeTruthy();
  } finally {
    i18n.activate('en');
  }
});

it('offers a compact key hint on request without starting a tour or changing bindings', () => {
  mount(true);
  const canvas = screen.getByRole('application', { name: 'VR180 view' });
  const help = screen.getByRole('button', { name: 'Keyboard shortcuts' });
  expect(help.getAttribute('aria-expanded')).toBe('false');

  const hint = document.getElementById(canvas.getAttribute('aria-describedby') ?? '');
  expect(hint).toBeTruthy();
  expect(hint!.textContent).toContain('Seek');
  expect(hint!.textContent).toContain('Look around');
  expect(hint!.textContent).toContain('Recenter');
  expect(hint!.getAttribute('data-open')).toBe('false');
  expect(hint!.className).toContain('motion-reduced:transition-none');

  fireEvent.click(help);
  expect(help.getAttribute('aria-expanded')).toBe('true');
  expect(hint!.getAttribute('data-open')).toBe('true');
  fireEvent.keyDown(help, { key: 'Escape' });
  expect(help.getAttribute('aria-expanded')).toBe('false');

  expect(fireEvent.keyDown(canvas, { key: 'ArrowLeft' })).toBe(false);
  expect(fireEvent.keyDown(canvas, { key: 'ArrowLeft', shiftKey: true })).toBe(false);
  expect(fireEvent.keyDown(canvas, { key: 'r' })).toBe(false);
});

it('limits positional controls to the canvas and reuses paused frames across all axes', () => {
  mount(true);
  const canvas = screen.getByRole('application');
  expect(fireEvent.keyDown(document.body, { key: 'd' })).toBe(true);
  expect(fireEvent.keyDown(canvas, { key: 'w', metaKey: true })).toBe(true);
  for (const key of ['d', 'w', 'e', 'x']) {
    expect(fireEvent.keyDown(canvas, { key })).toBe(false);
    expect(fireEvent.keyUp(canvas, { key })).toBe(false);
  }
  expect(uniform).toHaveBeenCalledWith('origin', 0.01, 0.01, 0.01);
  expect(uniform).toHaveBeenCalledWith('angles', 0, 0, Math.PI / 180);
  for (let i = 0; i < 30; i++) fireEvent.keyDown(canvas, { key: 'a' });
  expect(uniform).toHaveBeenLastCalledWith('origin', -0.12, 0.01, 0.01);
  fireEvent.keyDown(canvas, { key: 'r' });
  expect(uniform).toHaveBeenLastCalledWith('origin', 0, 0, 0);
  expect(upload).toHaveBeenCalledTimes(1);
});

it('recovers a delayed compositor frame only while playback is advancing', () => {
  const now = vi.spyOn(performance, 'now').mockReturnValue(10);
  const { video, callbacks, frame } = mount();
  fireEvent.loadedData(video);
  draw.mockClear();
  video.currentTime = 0.25;
  now.mockReturnValue(100);
  fireEvent.timeUpdate(video);
  expect(draw).not.toHaveBeenCalled();
  now.mockReturnValue(300);
  fireEvent.timeUpdate(video);
  expect(draw).toHaveBeenCalledOnce();
  now.mockReturnValue(700);
  fireEvent.timeUpdate(video);
  frame(0.25);
  expect(draw).toHaveBeenCalledOnce();
  expect(callbacks.size).toBe(1);
  Object.defineProperty(video, 'paused', { value: true });
  video.currentTime = 0.5;
  fireEvent.timeUpdate(video);
  expect(draw).toHaveBeenCalledOnce();
  cleanup();
  expect(callbacks.size).toBe(0);
});

it('paints on playing if loadeddata never arrived and no callback has fired', () => {
  const { video, callbacks } = mount();
  draw.mockClear();
  fireEvent.playing(video);
  expect(draw).toHaveBeenCalledOnce();
  expect(callbacks.size).toBe(1);
});

// WebKit listens for frames from the first request on, until none is open. At a new source it can
// stop listening while a request is open, and that one is then never answered.
describe('when WebKit loses a request', () => {
  const define = (video: HTMLVideoElement, name: string) =>
    Object.defineProperty(video, name, { configurable: true, value: true });
  const FRAME_MS = 40;
  const playing = () => {
    const player = mount();
    const { video, callbacks, frame } = player;
    let listens = true;
    let most = 0;
    const ask = video.requestVideoFrameCallback.bind(video);
    Object.defineProperty(video, 'requestVideoFrameCallback', {
      value: (callback: VideoFrameRequestCallback) => {
        if (callbacks.size === 0) listens = true;
        const id = ask(callback);
        most = Math.max(most, callbacks.size);
        return id;
      },
    });
    let answered = 0;
    /** Plays for `ms`: a frame every 40 ms, `late` ms after it was asked for, and time updates. */
    const play = (ms: number, late = 0) => {
      let due = 0;
      for (let at = 0; at < ms; at += FRAME_MS) {
        vi.advanceTimersByTime(FRAME_MS);
        video.currentTime += FRAME_MS / 1_000;
        due += FRAME_MS;
        if (listens && callbacks.size && due > late) {
          due = 0;
          answered += 1;
          frame(video.currentTime);
        }
        if (at % 240 === 0) fireEvent.timeUpdate(video);
      }
    };
    fireEvent.playing(video);
    return {
      ...player,
      play,
      lose: () => (listens = false),
      most: () => most,
      answered: () => answered,
    };
  };
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it('asks again, and draws each frame once', () => {
    const { play, lose, most } = playing();
    play(1_000);
    lose();
    play(1_000);
    draw.mockClear();
    play(2_000);
    expect(draw).toHaveBeenCalledTimes(50);
    expect(most()).toBe(1);
  });

  it('gets its frames once another request that was lost too is given up', () => {
    const { video, callbacks, play, lose, answered } = playing();
    const other = video.requestVideoFrameCallback(() => undefined);
    lose();
    const before = answered();
    play(2_000);
    expect(answered()).toBe(before);
    video.cancelVideoFrameCallback(other);
    play(1_000);
    draw.mockClear();
    play(1_000);
    expect(draw).toHaveBeenCalledTimes(25);
    expect(callbacks.size).toBe(1);
  });

  it.each([0, 80, 200, 400])('asks again for none that is up to %s ms late', (late) => {
    const { video, play, most, answered } = playing();
    const cancel = vi.spyOn(video, 'cancelVideoFrameCallback');
    const ask = vi.spyOn(video, 'requestVideoFrameCallback');
    const before = answered();
    play(8_000, late);
    expect(cancel).not.toHaveBeenCalled();
    expect(ask).toHaveBeenCalledTimes(answered() - before);
    expect(most()).toBe(1);
  });

  it.each([
    ['the page is hidden', () => vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)],
    ['it seeks', (video: HTMLVideoElement) => define(video, 'seeking')],
    ['it is paused', (video: HTMLVideoElement) => define(video, 'paused')],
    ['it is over', (video: HTMLVideoElement) => define(video, 'ended')],
  ])('neither cancels nor asks while %s', (_name, begin) => {
    const { video, lose, play } = playing();
    play(1_000);
    lose();
    begin(video);
    const ask = vi.spyOn(video, 'requestVideoFrameCallback');
    const cancel = vi.spyOn(video, 'cancelVideoFrameCallback');
    play(5_000);
    expect(ask).not.toHaveBeenCalled();
    expect(cancel).not.toHaveBeenCalled();
  });

  it('draws once and keeps one loop when the cancelled one still comes', () => {
    const { video, callbacks, play, lose } = playing();
    lose();
    const [old] = [...callbacks.values()];
    play(480);
    // Cancelled in between, and asked anew.
    play(480);
    expect([...callbacks.values()]).not.toContain(old);
    draw.mockClear();
    old!(1, { mediaTime: video.currentTime + 1 } as VideoFrameCallbackMetadata);
    expect(draw).not.toHaveBeenCalled();
    expect(callbacks.size).toBe(1);
    play(1_000);
    expect(draw).toHaveBeenCalledTimes(25);
    expect(callbacks.size).toBe(1);
  });

  it('gets its frames beside the watchdog of a copied video, whose request was lost too', () => {
    const { video, play, lose } = playing();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play(1_000);
    lose();
    play(4_000);
    draw.mockClear();
    play(4_000);
    expect(draw.mock.calls.length).toBeGreaterThanOrEqual(99);
    expect(draw.mock.calls.length).toBeLessThanOrEqual(101);
    expect(onFailure).not.toHaveBeenCalled();
  });

  it('gets each picture of a film with one a second, with one request open', () => {
    const { video, callbacks, frame, most } = playing();
    const ask = vi.spyOn(video, 'requestVideoFrameCallback');
    for (let second = 1; second <= 20; second += 1) {
      for (let quarter = 0; quarter < 4; quarter += 1) {
        vi.advanceTimersByTime(250);
        video.currentTime += 0.25;
        fireEvent.timeUpdate(video);
        expect(callbacks.size).toBe(1);
      }
      draw.mockClear();
      // The picture of this second, as soon as it is there.
      frame(second + 0.001);
      expect(draw).toHaveBeenCalledOnce();
    }
    expect(most()).toBe(1);
    expect(ask.mock.calls.length).toBeLessThanOrEqual(60);
  });

  it('asks for nothing while the video stands still or is paused', () => {
    const { video, lose, play } = playing();
    lose();
    const ask = vi.spyOn(video, 'requestVideoFrameCallback');
    vi.advanceTimersByTime(60_000);
    expect(ask).not.toHaveBeenCalled();
    Object.defineProperty(video, 'paused', { configurable: true, value: true });
    play(2_000);
    expect(ask).not.toHaveBeenCalled();
  });
});
