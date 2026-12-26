import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { t } from '@lingui/core/macro';

import { useAppScrollSurface } from '../app/context/AppScrollSurfaceContext';
import { useFilmLayout } from '../hooks/useFilmLayout';
import { posterGridClassName, sceneGridClassName } from './sceneGridLayout';
import {
  recalledGridLayout,
  rememberGridLayout,
  useSceneGridColumnCount,
  type GridMemory,
} from './virtualSceneGridLayout';

// A first-mount guess at one card row: 16:9 artwork and three text lines.
const ESTIMATED_ROW_HEIGHT = 280;
// A 160px-wide 2:3 poster and four lines of caption, before the first row is measured.
const ESTIMATED_POSTER_ROW_HEIGHT = 338;
const ESTIMATED_VERTICAL_ROW_HEIGHT = 382; // Same width and caption with a 9:16 frame.
// The grid's row gap (gap-y-5).
const ROW_GAP = 20;
// Rows kept rendered past each edge of the visible area.
const OVERSCAN_ROWS = 3;

const buttonClassName =
  'min-h-[44px] rounded-md border border-noir-600 px-5 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50';

export interface VirtualSceneGridProps<TItem extends { id: string }> {
  /** Names this list (its query key) for the remembered row layout. */
  listKey: string;
  /** The loaded window of the list. */
  items: readonly TItem[];
  /** Index of `items[0]` in the whole list; the rows before it hold placeholders. */
  offset: number;
  /** Items in the whole list, for screen readers' position announcements. */
  total: number;
  renderItem: (item: TItem, index: number) => React.ReactNode;
  label?: string;
  posters?: boolean;
  vertical?: boolean;
  className?: string;
  hasNextPage: boolean;
  isFetchingNextPage: boolean;
  onLoadNext: () => Promise<unknown>;
  hasPreviousPage?: boolean;
  isFetchingPreviousPage?: boolean;
  onLoadPrevious?: () => Promise<unknown>;
  /** Stops loading on scroll, after a failed page; the buttons still load. */
  autoLoadPaused?: boolean;
}

interface Viewport {
  top: number;
  height: number;
}

// The surface's scroll position and visible height; a surface not laid out counts as a viewport.
const readViewport = (surface: HTMLElement | null): Viewport => {
  const fallback = typeof window === 'undefined' ? 0 : window.innerHeight;
  if (surface) return { top: surface.scrollTop, height: surface.clientHeight || fallback };
  return { top: typeof window === 'undefined' ? 0 : window.scrollY, height: fallback };
};

/** The rows near the visible part of the surface, following its scroll and size. */
const useVisibleRows = (
  surface: HTMLElement | null,
  margin: number,
  stride: number,
  rowCount: number
) => {
  const rangeFor = useCallback(
    ({ top, height }: Viewport) => {
      const first = Math.floor((top - margin) / stride);
      const last = Math.ceil((top - margin + height) / stride);
      return {
        start: Math.max(0, Math.min(rowCount, first - OVERSCAN_ROWS)),
        end: Math.max(0, Math.min(rowCount, last + OVERSCAN_ROWS)),
        // Rows one screen past the visible ones, where the next and previous pages start loading.
        ahead: last + Math.ceil(height / stride),
        behind: first - Math.ceil(height / stride),
      };
    },
    [margin, rowCount, stride]
  );
  // Read on the first render, so a position the router restored renders its own rows at once.
  const [range, setRange] = useState(() => rangeFor(readViewport(surface)));
  const update = useCallback(() => {
    const next = rangeFor(readViewport(surface));
    setRange((current) =>
      current.start === next.start &&
      current.end === next.end &&
      current.ahead === next.ahead &&
      current.behind === next.behind
        ? current
        : next
    );
  }, [rangeFor, surface]);
  useLayoutEffect(() => {
    update();
    const target: HTMLElement | Window = surface ?? window;
    target.addEventListener('scroll', update, { passive: true });
    window.addEventListener('resize', update);
    return () => {
      target.removeEventListener('scroll', update);
      window.removeEventListener('resize', update);
    };
  }, [surface, update]);
  return [range, update] as const;
};

/**
 * A scene card grid that renders only the rows near the visible part of the app's scroll surface.
 * Cards have one height at a given width, so every row does: one observed row sizes them all and
 * the visible rows follow from the scroll position. The next page loads about a screen before the
 * end, and pages a bounded list dropped load again as their placeholder rows come near; a button
 * for each stays for keyboards. Every card keeps its row as pages come and go.
 */
function VirtualSceneGrid<TItem extends { id: string }>({
  listKey,
  items,
  offset,
  total,
  renderItem,
  label,
  posters = false,
  vertical = false,
  className = '',
  hasNextPage,
  isFetchingNextPage,
  onLoadNext,
  hasPreviousPage = false,
  isFetchingPreviousPage = false,
  onLoadPrevious,
  autoLoadPaused = false,
}: VirtualSceneGridProps<TItem>) {
  const { wide } = useFilmLayout();
  const portrait = vertical || (posters && !wide);
  const columns = useSceneGridColumnCount(portrait);
  const memoryKey = `${listKey}:${columns}${vertical ? ':verticals' : portrait ? ':posters' : posters ? ':wide-films' : ''}`;
  const surface = useAppScrollSurface();
  const gridRef = useRef<HTMLDivElement>(null);
  const [margin, setMargin] = useState(() => recalledGridLayout(memoryKey)?.margin ?? 0);
  const [rowHeight, setRowHeight] = useState(
    () =>
      recalledGridLayout(memoryKey)?.rowHeight ??
      (vertical
        ? ESTIMATED_VERTICAL_ROW_HEIGHT
        : portrait
          ? ESTIMATED_POSTER_ROW_HEIGHT
          : ESTIMATED_ROW_HEIGHT)
  );
  const stride = rowHeight + ROW_GAP;
  const end = offset + items.length;
  const rowCount = Math.ceil(end / columns);
  const [range, refreshRange] = useVisibleRows(surface, margin, stride, rowCount);

  // The grid's distance from the top of the scroll surface, read again whenever the page around it
  // changes height (filter chips, the admin bar, a header that wraps).
  useLayoutEffect(() => {
    const grid = gridRef.current;
    if (!grid) return undefined;
    const readMargin = () => {
      const top = surface
        ? grid.getBoundingClientRect().top - surface.getBoundingClientRect().top + surface.scrollTop
        : grid.getBoundingClientRect().top + window.scrollY;
      setMargin((current) => (Math.abs(top - current) > 0.5 ? top : current));
    };
    readMargin();
    if (typeof ResizeObserver === 'undefined') return undefined;
    // The whole page's content, so sections above the grid that load late (a rail, a hero) count.
    const observer = new ResizeObserver(readMargin);
    const content = surface ? surface.firstElementChild : document.body;
    for (const element of [grid.parentElement, content]) if (element) observer.observe(element);
    return () => observer.disconnect();
  }, [surface]);

  // Every row is as tall as the first rendered row of real cards (placeholders take the height).
  const rowObserver = useRef<ResizeObserver | null>(null);
  const measureRow = useCallback((node: HTMLDivElement | null) => {
    rowObserver.current?.disconnect();
    rowObserver.current = null;
    if (!node || typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(([entry]) => {
      const height = entry?.borderBoxSize?.[0]?.blockSize ?? node.getBoundingClientRect().height;
      if (height > 0) {
        setRowHeight((current) => (Math.abs(current - height) > 0.5 ? height : current));
      }
    });
    observer.observe(node);
    rowObserver.current = observer;
  }, []);

  const firstRealRow = Math.ceil(offset / columns);
  const measuredRow = Math.max(range.start, firstRealRow);

  // Keeps the cards in view where they are when the window's place in the whole list is corrected
  // (scenes before it left or arrived since it was read): the scroll moves with them.
  const anchor = useRef<{ key: string; id: string; index: number } | null>(null);
  useLayoutEffect(() => {
    const previous = anchor.current;
    if (previous?.key === memoryKey) {
      const position = items.findIndex((item) => item.id === previous.id);
      const movedRows =
        position < 0
          ? 0
          : Math.floor((offset + position) / columns) - Math.floor(previous.index / columns);
      if (movedRows !== 0) {
        if (surface) surface.scrollTop += movedRows * stride;
        else window.scrollBy(0, movedRows * stride);
        // Render the rows now in view at once, not a frame later with the scroll event.
        refreshRange();
      }
    }
    const first = Math.min(Math.max(range.start * columns - offset, 0), items.length - 1);
    anchor.current =
      first >= 0 ? { key: memoryKey, id: items[first].id, index: offset + first } : null;
  }, [columns, items, memoryKey, offset, range.start, refreshRange, stride, surface]);

  // The row holding focus stays rendered while it scrolls out of view.
  const [focusedRow, setFocusedRow] = useState<number | null>(null);
  const trackFocus = (event: React.FocusEvent<HTMLDivElement>) => {
    const row = (event.target as HTMLElement).closest('[data-index]')?.getAttribute('data-index');
    setFocusedRow(row ? Number(row) : null);
  };
  const releaseFocus = (event: React.FocusEvent<HTMLDivElement>) => {
    if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setFocusedRow(null);
  };

  const latest = useRef<GridMemory>({ rowHeight, margin });
  useLayoutEffect(() => {
    latest.current = { rowHeight, margin };
  });
  useEffect(() => () => rememberGridLayout(memoryKey, latest.current), [memoryKey]);

  // The next page once the rows a screen ahead reach the end; the previous one once they reach
  // the placeholders.
  const nearEnd = !autoLoadPaused && range.ahead >= rowCount;
  useEffect(() => {
    if (nearEnd && hasNextPage && !isFetchingNextPage) void onLoadNext();
  }, [hasNextPage, isFetchingNextPage, nearEnd, onLoadNext]);
  const nearPlaceholders = !autoLoadPaused && range.behind * columns < offset;
  useEffect(() => {
    if (nearPlaceholders && hasPreviousPage && !isFetchingPreviousPage && onLoadPrevious) {
      void onLoadPrevious();
    }
  }, [hasPreviousPage, isFetchingPreviousPage, nearPlaceholders, onLoadPrevious]);

  const setSize = Math.max(total, end);
  const rowIndexes: number[] = [];
  for (let row = range.start; row < range.end; row += 1) rowIndexes.push(row);
  if (
    focusedRow !== null &&
    focusedRow < rowCount &&
    (focusedRow < range.start || focusedRow >= range.end)
  ) {
    rowIndexes.push(focusedRow);
  }
  const rows: React.ReactNode[] = [];
  for (const row of rowIndexes) {
    const cells: React.ReactNode[] = [];
    for (let index = row * columns; index < Math.min((row + 1) * columns, end); index += 1) {
      const item = items[index - offset];
      cells.push(
        item ? (
          <div
            key={item.id}
            role="listitem"
            aria-posinset={index + 1}
            aria-setsize={setSize}
            className="relative min-w-0"
          >
            {renderItem(item, index)}
          </div>
        ) : (
          <div
            key={`placeholder-${index}`}
            aria-hidden="true"
            data-placeholder-card
            style={{ height: rowHeight }}
            className="rounded-lg border border-noir-700/60 bg-noir-850"
          />
        )
      );
    }
    rows.push(
      <div
        key={row}
        ref={row === measuredRow ? measureRow : undefined}
        data-index={row}
        className={`absolute inset-x-0 top-0 hover:z-10 focus-within:z-10 ${portrait ? posterGridClassName : sceneGridClassName}`}
        style={{ transform: `translateY(${row * stride}px)` }}
      >
        {cells}
      </div>
    );
  }

  return (
    <>
      {hasPreviousPage && onLoadPrevious && (
        <div className="mt-5 flex justify-center">
          <button
            type="button"
            onClick={() => void onLoadPrevious()}
            disabled={isFetchingPreviousPage}
            className={buttonClassName}
          >
            {isFetchingPreviousPage
              ? t`Loading…`
              : posters
                ? t`Load earlier films`
                : t`Load earlier scenes`}
          </button>
        </div>
      )}
      <div
        ref={gridRef}
        role="list"
        aria-label={label}
        data-testid="virtual-scene-grid"
        onFocus={trackFocus}
        onBlur={releaseFocus}
        className={`relative ${className}`}
        style={{ height: Math.max(0, rowCount * stride - ROW_GAP) }}
      >
        {rows}
      </div>
      {hasNextPage && (
        <div className="mt-6 flex justify-center">
          <button
            type="button"
            onClick={() => void onLoadNext()}
            disabled={isFetchingNextPage}
            className={buttonClassName}
          >
            {isFetchingNextPage ? t`Loading…` : t`Load more`}
          </button>
        </div>
      )}
    </>
  );
}

export default VirtualSceneGrid;
