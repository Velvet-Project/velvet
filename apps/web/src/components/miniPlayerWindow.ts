// Placement and frame of a docked mini player window, shared by the persistent mini player
// (browse-away) and the scene page's scroll dock.

/** The dock window: rounded black frame; its width follows the viewer's dock size. */
export const MINI_PLAYER_SHELL_CLASSES =
  'group/mini-player stash-mini-player rounded-xl border border-noir-700 bg-black shadow-2xl shadow-black/40 transition-[width] duration-200 motion-reduced:transition-none';

// Above page content (sticky toolbars and card controls reach z-40), below the app chrome:
// the header, the mobile tab bar, menus and modal dialogs (z-50) paint over a dock.
const DOCK_LAYER = 'fixed z-[45]';
// Clear of the header's bottom edge (about 60px; 72px from lg).
const DOCK_TOP = 'top-[4.5rem] lg:top-[5.5rem]';
// Clear of the mobile tab bar (about 67px plus the safe area) while it shows, below lg.
const DOCK_BOTTOM = 'bottom-[calc(env(safe-area-inset-bottom,0px)+5rem)] lg:bottom-4 xl:bottom-6';

export const getDockedPlayerPositionClasses = (
  corner: 'bottom-right' | 'bottom-left' | 'top-right' | 'top-left'
) => {
  switch (corner) {
    case 'bottom-left':
      return `${DOCK_LAYER} ${DOCK_BOTTOM} left-4 xl:left-6`;
    case 'top-right':
      return `${DOCK_LAYER} ${DOCK_TOP} right-4 xl:right-6`;
    case 'top-left':
      return `${DOCK_LAYER} ${DOCK_TOP} left-4 xl:left-6`;
    case 'bottom-right':
    default:
      return `${DOCK_LAYER} ${DOCK_BOTTOM} right-4 xl:right-6`;
  }
};

export function miniPlayerStyle(
  width?: number,
  portraitRatio?: number
): import('react').CSSProperties | undefined {
  // Constrain a previously resized window too, without losing its preferred
  // width when a phone rotates or the browser grows again.
  return {
    '--portrait': portraitRatio,
    width: width ? width + 'px' : portraitRatio ? 'min(45vw, 224px)' : 'min(68vw, 360px)',
    // Reserve the window bar as well as the app header and mobile navigation.
    maxWidth:
      'min(calc(100vw - 2rem), max(7rem, calc((100dvh - 13rem - env(safe-area-inset-bottom, 0px)) * var(--portrait, 16 / 9))))',
  } as import('react').CSSProperties;
}
