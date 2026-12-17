import React from 'react';
import { i18n } from '@lingui/core';
import { generateMessageId } from '@lingui/message-utils/generateMessageId';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import VR180ProjectionSurface from '../VR180ProjectionSurface';
import { isVRTextureLimitError, projectionScopeForMode } from '../../utils/vrProjection';

const draw = vi.hoisted(() => vi.fn());
const glState = vi.hoisted(() => ({ maxTexture: 16384, error: 0 }));
const remote = vi.hoisted(() => ({ pauseControls: vi.fn(), resumeControls: vi.fn() }));
vi.mock('@vidstack/react', () => ({ useMediaRemote: () => remote }));
vi.mock('three', async (original) => ({
  ...(await original<typeof import('three')>()),
  WebGLRenderer: class {
    setClearColor() {}
    setPixelRatio() {}
    setSize() {}
    dispose() {}
    getContext() {
      return {
        MAX_TEXTURE_SIZE: 3379,
        OUT_OF_MEMORY: 0x0505,
        INVALID_VALUE: 0x0501,
        getParameter: () => glState.maxTexture,
        getError: () => glState.error,
      };
    }
    render() {
      draw();
    }
  },
}));
afterEach(() => {
  cleanup();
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
  const frame = () => {
    for (const [id, callback] of [...callbacks]) {
      callbacks.delete(id);
      callback(1, {
        presentationTime: 1,
        expectedDisplayTime: 1,
        width: 4096,
        height: 2048,
        mediaTime: 1,
        presentedFrames: 1,
        processingDuration: 0,
      });
    }
  };
  return { video, callbacks, frame };
}

it('retains one render loop alongside the texture callback across repeated play notifications', () => {
  const { video, callbacks, frame } = mount();
  for (let i = 0; i < 8; i++) fireEvent.play(video);
  expect(callbacks.size).toBe(2);
  frame();
  expect(callbacks.size).toBe(2);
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
