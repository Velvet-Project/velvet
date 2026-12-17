import React, { useLayoutEffect, useRef } from 'react';
import { createPortal } from 'react-dom';
import { t } from '@lingui/core/macro';
import { useAppScrollSurface } from '../app/context/AppScrollSurfaceContext';
import {
  usePersistentMiniPlayerActions,
  type DockCorner,
  type DockSize,
} from '../app/context/PersistentMiniPlayerProvider';
import { useMiniPlayerDrag } from '../hooks/useMiniPlayerDrag';
import { useMiniPlayerResize } from '../hooks/useMiniPlayerResize';
import { MiniPlayerResizeHandles, MiniPlayerWindowBar } from './MiniPlayerChrome';
import {
  miniPlayerStyle,
  MINI_PLAYER_SHELL_CLASSES,
  getDockedPlayerPositionClasses,
} from './miniPlayerWindow';

interface ScenePlayerDockProps {
  portraitRatio?: number;
  docked: boolean;
  sceneId: string;
  title?: string;
  dockCorner: DockCorner;
  dockSize?: DockSize;
  /** The page player's slot, which keeps its size while the player is docked. */
  slot: HTMLElement | null;
  onReturn: () => void;
  onClose: () => void;
  children: React.ReactNode;
}

/**
 * Wraps the scene page player so it can dock in the viewer's corner while its slot is scrolled
 * away. The element tree is the same docked and undocked: only classes change and the
 * window chrome appears beside the player, so the player, its video and its playback session
 * stay exactly as they are. Undocked, the wrappers are `display: contents` and add no layout.
 */
const ScenePlayerDock: React.FC<ScenePlayerDockProps> = ({
  portraitRatio,
  docked,
  sceneId,
  title,
  dockCorner,
  dockSize,
  slot,
  onReturn,
  onClose,
  children,
}) => {
  const frameRef = useRef<HTMLDivElement | null>(null);
  const surface = useAppScrollSurface();
  const slotRatioRef = useRef('16 / 9');
  const { setDockCorner, setDockSize } = usePersistentMiniPlayerActions();
  const dragHandlers = useMiniPlayerDrag({ sceneId, playerRef: frameRef, setDockCorner });
  const handleResizeStart = useMiniPlayerResize({
    portraitRatio,
    sceneId,
    playerRef: frameRef,
    setDockSize,
  });

  // While undocked, remember the slot's shape; docked, the empty slot keeps it so the page
  // below does not jump.
  useLayoutEffect(() => {
    if (!slot || docked) return;
    const { width, height } = slot.getBoundingClientRect();
    if (width > 0 && height > 0) slotRatioRef.current = `${width} / ${height}`;
  });
  useLayoutEffect(() => {
    if (!slot || !docked) return undefined;
    slot.style.aspectRatio = slotRatioRef.current;
    return () => {
      slot.style.aspectRatio = '';
    };
  }, [docked, slot]);

  // The dock's controls stay where the player is in the page, above the viewer who scrolled
  // past it. While docked, the end of the scroll surface offers a way to them, shown on focus.
  const skipToDock =
    docked && surface
      ? createPortal(
          <button
            type="button"
            onClick={() =>
              frameRef.current?.querySelector<HTMLButtonElement>('[role="group"] button')?.focus()
            }
            className="sr-only focus:not-sr-only focus:fixed focus:bottom-4 focus:start-4 focus:z-[60] focus:rounded-md focus:bg-noir-900 focus:px-3 focus:py-2 focus:text-sm focus:text-pearl-50"
          >
            {t`Go to mini player`}
          </button>,
          surface
        )
      : null;

  return (
    <>
      {skipToDock}
      {/* Always mounted, so moving playback to the dock is announced once, politely. */}
      <p
        role="status"
        className="pointer-events-none absolute inset-0 flex items-center justify-center px-6 text-center text-sm text-pearl-300"
      >
        {docked ? t`Playing in the mini player` : ''}
      </p>
      <div
        ref={frameRef}
        data-testid={docked ? 'scene-player-dock' : undefined}
        className={
          docked
            ? `${MINI_PLAYER_SHELL_CLASSES} ${getDockedPlayerPositionClasses(dockCorner)} scene-player-dock-enter`
            : 'contents'
        }
        style={docked ? miniPlayerStyle(dockSize?.width, portraitRatio) : undefined}
        {...(docked ? dragHandlers : {})}
      >
        {docked ? (
          <MiniPlayerWindowBar title={title} onReturn={onReturn} onClose={onClose} />
        ) : null}
        {docked ? <MiniPlayerResizeHandles onResizeStart={handleResizeStart} /> : null}
        <div
          className={
            docked ? 'aspect-video w-full overflow-hidden rounded-xl bg-black' : 'contents'
          }
        >
          {children}
        </div>
      </div>
    </>
  );
};

export default ScenePlayerDock;
