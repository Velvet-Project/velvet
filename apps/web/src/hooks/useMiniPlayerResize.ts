import { useCallback, type PointerEvent as ReactPointerEvent, type RefObject } from 'react';
import type { DockSize } from '../app/context/PersistentMiniPlayerProvider';

export type MiniPlayerResizeCorner = 'top-left' | 'top-right' | 'bottom-left' | 'bottom-right';

interface UseMiniPlayerResizeArgs {
  portraitRatio?: number;
  sceneId?: string;
  playerRef: RefObject<HTMLElement | null>;
  setDockSize: (sceneId: string, size: DockSize) => void;
}

const MIN_WIDTH = 240;
const MAX_WIDTH = 680;
const VIEWPORT_MARGIN = 8;
// Below the header (its bottom edge is 72px from lg), where a top dock sits.
const TOP_SAFE_MARGIN = 88;

const clamp = (value: number, min: number, max: number) =>
  Math.min(Math.max(value, min), Math.max(min, max));

const getPointerCoordinate = (value: number | undefined) =>
  typeof value === 'number' && Number.isFinite(value) ? value : 0;

export const useMiniPlayerResize = ({
  portraitRatio,
  sceneId,
  playerRef,
  setDockSize,
}: UseMiniPlayerResizeArgs) =>
  useCallback(
    (corner: MiniPlayerResizeCorner, event: ReactPointerEvent<HTMLButtonElement>) => {
      if (!sceneId) return;

      const player = playerRef.current;
      if (!player) return;

      const aspectRatio = portraitRatio ?? 16 / 9;
      const rect = player.getBoundingClientRect();
      const startX = getPointerCoordinate(event.clientX);
      const startY = getPointerCoordinate(event.clientY);
      const startWidth = rect.width;
      const chromeHeight = Math.max(0, rect.height - startWidth / aspectRatio);
      const startRight = rect.right;
      const startBottom = rect.bottom;
      const resizesFromLeft = corner.endsWith('left');
      const resizesFromTop = corner.startsWith('top');
      const maxWidthFromHorizontalSpace = resizesFromLeft
        ? startRight - VIEWPORT_MARGIN
        : window.innerWidth - rect.left - VIEWPORT_MARGIN;
      const maxWidthFromVerticalSpace = resizesFromTop
        ? (startBottom - TOP_SAFE_MARGIN - chromeHeight) * aspectRatio
        : (window.innerHeight - rect.top - VIEWPORT_MARGIN - chromeHeight) * aspectRatio;
      const maxWidth = Math.min(MAX_WIDTH, maxWidthFromHorizontalSpace, maxWidthFromVerticalSpace);
      const minWidth = Math.min(portraitRatio ? 160 : MIN_WIDTH, maxWidth);

      event.currentTarget.setPointerCapture?.(event.pointerId);
      event.preventDefault();

      const updateSize = (clientX: number, clientY: number) => {
        const horizontalDelta =
          (getPointerCoordinate(clientX) - startX) * (resizesFromLeft ? -1 : 1);
        const verticalDelta =
          (getPointerCoordinate(clientY) - startY) * (resizesFromTop ? -1 : 1) * aspectRatio;
        const dominantDelta =
          Math.abs(horizontalDelta) >= Math.abs(verticalDelta) ? horizontalDelta : verticalDelta;
        const width = Math.round(clamp(startWidth + dominantDelta, minWidth, maxWidth));
        setDockSize(sceneId, {
          width,
        });
      };

      const handlePointerMove = (moveEvent: globalThis.PointerEvent) => {
        updateSize(moveEvent.clientX, moveEvent.clientY);
      };

      const handlePointerUp = (upEvent: globalThis.PointerEvent) => {
        updateSize(upEvent.clientX, upEvent.clientY);
        window.removeEventListener('pointermove', handlePointerMove);
        window.removeEventListener('pointerup', handlePointerUp);
        window.removeEventListener('pointercancel', handlePointerUp);
      };

      window.addEventListener('pointermove', handlePointerMove);
      window.addEventListener('pointerup', handlePointerUp);
      window.addEventListener('pointercancel', handlePointerUp);
    },
    [portraitRatio, playerRef, sceneId, setDockSize]
  );
