import React, { useLayoutEffect, useRef, useState } from 'react';

// Only resize the hovered row. Keep its height and item order fixed so the
// virtual catalog's scroll offsets and the pointer's hit target stay stable.
function expandRow(card: HTMLElement, height: number, close: () => void) {
  const cell = card.parentElement;
  const grid = cell?.parentElement;
  if (!cell || !grid?.hasAttribute('data-film-grid')) return;
  const { width } = cell.getBoundingClientRect();
  const style = getComputedStyle(grid);
  const columns = style.gridTemplateColumns.split(' ').length;
  if (columns < 2 || width <= 0) return;
  const cells = Array.from(grid.children) as HTMLElement[];
  const start = Math.floor(cells.indexOf(cell) / columns) * columns;
  const gap = parseFloat(style.columnGap) || 0;
  const rowWidth = grid.getBoundingClientRect().width - (columns - 1) * gap;
  const base = rowWidth / columns;
  const other = Math.min(columns, cells.length - start) - 1;
  // A wide preview at the original poster height keeps the timeline in reach.
  const wide = Math.min(((width - 2) * 8) / 3 + 2, rowWidth - other * Math.max(84, base * 0.7));
  if (wide <= width) return;
  const sibling = (rowWidth - wide) / Math.max(1, other);
  grid.style.display = 'flex';
  grid.style.flexWrap = 'wrap';
  cells.forEach((item, index) => {
    const inRow = index >= start && index < start + columns;
    const size = item === cell ? wide : inRow ? Math.min(base, sibling) : base;
    item.style.flexBasis = Math.floor(size * 64) / 64 + 'px';
    if (inRow) item.style.height = height + 'px';
  });
  const observer = new MutationObserver(close);
  observer.observe(grid, { childList: true });
  return () => {
    observer.disconnect();
    grid.style.display = '';
    grid.style.flexWrap = '';
    cells.forEach((item, index) => {
      item.style.flexBasis = '';
      if (index >= start && index < start + columns && !item.hasAttribute('data-placeholder-card'))
        item.style.height = '';
    });
  };
}

export default function FilmQuickPreview({
  children,
  allowed,
}: {
  children: (expanded: boolean) => React.ReactNode;
  allowed: boolean;
}) {
  const ref = useRef<HTMLDivElement>(null);
  const [open, setOpen] = useState(false);
  const initialHeight = useRef(0);
  function expand() {
    if (!open && allowed && ref.current) {
      initialHeight.current = ref.current.getBoundingClientRect().height;
      setOpen(true);
    }
  }
  const expanded = allowed && open;
  const close = () => setOpen(false);
  useLayoutEffect(() => {
    if (!open) return;
    if (!allowed) {
      close();
      return;
    }
    const restore = expandRow(ref.current!, initialHeight.current, close);
    window.addEventListener('resize', close);
    window.addEventListener('blur', close);
    document.addEventListener('visibilitychange', close);
    return () => {
      restore?.();
      window.removeEventListener('resize', close);
      window.removeEventListener('blur', close);
      document.removeEventListener('visibilitychange', close);
    };
  }, [open, allowed]);
  return (
    <div
      ref={ref}
      className="relative min-w-0 h-full"
      data-testid={expanded ? 'film-quick-preview' : undefined}
      onPointerMoveCapture={(e) => {
        if (
          allowed &&
          e.pointerType === 'mouse' &&
          e.target instanceof HTMLInputElement &&
          e.target.type === 'range'
        )
          expand();
      }}
      onPlayingCapture={() => {
        expand();
      }}
      onPointerLeave={close}
      onPointerCancel={close}
      onKeyDownCapture={(e) => {
        if (e.key === 'Escape') close();
      }}
      onBlur={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget)) close();
      }}
      data-film-expanded={expanded ? 'true' : undefined}
    >
      {children(expanded)}
    </div>
  );
}
