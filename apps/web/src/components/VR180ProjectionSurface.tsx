import React, { useEffect, useId, useRef, useState } from 'react';
import { t } from '@lingui/core/macro';
import { useMediaRemote, useMediaState } from '@vidstack/react';
import { createVRRenderer } from '../utils/vrRenderer';
import { createVRFrameBudget, videoFrameQuality } from '../utils/vrFrameBudget';

import {
  fitVRPosition,
  clampVRFieldOfView,
  dragWithinScope,
  fitVR180View,
  type ProjectionScope,
  type VRViewAngles,
} from '../utils/vrProjection';

interface VR180ProjectionSurfaceProps {
  video: HTMLVideoElement;
  scope: ProjectionScope;
  docked?: boolean;
  onError: (error: Error) => void;
}

/** A video frame that has not come for this long, while the video plays, does not come any more. */
const LOST_FRAME_REQUEST_MS = 500;
const INITIAL_FIELD_OF_VIEW = 72;

const VR180ProjectionSurface: React.FC<VR180ProjectionSurfaceProps> = ({
  video,
  scope,
  docked = false,
  onError,
}) => {
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const lookMarkerRef = useRef<SVGCircleElement | null>(null);
  const resetViewRef = useRef<() => void>(() => undefined);
  const remote = useMediaRemote();
  const fullscreen = useMediaState('fullscreen');
  // Leave gestures to the floating window and playback controls. Keep the
  // canvas mounted so resizing never resets the camera or the frame loop.
  const passive = docked && !fullscreen;
  const keyHintId = useId();
  // Keep the shortcut list out of the way when using the keyboard to look around.
  const [keyHintOpen, setKeyHintOpen] = useState(false);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;

    let fallbackAnimationFrame: number | null = null;
    let videoFrameRequest: number | null = null;
    let resizeObserver: ResizeObserver | null = null;
    let renderer: ReturnType<typeof createVRRenderer> | null = null;
    let aspect = 1;
    const offset = { x: 0, y: 0, z: 0, roll: 0 };
    let disposed = false;
    let hasReportedError = false;
    const pointers = new Map<
      number,
      { x: number; y: number; startX: number; startY: number; downAt: number }
    >();
    let activePointerId: number | null = null;
    let pinchStartDistance = 0;
    let pinchStartFieldOfView = INITIAL_FIELD_OF_VIEW;
    let lastTapAt = 0;
    let view: VRViewAngles = { yaw: 0, pitch: 0 };
    let fieldOfView = INITIAL_FIELD_OF_VIEW;

    const reportError = (reason: unknown) => {
      if (hasReportedError || disposed) return;
      hasReportedError = true;
      const error = reason instanceof Error ? reason : new Error(String(reason));
      onError(error);
    };

    const initialize = () => {
      if (disposed || renderer) return;

      try {
        renderer = createVRRenderer(canvas, video, scope);
        const budget = createVRFrameBudget(video);
        let renderScale = 1;
        let width = 1;
        let height = 1;
        let lastUpload = -Infinity;
        const renderScene = (newFrame = true) => {
          if (disposed || hasReportedError || !renderer || document.hidden) return;
          try {
            if (newFrame && !video.paused && !video.seeking && !video.ended) {
              const scale = budget.sample(performance.now());
              if (renderScale !== scale) {
                renderScale = scale;
                renderer.resize(width, height, scale);
              }
            }
            renderer.draw(newFrame);
            if (newFrame) lastUpload = performance.now();
          } catch (error) {
            reportError(error);
          }
        };

        const updateCamera = () => {
          if (!scope.wrapsYaw) view = fitVR180View(view, fieldOfView, aspect, offset.roll);
          const pose = { ...view, ...offset };
          if (!scope.wrapsYaw) pose.z = fitVRPosition(pose, fieldOfView, aspect);
          renderer?.setView(pose, fieldOfView, aspect);
          const marker = lookMarkerRef.current;
          if (marker) {
            const yawSpan = Math.max(scope.yawMax - scope.yawMin, 1);
            const pitchSpan = Math.max(scope.pitchMax - scope.pitchMin, 1);
            const yawCenter = (scope.yawMin + scope.yawMax) / 2;
            const pitchCenter = (scope.pitchMin + scope.pitchMax) / 2;
            const lookX = Math.max(-1, Math.min(1, -(view.yaw - yawCenter) / (yawSpan / 2)));
            const lookY = Math.max(-1, Math.min(1, (view.pitch - pitchCenter) / (pitchSpan / 2)));
            const reach = 7;
            marker.setAttribute('cx', (12 + lookX * reach).toFixed(2));
            marker.setAttribute('cy', (12 - lookY * reach).toFixed(2));
          }
          renderScene(false);
        };

        resetViewRef.current = () => {
          view = { yaw: 0, pitch: 0 };
          offset.x = offset.y = offset.z = offset.roll = 0;
          fieldOfView = INITIAL_FIELD_OF_VIEW;
          updateCamera();
        };

        const resize = () => {
          if (!renderer) return;
          const parent = canvas.parentElement;
          width = Math.max(1, parent?.clientWidth || canvas.clientWidth || 1);
          height = Math.max(1, parent?.clientHeight || canvas.clientHeight || 1);
          if (!renderer.resize(width, height, renderScale) && aspect === width / height) return;
          aspect = width / height;
          updateCamera();
        };

        // A video-frame callback can arrive much later than loadeddata. Paint
        // the drawable frame immediately and skip only a matching first callback.
        let openingTime: number | undefined;
        let askedAt = 0;
        let fallbackFrame: number | undefined;
        let countersStalled = false;
        const cancelVideoRender = () => {
          budget.reset();
          fallbackFrame = undefined;
          countersStalled = false;
          openingTime = undefined;
          if (videoFrameRequest !== null && 'cancelVideoFrameCallback' in video) {
            video.cancelVideoFrameCallback(videoFrameRequest);
            videoFrameRequest = null;
          }
          if (fallbackAnimationFrame !== null) {
            window.cancelAnimationFrame(fallbackAnimationFrame);
            fallbackAnimationFrame = null;
          }
        };

        const scheduleVideoRender = (once = false) => {
          if (
            disposed ||
            hasReportedError ||
            document.hidden ||
            (!once && (video.paused || video.ended)) ||
            videoFrameRequest !== null ||
            fallbackAnimationFrame !== null
          )
            return;

          if (typeof video.requestVideoFrameCallback === 'function') {
            askedAt = performance.now();
            const request = video.requestVideoFrameCallback((_, frame) => {
              // One that was cancelled may still come. Another is open then, or none is wanted.
              if (request !== videoFrameRequest) return;
              videoFrameRequest = null;
              // currentTime and mediaTime may have different precision. Never
              // discard a new frame just because it arrived in the same tick.
              if (openingTime === undefined || frame.mediaTime !== openingTime) renderScene();
              openingTime = undefined;
              scheduleVideoRender();
            });
            videoFrameRequest = request;
            return;
          }

          fallbackAnimationFrame = window.requestAnimationFrame(() => {
            fallbackAnimationFrame = null;
            openingTime = undefined;
            // A display tick is not necessarily a new video frame. Avoid
            // uploading the same texture at 120 Hz for a 30/60 fps stream.
            // Fall back to regular paints if counters are absent or stall.
            const quality = videoFrameQuality(video);
            const presented = quality && quality.totalVideoFrames - quality.droppedVideoFrames;
            if (presented !== fallbackFrame) countersStalled = false;
            else if (performance.now() - lastUpload >= 150) countersStalled = true;
            if (once || !presented || presented !== fallbackFrame || countersStalled) renderScene();
            fallbackFrame = presented;
            scheduleVideoRender();
          });
        };

        const distanceBetweenPointers = () => {
          const [first, second] = Array.from(pointers.values());
          return first && second ? Math.hypot(second.x - first.x, second.y - first.y) : 0;
        };

        const handlePointerDown = (event: PointerEvent) => {
          canvas.focus({ preventScroll: true });
          setKeyHintOpen(false);
          pointers.set(event.pointerId, {
            x: event.clientX,
            y: event.clientY,
            startX: event.clientX,
            startY: event.clientY,
            downAt: performance.now(),
          });
          if (pointers.size === 1) {
            activePointerId = event.pointerId;
            remote.pauseControls(event);
          } else if (pointers.size === 2) {
            pinchStartDistance = distanceBetweenPointers();
            pinchStartFieldOfView = fieldOfView;
          }
          canvas.setPointerCapture?.(event.pointerId);
          canvas.dataset.dragging = 'true';
        };

        const handlePointerMove = (event: PointerEvent) => {
          const pointer = pointers.get(event.pointerId);
          if (!pointer) return;
          const deltaX = event.clientX - pointer.x;
          const deltaY = event.clientY - pointer.y;
          pointer.x = event.clientX;
          pointer.y = event.clientY;

          if (pointers.size >= 2) {
            const distance = distanceBetweenPointers();
            if (pinchStartDistance > 0 && distance > 0) {
              fieldOfView = clampVRFieldOfView(
                pinchStartFieldOfView * (pinchStartDistance / distance)
              );
              updateCamera();
            }
            return;
          }
          if (event.pointerId !== activePointerId) return;
          view = dragWithinScope(view, deltaX, deltaY, scope);
          updateCamera();
        };

        const finishPointerDrag = (event: PointerEvent) => {
          const pointer = pointers.get(event.pointerId);
          if (!pointer) return;
          const isTap =
            event.type === 'pointerup' &&
            event.pointerType === 'touch' &&
            performance.now() - pointer.downAt < 300 &&
            Math.hypot(event.clientX - pointer.startX, event.clientY - pointer.startY) < 12;
          pointers.delete(event.pointerId);
          if (canvas.hasPointerCapture?.(event.pointerId)) {
            canvas.releasePointerCapture(event.pointerId);
          }
          if (isTap) {
            const now = performance.now();
            if (now - lastTapAt < 350) {
              resetViewRef.current();
              lastTapAt = 0;
            } else {
              lastTapAt = now;
            }
          }
          if (pointers.size === 0) {
            activePointerId = null;
            delete canvas.dataset.dragging;
            remote.resumeControls(event);
          } else {
            activePointerId = pointers.keys().next().value ?? null;
          }
        };

        const handleWheel = (event: WheelEvent) => {
          event.preventDefault();
          fieldOfView = clampVRFieldOfView(fieldOfView + event.deltaY * 0.03);
          updateCamera();
        };

        // Intercept before Vidstack's document shortcuts only while this view owns navigation.
        // Only the focused canvas owns letter shortcuts. Movement is in sphere radii.
        const movement = new Map<string, [keyof typeof offset, number]>([
          ['a', ['x', -0.01]],
          ['d', ['x', 0.01]],
          ['w', ['z', 0.01]],
          ['s', ['z', -0.01]],
          ['q', ['y', -0.01]],
          ['e', ['y', 0.01]],
          ['z', ['roll', -1]],
          ['x', ['roll', 1]],
        ]);
        const handleKey = (event: KeyboardEvent) => {
          if (
            event.defaultPrevented ||
            event.altKey ||
            event.ctrlKey ||
            event.metaKey ||
            event.isComposing
          )
            return;
          const target = event.target;
          if (target !== document.body && target !== document && target !== canvas) {
            if (
              !(target instanceof Element) ||
              !canvas.closest('[data-media-player]')?.contains(target)
            )
              return;
            if (
              target.closest(
                'input, textarea, select, [contenteditable], [role="slider"], [role="menu"], [role="listbox"], [role="dialog"], [role="radiogroup"]'
              )
            )
              return;
          }
          if (canvas.closest('[inert], [hidden], [aria-hidden="true"]')) return;
          const step = target === canvas ? movement.get(event.key.toLowerCase()) : undefined;
          if (step) {
            event.preventDefault();
            event.stopPropagation();
            if (event.type === 'keyup') return;
            const [axis, delta] = step;
            const limit = axis === 'roll' ? 12 : 0.12;
            offset[axis] = Math.max(-limit, Math.min(limit, offset[axis] + delta));
            updateCamera();
            return;
          }
          const keyDeltas: Partial<Record<string, [number, number]>> = {
            ArrowLeft: [20, 0],
            ArrowRight: [-20, 0],
            ArrowUp: [0, 20],
            ArrowDown: [0, -20],
          };
          const delta = keyDeltas[event.key];
          if (delta) {
            event.preventDefault();
            event.stopPropagation();
            // Vidstack commits seeks and volume changes on keyup.
            if (event.type === 'keyup') return;
            view = dragWithinScope(view, delta[0], delta[1], scope);
            updateCamera();
          } else if (event.type === 'keydown' && event.key.toLowerCase() === 'r') {
            event.preventDefault();
            event.stopPropagation();
            resetViewRef.current();
          }
        };

        const handleContextLost = (event: Event) => {
          event.preventDefault();
          reportError(new Error('The browser lost the WebGL context used by VR view.'));
        };

        const handleLoadedData = () => {
          if (video.paused || video.ended) {
            renderScene();
            return;
          }
          if (
            !document.hidden &&
            !video.seeking &&
            video.readyState >= 2 &&
            video.videoWidth &&
            video.videoHeight &&
            openingTime !== video.currentTime
          ) {
            openingTime = video.currentTime;
            renderScene();
          }
          scheduleVideoRender();
        };
        // Some compositors delay video-frame callbacks even as the media
        // clock advances. Use existing playback events to recover without
        // polling or adding a second render loop.
        const recoverVideoFrame = () => {
          const now = performance.now();
          if (!video.paused && !video.ended && now - lastUpload >= 150) {
            // WebKit can lose a request for good, as at a new source. It listens for frames again
            // when it is asked while no request is open.
            if (
              videoFrameRequest !== null &&
              !document.hidden &&
              !video.seeking &&
              openingTime !== video.currentTime &&
              now - askedAt >= LOST_FRAME_REQUEST_MS
            )
              cancelVideoRender();
            handleLoadedData();
          }
        };
        const handleVideoPlay = () => scheduleVideoRender();
        const handleVideoPause = () => {
          cancelVideoRender();
          renderScene();
        };
        const handleVideoSeeked = () => {
          cancelVideoRender();
          renderScene();
          // A paused seek can decode its new frame after seeked. Paint that
          // frame too, without starting a continuous loop while paused.
          scheduleVideoRender(true);
        };
        const handleVisibilityChange = () => {
          cancelVideoRender();
          if (!document.hidden) {
            renderScene();
            scheduleVideoRender();
          }
        };

        canvas.addEventListener('pointerdown', handlePointerDown);
        canvas.addEventListener('pointermove', handlePointerMove);
        canvas.addEventListener('pointerup', finishPointerDrag);
        canvas.addEventListener('pointercancel', finishPointerDrag);
        canvas.addEventListener('wheel', handleWheel, { passive: false });
        window.addEventListener('keydown', handleKey, true);
        window.addEventListener('keyup', handleKey, true);
        canvas.addEventListener('dblclick', resetViewRef.current);
        canvas.addEventListener('webglcontextlost', handleContextLost);
        video.addEventListener('loadeddata', handleLoadedData);
        video.addEventListener('playing', recoverVideoFrame);
        video.addEventListener('timeupdate', recoverVideoFrame);
        video.addEventListener('play', handleVideoPlay);
        video.addEventListener('pause', handleVideoPause);
        video.addEventListener('seeked', handleVideoSeeked);
        video.addEventListener('emptied', budget.reset);
        document.addEventListener('visibilitychange', handleVisibilityChange);

        resize();
        if (typeof ResizeObserver !== 'undefined') {
          resizeObserver = new ResizeObserver(resize);
          if (canvas.parentElement) resizeObserver.observe(canvas.parentElement);
        } else {
          window.addEventListener('resize', resize);
        }
        scheduleVideoRender();

        return () => {
          canvas.removeEventListener('pointerdown', handlePointerDown);
          canvas.removeEventListener('pointermove', handlePointerMove);
          canvas.removeEventListener('pointerup', finishPointerDrag);
          canvas.removeEventListener('pointercancel', finishPointerDrag);
          canvas.removeEventListener('wheel', handleWheel);
          window.removeEventListener('keydown', handleKey, true);
          window.removeEventListener('keyup', handleKey, true);
          canvas.removeEventListener('dblclick', resetViewRef.current);
          canvas.removeEventListener('webglcontextlost', handleContextLost);
          video.removeEventListener('loadeddata', handleLoadedData);
          video.removeEventListener('playing', recoverVideoFrame);
          video.removeEventListener('timeupdate', recoverVideoFrame);
          video.removeEventListener('play', handleVideoPlay);
          video.removeEventListener('pause', handleVideoPause);
          video.removeEventListener('seeked', handleVideoSeeked);
          video.removeEventListener('emptied', budget.reset);
          document.removeEventListener('visibilitychange', handleVisibilityChange);
          cancelVideoRender();
          window.removeEventListener('resize', resize);
        };
      } catch (error) {
        reportError(error);
        return undefined;
      }
    };

    // Compile the projection while the manifest and first frame are in flight.
    // The renderer allocates video storage only once dimensions are known.
    const cleanupInteractions = initialize();

    return () => {
      disposed = true;
      cleanupInteractions?.();
      resizeObserver?.disconnect();
      if (fallbackAnimationFrame !== null) window.cancelAnimationFrame(fallbackAnimationFrame);
      if (videoFrameRequest !== null && 'cancelVideoFrameCallback' in video) {
        video.cancelVideoFrameCallback(videoFrameRequest);
      }
      resetViewRef.current = () => undefined;
      renderer?.dispose();
    };
  }, [onError, remote, scope, video]);

  return (
    <div
      className="absolute inset-0 z-[1] bg-black"
      data-testid="vr180-projection-surface"
      inert={passive}
    >
      <canvas
        ref={canvasRef}
        data-mini-player-ignore-drag=""
        className="peer h-full w-full cursor-grab touch-none outline-none data-[dragging=true]:cursor-grabbing focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-white/70"
        tabIndex={0}
        role="application"
        aria-label={scope.wrapsYaw ? t`VR view` : t`VR180 view`}
        aria-describedby={keyHintId}
      />
      <div hidden={passive}>
        <div
          id={keyHintId}
          data-open={keyHintOpen ? 'true' : 'false'}
          className="pointer-events-none absolute end-3 top-16 z-[2] max-w-[calc(100%-1.5rem)] rounded-md border border-noir-700 bg-noir-950/85 px-3 py-2 text-xs text-pearl-200 opacity-0 transition-opacity duration-150 motion-reduced:transition-none data-[open=true]:opacity-100"
        >
          <p className="sr-only">{t`Drag to look around.`}</p>
          <p className="mb-1">{t`Focus the video to move the view.`}</p>
          <ul className="grid grid-cols-[auto_1fr] items-center gap-x-3 gap-y-1">
            <li className="contents">
              <kbd className="font-mono text-pearl-50">J / L</kbd>
              <span>{t`Seek`}</span>
            </li>
            <li className="contents">
              <kbd className="font-mono text-pearl-50">← ↑ ↓ →</kbd>
              <span>{t`Look around`}</span>
            </li>
            <li className="contents">
              <kbd>A / D</kbd>
              <span>{t`Lean left / right`}</span>
            </li>
            <li className="contents">
              <kbd>W / S</kbd>
              <span>{t`Move closer / farther`}</span>
            </li>
            <li className="contents">
              <kbd>Q / E</kbd>
              <span>{t`Move down / up`}</span>
            </li>
            <li className="contents">
              <kbd>Z / X</kbd>
              <span>{t`Tilt`}</span>
            </li>
            <li className="contents">
              <kbd className="font-mono text-pearl-50">R</kbd>
              <span>{t`Recenter`}</span>
            </li>
          </ul>
        </div>
        <button
          type="button"
          aria-label={t`Keyboard shortcuts`}
          title={t`Keyboard shortcuts`}
          aria-expanded={keyHintOpen}
          aria-controls={keyHintId}
          onClick={() => setKeyHintOpen((open) => !open)}
          onKeyDown={(event) => {
            if (event.key === 'Escape' && keyHintOpen) {
              event.stopPropagation();
              setKeyHintOpen(false);
            }
          }}
          className="absolute end-16 top-3 z-[2] flex h-11 w-11 items-center justify-center rounded-md border border-white/20 bg-black/65 font-mono text-sm text-pearl-50 transition-colors duration-150 hover:bg-black/80 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-white/70 motion-reduced:transition-none"
        >
          <span aria-hidden="true">?</span>
        </button>
        <button
          type="button"
          aria-label={t`Recenter view`}
          title={t`Recenter view`}
          onClick={() => resetViewRef.current()}
          className="absolute end-3 top-3 z-[2] flex h-11 w-11 items-center justify-center rounded-md border border-white/20 bg-black/65 text-white transition-colors duration-150 hover:bg-black/80 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-white/70"
        >
          <svg viewBox="0 0 24 24" className="h-6 w-6" aria-hidden="true">
            <circle cx="12" cy="12" r="8.25" fill="none" stroke="currentColor" strokeWidth="1.5" />
            <path
              d="M12 2.75v2.1M12 19.15v2.1M2.75 12h2.1M19.15 12h2.1"
              fill="none"
              stroke="currentColor"
              strokeWidth="1.5"
              strokeLinecap="round"
            />
            <circle cx="12" cy="12" r="1" fill="currentColor" opacity="0.45" />
            <circle ref={lookMarkerRef} cx="12" cy="12" r="2.15" fill="currentColor" />
          </svg>
        </button>
      </div>
    </div>
  );
};

export default VR180ProjectionSurface;
