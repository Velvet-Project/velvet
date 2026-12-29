import React from 'react';
import { i18n } from '@lingui/core';
import { generateMessageId } from '@lingui/message-utils/generateMessageId';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, afterEach, expect, it, vi } from 'vitest';
import VR180ProjectionSurface from '../VR180ProjectionSurface';
import { isVRTextureLimitError, projectionScopeForMode } from '../../utils/vrProjection';

const draw = vi.hoisted(() => vi.fn());
const glState = vi.hoisted(() => ({ maxTexture: 16384, error: 0 }));
const remote = vi.hoisted(() => ({ pauseControls: vi.fn(), resumeControls: vi.fn() }));
vi.mock('@vidstack/react', () => ({ useMediaRemote: () => remote }));
const uniform = vi.fn();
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
    uniform2f: vi.fn(),
    viewport: vi.fn(),
  };
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(
    gl as unknown as WebGL2RenderingContext
  );
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.clearAllMocks();
  glState.maxTexture = 16384;
  glState.error = 0;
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

function mount(paused = false) {
  const video = document.createElement('video');
  const callbacks = new Map<number, VideoFrameRequestCallback>();
  let next = 0;
  Object.defineProperties(video, {
    readyState: { value: 4 },
    videoWidth: { value: 4096 },
    videoHeight: { value: 2048 },
    paused: { configurable: true, value: paused },
    requestVideoFrameCallback: {
      value: (callback: VideoFrameRequestCallback) => {
        callbacks.set(++next, callback);
        return next;
      },
    },
    cancelVideoFrameCallback: { value: (id: number) => callbacks.delete(id) },
  });
  render(
    <VR180ProjectionSurface
      video={video}
      scope={projectionScopeForMode('vr180-sbs-left')!}
      onError={(error) => {
        throw error;
      }}
    />
  );
  const frame = (mediaTime = 1) => {
    for (const [id, callback] of [...callbacks]) {
      callbacks.delete(id);
      callback(1, {
        presentationTime: 1,
        expectedDisplayTime: 1,
        width: 4096,
        height: 2048,
        mediaTime,
        presentedFrames: 1,
        processingDuration: 0,
      });
    }
  };
  return { video, callbacks, frame };
}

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
