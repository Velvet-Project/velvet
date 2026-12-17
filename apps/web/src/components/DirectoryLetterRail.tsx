import React, { useCallback, useLayoutEffect, useRef, useState } from 'react';
import { t } from '@lingui/core/macro';

import {
  DIRECTORY_LETTERS,
  nearestAvailableLetter,
  railSlots,
} from '../modules/browse/directoryLetters';

/** Space left under the rail at the viewport's bottom edge. */
const RAIL_BOTTOM_GAP_PX = 16;

interface DirectoryLetterRailProps {
  /** Letters that start at least one entry. */
  available: Pick<ReadonlySet<string>, 'has'>;
  /** The letter of the entries at the top of the view. */
  current: string;
  descending?: boolean;
  onJump: (letter: string) => void;
}

/**
 * The directory's A–Z index on large screens: a vertical rail at the inline end,
 * sticky while the grid scrolls, fitting A–Z and # into the viewport height. Letters without
 * entries are dimmed and skipped; the current letter is highlighted. Click, drag down the rail, or
 * use the arrow keys to move between letters.
 */
const DirectoryLetterRail: React.FC<DirectoryLetterRailProps> = ({
  available,
  current,
  descending = false,
  onJump,
}) => {
  const listRef = useRef<HTMLOListElement | null>(null);
  const [height, setHeight] = useState(0);
  const dragging = useRef<{ pointerId: number; last: string | null } | null>(null);
  const navRef = useRef<HTMLElement | null>(null);
  // The rail ends just above the viewport's bottom wherever it sits: lower down at the top of the
  // page, and at its sticky offset once the grid scrolls.
  const [fitHeight, setFitHeight] = useState<number | undefined>(undefined);
  const fit = useCallback(() => {
    const nav = navRef.current;
    if (!nav) return;
    const top = Math.max(0, nav.getBoundingClientRect().top);
    // Equal values do not re-render.
    setFitHeight(Math.max(0, Math.floor(window.innerHeight - top - RAIL_BOTTOM_GAP_PX)));
  }, []);

  // The page above the rail settles as its data loads, which re-renders the rail: measure again.
  useLayoutEffect(fit);

  useLayoutEffect(() => {
    let frame = 0;
    const schedule = () => {
      if (!frame)
        frame = requestAnimationFrame(() => {
          frame = 0;
          fit();
        });
    };
    // Capture: the page scrolls inside the app's scroll surface, not the window.
    document.addEventListener('scroll', schedule, { capture: true, passive: true });
    window.addEventListener('resize', schedule);
    return () => {
      document.removeEventListener('scroll', schedule, { capture: true });
      window.removeEventListener('resize', schedule);
      if (frame) cancelAnimationFrame(frame);
    };
  }, [fit]);

  useLayoutEffect(() => {
    const list = listRef.current;
    if (!list || typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(([entry]) => setHeight(entry.contentRect.height));
    observer.observe(list);
    return () => observer.disconnect();
  }, []);

  const slots = railSlots(height, available);
  if (descending) slots.reverse();
  const currentSlot = slots.findIndex((slot) => slot.letters.includes(current));
  const enabled = slots.flatMap((slot, index) => (slot.target ? [index] : []));
  const tabStop = enabled.includes(currentSlot) ? currentSlot : (enabled[0] ?? -1);

  const jumpAt = (clientY: number) => {
    const list = listRef.current;
    if (!list) return;
    const box = list.getBoundingClientRect();
    if (box.height <= 0) return;
    const position = Math.min(0.999, Math.max(0, (clientY - box.top) / box.height));
    const letter = nearestAvailableLetter(
      Math.floor(Math.min(0.999, descending ? 1 - position : position) * DIRECTORY_LETTERS.length),
      available
    );
    if (!letter || !dragging.current || letter === dragging.current.last) return;
    dragging.current.last = letter;
    onJump(letter);
  };

  const focusSlot = (index: number) =>
    listRef.current?.querySelectorAll<HTMLButtonElement>('button')[index]?.focus();

  const onKeyDown = (event: React.KeyboardEvent<HTMLButtonElement>, index: number) => {
    const position = enabled.indexOf(index);
    const next =
      event.key === 'ArrowDown'
        ? enabled[Math.min(enabled.length - 1, position + 1)]
        : event.key === 'ArrowUp'
          ? enabled[Math.max(0, position - 1)]
          : event.key === 'Home'
            ? enabled[0]
            : event.key === 'End'
              ? enabled[enabled.length - 1]
              : undefined;
    if (next === undefined) return;
    event.preventDefault();
    focusSlot(next);
  };

  return (
    <nav
      ref={navRef}
      aria-label={t`A–Z`}
      style={fitHeight === undefined ? undefined : { height: fitHeight }}
      className="sticky top-28 hidden h-[calc(100dvh-9rem)] w-7 shrink-0 self-start lg:[@media(min-height:820px)]:flex"
    >
      <ol
        ref={listRef}
        className="flex h-full w-full touch-none select-none flex-col items-stretch justify-between"
        onPointerDown={(event) => {
          if (event.button !== 0) return;
          dragging.current = { pointerId: event.pointerId, last: null };
          event.currentTarget.setPointerCapture?.(event.pointerId);
          jumpAt(event.clientY);
        }}
        onPointerMove={(event) => {
          if (dragging.current?.pointerId === event.pointerId && event.buttons !== 0)
            jumpAt(event.clientY);
        }}
        onPointerUp={() => {
          dragging.current = null;
        }}
        onPointerCancel={() => {
          dragging.current = null;
        }}
      >
        {slots.map((slot, index) => {
          const active = index === currentSlot;
          const target = slot.target;
          return (
            <li key={slot.label} className="flex min-h-0 flex-1 items-center justify-center">
              <button
                type="button"
                disabled={!target}
                tabIndex={index === tabStop ? 0 : -1}
                aria-current={active ? 'true' : undefined}
                aria-label={t`Jump to ${target ?? slot.label}`}
                onKeyDown={(event) => onKeyDown(event, index)}
                // Pointer jumps happen on the rail; a click with no pointer is the keyboard.
                onClick={(event) => {
                  if (target && event.detail === 0) onJump(target);
                }}
                className={`flex h-full max-h-6 w-7 items-center justify-center rounded text-[11px] font-semibold leading-none focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-default ${
                  active
                    ? 'bg-crimson-600 text-pearl-50'
                    : target
                      ? 'text-pearl-300 hover:bg-noir-800 hover:text-pearl-50'
                      : 'text-pearl-600'
                }`}
              >
                {slot.label}
              </button>
            </li>
          );
        })}
      </ol>
    </nav>
  );
};

export default DirectoryLetterRail;
