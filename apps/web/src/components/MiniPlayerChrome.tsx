import React, { useId } from 'react';
import { ArrowTopRightOnSquareIcon, XMarkIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';
import type { MiniPlayerResizeCorner } from '../hooks/useMiniPlayerResize';

// The window chrome shared by the persistent mini player (browse-away) and the scene page's
// scroll dock, so both docks look and are named the same.

const MINI_PLAYER_RESIZE_CORNERS: Array<{
  corner: MiniPlayerResizeCorner;
  label: string;
  className: string;
}> = [
  {
    corner: 'top-left',
    label: t`Resize mini player from top left`,
    className:
      '-left-3 -top-3 cursor-nwse-resize [@media(pointer:coarse)]:after:-left-7 [@media(pointer:coarse)]:after:-top-7',
  },
  {
    corner: 'top-right',
    label: t`Resize mini player from top right`,
    className:
      '-right-3 -top-3 cursor-nesw-resize [@media(pointer:coarse)]:after:-right-7 [@media(pointer:coarse)]:after:-top-7',
  },
  {
    corner: 'bottom-left',
    label: t`Resize mini player from bottom left`,
    className:
      '-bottom-3 -left-3 cursor-nesw-resize [@media(pointer:coarse)]:after:-bottom-7 [@media(pointer:coarse)]:after:-left-7',
  },
  {
    corner: 'bottom-right',
    label: t`Resize mini player from bottom right`,
    className:
      '-bottom-3 -right-3 cursor-nwse-resize [@media(pointer:coarse)]:after:-bottom-7 [@media(pointer:coarse)]:after:-right-7',
  },
];

// The handle stays a 24px invisible target on the corner. On touch screens an invisible 44px
// pseudo-element extends it outward, away from the window controls and the player, so the
// visible chrome does not grow. A small grip appears on hover or keyboard focus.
const MINI_PLAYER_RESIZE_HANDLE_CLASSES =
  'group/resize absolute z-[82] h-6 w-6 touch-none rounded-full bg-transparent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-white/70 [@media(pointer:coarse)]:after:absolute [@media(pointer:coarse)]:after:h-11 [@media(pointer:coarse)]:after:w-11';

const MINI_PLAYER_RESIZE_GRIP_CLASSES =
  'pointer-events-none absolute left-1/2 top-1/2 h-2.5 w-2.5 -translate-x-1/2 -translate-y-1/2 rounded-full bg-pearl-100 ring-2 ring-noir-950 opacity-0 transition-opacity duration-150 motion-reduced:transition-none group-hover/resize:opacity-100 group-focus-visible/resize:opacity-100';

const MiniPlayerWindowButton: React.FC<{
  label: string;
  onClick: () => void;
  align: 'start' | 'end';
  children: React.ReactNode;
}> = ({ label, onClick, align, children }) => {
  const tooltipId = useId();
  return (
    <div className="mini-player-window-action relative shrink-0">
      <button
        type="button"
        aria-label={label}
        aria-describedby={tooltipId}
        onClick={onClick}
        className="flex h-11 w-11 items-center justify-center rounded-full text-white transition-colors hover:bg-white/15 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-white/70"
      >
        {children}
      </button>
      <span
        id={tooltipId}
        role="tooltip"
        className={`mini-player-window-tooltip ${align === 'start' ? 'start-0' : 'end-0'}`}
      >
        {label}
      </span>
    </div>
  );
};

/** Return and close buttons with the session's title between them. */
export const MiniPlayerWindowBar: React.FC<{
  title?: string;
  onReturn: () => void;
  onClose: () => void;
}> = ({ title, onReturn, onClose }) => (
  <div
    role="group"
    aria-label={t`Mini player controls`}
    className="mini-player-overlay absolute inset-x-0 top-0 z-[81] flex cursor-grab items-center gap-1 rounded-t-xl bg-gradient-to-b from-black/85 to-transparent px-1 pb-4 pt-1 text-white active:cursor-grabbing"
  >
    <MiniPlayerWindowButton label={t`Return to page player`} onClick={onReturn} align="start">
      <ArrowTopRightOnSquareIcon className="h-5 w-5" aria-hidden="true" />
    </MiniPlayerWindowButton>
    <span className="min-w-0 flex-1 truncate text-center text-sm font-medium drop-shadow-md">
      {title}
    </span>
    <MiniPlayerWindowButton label={t`Close mini player`} onClick={onClose} align="end">
      <XMarkIcon className="h-5 w-5" aria-hidden="true" />
    </MiniPlayerWindowButton>
  </div>
);

export const MiniPlayerResizeHandles: React.FC<{
  onResizeStart: (
    corner: MiniPlayerResizeCorner,
    event: React.PointerEvent<HTMLButtonElement>
  ) => void;
}> = ({ onResizeStart }) => (
  <>
    {MINI_PLAYER_RESIZE_CORNERS.map((resizeCorner) => (
      <button
        key={resizeCorner.corner}
        type="button"
        aria-label={resizeCorner.label}
        onPointerDown={(event) => onResizeStart(resizeCorner.corner, event)}
        className={`${MINI_PLAYER_RESIZE_HANDLE_CLASSES} ${resizeCorner.className}`}
      >
        <span data-resize-grip="" aria-hidden="true" className={MINI_PLAYER_RESIZE_GRIP_CLASSES} />
      </button>
    ))}
  </>
);
