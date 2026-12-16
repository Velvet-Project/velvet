import React from 'react';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import VidstackVideoPlayer from '../VidstackVideoPlayer';

// Vidstack's slider previews request a placement frame when they connect or resize. Unpatched,
// a frame that runs after the slider is destroyed reads its cleared props and throws;
// patches/@vidstack+react+1.15.7.patch drops such a frame, and the last test below proves it.
// Each test still lets the frames the player requests run while it is mounted, so teardown
// never races jsdom's frame timer.
const requestFrame = window.requestAnimationFrame.bind(window);
const cancelFrame = window.cancelAnimationFrame.bind(window);
const pendingFrames = new Set<number>();
let runningFrame: FrameRequestCallback | null = null;
const nextFrame = () => new Promise<void>((resolve) => requestFrame(() => resolve()));

beforeEach(() => {
  pendingFrames.clear();
  vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) => {
    const id = requestFrame((time) => {
      pendingFrames.delete(id);
      runningFrame = callback;
      try {
        callback(time);
      } finally {
        runningFrame = null;
      }
    });
    // A callback that requests itself again is a frame loop (Vidstack keeps one for its jobs);
    // it never finishes, so it is not work to wait for.
    if (callback !== runningFrame) pendingFrames.add(id);
    return id;
  });
  vi.stubGlobal('cancelAnimationFrame', (id: number) => {
    pendingFrames.delete(id);
    cancelFrame(id);
  });
});

afterEach(async () => {
  try {
    for (let frames = 0; pendingFrames.size > 0; frames += 1) {
      if (frames === 10) throw new Error('The player kept requesting animation frames.');
      await act(nextFrame);
    }
    await act(async () => cleanup());
  } finally {
    cleanup();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  }
});

const stubPlayerEnvironment = () => {
  vi.stubGlobal('PointerEvent', MouseEvent);
  vi.stubGlobal(
    'VTTCue',
    class {
      constructor(
        public startTime: number,
        public endTime: number,
        public text: string
      ) {}
    }
  );
  vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => undefined);
  vi.stubGlobal('matchMedia', (media: string) => ({
    media,
    matches: false,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
  }));
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    }
  );
  vi.stubGlobal(
    'IntersectionObserver',
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    }
  );
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue();
  vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => undefined);
};

it('omits both skips on vertical videos and restores them for landscape', async () => {
  stubPlayerEnvironment();
  const player = (width: number) => (
    <VidstackVideoPlayer
      src="/fixture.mp4"
      duration={100}
      autoPlay={false}
      load="eager"
      renditionSize={{ width, height: 1280 }}
    />
  );
  const view = render(player(720));
  await screen.findByRole('button', { name: 'Play' });
  expect(screen.queryByRole('button', { name: 'Forward 10 seconds' })).toBeNull();
  expect(screen.queryByRole('button', { name: 'Back 10 seconds' })).toBeNull();
  view.rerender(player(1920));
  expect(await screen.findByRole('button', { name: 'Forward 10 seconds' })).toBeVisible();
  expect(await screen.findByRole('button', { name: 'Back 10 seconds' })).toBeVisible();
});

it('seeks the same media timeline from visible backward and forward buttons', async () => {
  stubPlayerEnvironment();
  const { container } = render(
    <VidstackVideoPlayer src="/fixture.mp4" duration={100} autoPlay={false} load="eager" />
  );
  const video = await waitFor(() => {
    const found = container.querySelector('video');
    expect(found).not.toBeNull();
    return found!;
  });
  Object.defineProperties(video, {
    duration: { configurable: true, value: 100 },
    readyState: { configurable: true, value: 4 },
    currentTime: { configurable: true, writable: true, value: 20 },
    seekable: { configurable: true, value: { length: 1, start: () => 0, end: () => 100 } },
  });
  await waitFor(() => expect(video.getAttribute('src')).toContain('/fixture.mp4'));
  await act(async () => {
    fireEvent.loadStart(video);
    fireEvent.loadedMetadata(video);
    fireEvent.canPlay(video);
    fireEvent.timeUpdate(video);
  });
  const forward = await screen.findByRole('button', { name: 'Forward 10 seconds' });
  fireEvent.pointerUp(forward, { button: 0 });
  await waitFor(() => expect(video.currentTime).toBe(30));
  fireEvent.timeUpdate(video);
  fireEvent.seeked(video);
  fireEvent.pointerUp(screen.getByRole('button', { name: 'Back 10 seconds' }), { button: 0 });
  await waitFor(() => expect(video.currentTime).toBe(20));
  fireEvent.timeUpdate(video);
  fireEvent.seeked(video);
  fireEvent.keyDown(document, { key: 'ArrowRight', code: 'ArrowRight' });
  fireEvent.keyUp(document, { key: 'ArrowRight', code: 'ArrowRight' });
  await waitFor(() => expect(video.currentTime).toBe(30));
});

it('drops a slider placement frame that is still pending when the player unmounts', async () => {
  stubPlayerEnvironment();
  // A resize asks every slider preview to place itself again on the next frame. Only the sliders'
  // observers are resized: the captions renderer (media-captions) answers a resize with a 50 ms
  // timer that its destroy() does not clear, which then ran after the file's jsdom was torn down
  // ("HTMLElement is not defined" after every test had passed).
  const resizes: Array<() => void> = [];
  vi.stubGlobal(
    'ResizeObserver',
    class {
      constructor(callback: ResizeObserverCallback) {
        this.resize = () => callback([], this as unknown as ResizeObserver);
      }
      resize: () => void;
      observe(target: Element) {
        if (target.closest('.vds-slider')) resizes.push(this.resize);
      }
      unobserve() {}
      disconnect() {}
    }
  );
  // Frames run only when the test runs them, so the placement frames are still pending when the
  // player unmounts.
  const queued = new Map<number, FrameRequestCallback>();
  let nextId = 1;
  vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) => {
    queued.set(nextId, callback);
    return nextId++;
  });
  vi.stubGlobal('cancelAnimationFrame', (id: number) => {
    queued.delete(id);
  });
  const runFrame = () => {
    const callbacks = [...queued.values()];
    queued.clear();
    for (const callback of callbacks) callback(performance.now());
  };
  try {
    const { container, unmount } = render(
      <VidstackVideoPlayer src="/fixture.mp4" duration={100} autoPlay={false} load="eager" />
    );
    for (let frames = 0; !container.querySelector('.vds-slider-preview'); frames += 1) {
      if (frames === 20) throw new Error('The slider previews never connected.');
      await act(async () => runFrame());
    }
    await act(async () => runFrame());
    act(() => resizes.forEach((resize) => resize()));
    unmount();
    // Vidstack destroys an unmounted component on the next task, before the next frame.
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(() => runFrame()).not.toThrow();
  } finally {
    // Hand anything still queued, such as Vidstack's job loop, back to the real frame timer.
    for (const callback of queued.values()) requestFrame(callback);
  }
});
