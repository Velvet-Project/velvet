import React, { useEffect, useId, useRef, useState } from 'react';
import { t } from '@lingui/core/macro';
import { useMediaRemote } from '@vidstack/react';
import * as THREE from 'three';

import {
  VRTextureLimitError,
  clampVRFieldOfView,
  dragWithinScope,
  fitVR180View,
  type ProjectionScope,
  type VRViewAngles,
} from '../utils/vrProjection';

interface VR180ProjectionSurfaceProps {
  video: HTMLVideoElement;
  scope: ProjectionScope;
  onError: (error: Error) => void;
}

const INITIAL_FIELD_OF_VIEW = 72;

const VR180ProjectionSurface: React.FC<VR180ProjectionSurfaceProps> = ({
  video,
  scope,
  onError,
}) => {
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const lookMarkerRef = useRef<SVGCircleElement | null>(null);
  const resetViewRef = useRef<() => void>(() => undefined);
  const remote = useMediaRemote();
  const keyHintId = useId();
  // The key hint opens only on request or while the view has keyboard focus; never as a tour.
  const [keyHintOpen, setKeyHintOpen] = useState(false);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;

    let fallbackAnimationFrame: number | null = null;
    let videoFrameRequest: number | null = null;
    let resizeObserver: ResizeObserver | null = null;
    let renderer: THREE.WebGLRenderer | null = null;
    let texture: THREE.VideoTexture | null = null;
    let geometry: THREE.SphereGeometry | null = null;
    let material: THREE.MeshBasicMaterial | null = null;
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
        renderer = new THREE.WebGLRenderer({
          canvas,
          antialias: false,
          alpha: false,
          powerPreference: 'high-performance',
        });
        renderer.setClearColor(0x000000, 1);
        renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, 2));

        const gl = renderer.getContext();
        const maxTextureSize = Number(gl.getParameter(gl.MAX_TEXTURE_SIZE));
        if (
          Number.isFinite(maxTextureSize) &&
          maxTextureSize > 0 &&
          (video.videoWidth > maxTextureSize || video.videoHeight > maxTextureSize)
        ) {
          throw new VRTextureLimitError(
            `This device supports textures up to ${maxTextureSize}px, below the video's ${video.videoWidth}x${video.videoHeight} frame.`
          );
        }

        const scene = new THREE.Scene();
        const camera = new THREE.PerspectiveCamera(fieldOfView, 16 / 9, 0.1, 100);
        camera.rotation.order = 'YXZ';

        texture = new THREE.VideoTexture(video);
        texture.colorSpace = THREE.SRGBColorSpace;
        texture.minFilter = THREE.LinearFilter;
        texture.magFilter = THREE.LinearFilter;
        texture.wrapS = THREE.ClampToEdgeWrapping;
        texture.wrapT = THREE.ClampToEdgeWrapping;
        texture.repeat.set(scope.repeatX, scope.repeatY);
        texture.offset.set(scope.offsetX, scope.offsetY);

        const fullTurn = scope.phiLength > Math.PI;
        geometry = new THREE.SphereGeometry(
          10,
          fullTurn ? 96 : 64,
          fullTurn ? 64 : 40,
          scope.phiStart,
          scope.phiLength,
          0,
          Math.PI
        );
        geometry.scale(-1, 1, 1);
        material = new THREE.MeshBasicMaterial({ map: texture });
        scene.add(new THREE.Mesh(geometry, material));

        let uploadChecked = false;
        const renderScene = () => {
          if (disposed || !renderer || document.hidden) return;
          try {
            renderer.render(scene, camera);
            // The first frame with video data is the upload that fails when
            // the texture is too large for the device.
            if (!uploadChecked && video.readyState >= 2 && typeof gl.getError === 'function') {
              uploadChecked = true;
              const code = gl.getError();
              if (code === gl.OUT_OF_MEMORY || code === gl.INVALID_VALUE) {
                reportError(
                  new VRTextureLimitError('The VR viewer could not upload the video frame.')
                );
              }
            }
          } catch (error) {
            reportError(error);
          }
        };

        const updateCamera = () => {
          if (!scope.wrapsYaw) view = fitVR180View(view, fieldOfView, camera.aspect);
          camera.rotation.y = THREE.MathUtils.degToRad(view.yaw);
          camera.rotation.x = THREE.MathUtils.degToRad(view.pitch);
          camera.fov = fieldOfView;
          camera.updateProjectionMatrix();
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
          renderScene();
        };

        resetViewRef.current = () => {
          view = { yaw: 0, pitch: 0 };
          fieldOfView = INITIAL_FIELD_OF_VIEW;
          updateCamera();
        };

        const resize = () => {
          if (!renderer) return;
          const parent = canvas.parentElement;
          const width = Math.max(1, parent?.clientWidth || canvas.clientWidth || 1);
          const height = Math.max(1, parent?.clientHeight || canvas.clientHeight || 1);
          renderer.setSize(width, height, false);
          camera.aspect = width / height;
          updateCamera();
        };

        const cancelVideoRender = () => {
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
            document.hidden ||
            (!once && (video.paused || video.ended)) ||
            videoFrameRequest !== null ||
            fallbackAnimationFrame !== null
          )
            return;

          if ('requestVideoFrameCallback' in video) {
            videoFrameRequest = video.requestVideoFrameCallback(() => {
              videoFrameRequest = null;
              renderScene();
              scheduleVideoRender();
            });
            return;
          }

          fallbackAnimationFrame = window.requestAnimationFrame(() => {
            fallbackAnimationFrame = null;
            renderScene();
            scheduleVideoRender();
          });
        };

        const distanceBetweenPointers = () => {
          const [first, second] = Array.from(pointers.values());
          return first && second ? Math.hypot(second.x - first.x, second.y - first.y) : 0;
        };

        const handlePointerDown = (event: PointerEvent) => {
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
        video.addEventListener('play', handleVideoPlay);
        video.addEventListener('pause', handleVideoPause);
        video.addEventListener('seeked', handleVideoSeeked);
        document.addEventListener('visibilitychange', handleVisibilityChange);

        resize();
        if (typeof ResizeObserver !== 'undefined') {
          resizeObserver = new ResizeObserver(resize);
          if (canvas.parentElement) resizeObserver.observe(canvas.parentElement);
        } else {
          window.addEventListener('resize', resize);
        }
        updateCamera();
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
          video.removeEventListener('play', handleVideoPlay);
          video.removeEventListener('pause', handleVideoPause);
          video.removeEventListener('seeked', handleVideoSeeked);
          document.removeEventListener('visibilitychange', handleVisibilityChange);
          cancelVideoRender();
          window.removeEventListener('resize', resize);
        };
      } catch (error) {
        reportError(error);
        return undefined;
      }
    };

    let cleanupInteractions: (() => void) | undefined;
    const handleMetadata = () => {
      cleanupInteractions = initialize();
    };

    if (video.readyState >= 1 && video.videoWidth > 0 && video.videoHeight > 0) {
      handleMetadata();
    } else {
      video.addEventListener('loadedmetadata', handleMetadata, { once: true });
    }

    return () => {
      disposed = true;
      video.removeEventListener('loadedmetadata', handleMetadata);
      cleanupInteractions?.();
      resizeObserver?.disconnect();
      if (fallbackAnimationFrame !== null) window.cancelAnimationFrame(fallbackAnimationFrame);
      if (videoFrameRequest !== null && 'cancelVideoFrameCallback' in video) {
        video.cancelVideoFrameCallback(videoFrameRequest);
      }
      resetViewRef.current = () => undefined;
      geometry?.dispose();
      material?.dispose();
      texture?.dispose();
      renderer?.dispose();
    };
  }, [onError, remote, scope, video]);

  return (
    <div className="absolute inset-0 z-[1] bg-black" data-testid="vr180-projection-surface">
      <canvas
        ref={canvasRef}
        className="peer h-full w-full cursor-grab touch-none outline-none data-[dragging=true]:cursor-grabbing focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-white/70"
        tabIndex={0}
        role="application"
        aria-label={scope.wrapsYaw ? t`VR view` : t`VR180 view`}
        aria-describedby={keyHintId}
      />
      <div
        id={keyHintId}
        data-open={keyHintOpen ? 'true' : 'false'}
        className="pointer-events-none absolute end-3 top-16 z-[2] max-w-[calc(100%-1.5rem)] rounded-md border border-noir-700 bg-noir-950/85 px-3 py-2 text-xs text-pearl-200 opacity-0 transition-opacity duration-150 motion-reduced:transition-none peer-focus-visible:opacity-100 data-[open=true]:opacity-100"
      >
        <p className="sr-only">{t`Drag to look around.`}</p>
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
  );
};

export default VR180ProjectionSurface;
