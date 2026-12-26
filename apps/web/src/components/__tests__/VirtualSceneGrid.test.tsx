import { setFilmLayout } from '../../hooks/useFilmLayout';
import React, { useCallback, useState } from 'react';
import { act, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { AppScrollSurfaceProvider } from '../../app/context/AppScrollSurfaceProvider';
import VirtualSceneGrid from '../VirtualSceneGrid';
import { resetGridLayoutMemory } from '../virtualSceneGridLayout';

// jsdom has no layout and no matchMedia: the grid lays out two columns, every row at the 280px
// estimate plus the 20px gap, in a surface 800px tall.
const ROW = 300;
const SURFACE_HEIGHT = 800;

interface Scene {
  id: string;
  title: string;
}

const scenes = (count: number, from = 0): Scene[] =>
  Array.from({ length: count }, (_, index) => ({
    id: `scene-${from + index}`,
    title: `Scene ${from + index}`,
  }));

let surface: HTMLElement | null = null;

// The grid's top follows the surface's scroll, as a real layout would report it.
const gridRectStub = function (this: HTMLElement) {
  if (this.dataset.testid === 'virtual-scene-grid') {
    return new DOMRect(0, -(surface?.scrollTop ?? 0), 1024, 0);
  }
  return new DOMRect(0, 0, 1024, SURFACE_HEIGHT);
};

const Harness: React.FC<{
  items: Scene[];
  posters?: boolean;
  vertical?: boolean;
  offset?: number;
  total?: number;
  initialScrollTop?: number;
  onLoadPrevious?: () => Promise<unknown>;
  hasPreviousPage?: boolean;
  onLoadNext?: () => Promise<unknown>;
  hasNextPage?: boolean;
  autoLoadPaused?: boolean;
}> = ({
  items,
  posters,
  vertical,
  offset = 0,
  total,
  initialScrollTop = 0,
  onLoadPrevious,
  hasPreviousPage,
  onLoadNext = async () => undefined,
  hasNextPage = false,
  autoLoadPaused,
}) => {
  const [element, setElement] = useState<HTMLElement | null>(null);
  const attach = useCallback(
    (node: HTMLElement | null) => {
      if (node) {
        Object.defineProperty(node, 'clientWidth', { configurable: true, value: 1024 });
        Object.defineProperty(node, 'clientHeight', { configurable: true, value: SURFACE_HEIGHT });
        // The router restores <main>'s position before the page reads it.
        node.scrollTop = initialScrollTop;
        surface = node;
      }
      setElement(node);
    },
    [initialScrollTop]
  );
  return (
    <main ref={attach} data-testid="surface">
      <AppScrollSurfaceProvider scrollElement={element}>
        {element && (
          <VirtualSceneGrid
            listKey="test-list"
            items={items}
            posters={posters}
            vertical={vertical}
            offset={offset}
            total={total ?? offset + items.length}
            renderItem={(scene) => <a href={`/scene/${scene.id}`}>{scene.title}</a>}
            hasNextPage={hasNextPage}
            isFetchingNextPage={false}
            onLoadNext={onLoadNext}
            hasPreviousPage={hasPreviousPage}
            onLoadPrevious={onLoadPrevious}
            autoLoadPaused={autoLoadPaused}
          />
        )}
      </AppScrollSurfaceProvider>
    </main>
  );
};

const scrollTo = (top: number) =>
  act(() => {
    surface!.scrollTop = top;
    surface!.dispatchEvent(new Event('scroll'));
  });

const rowTransformOf = (title: string) =>
  screen.getByRole('link', { name: title }).closest('[data-index]')?.getAttribute('style');

describe('VirtualSceneGrid', () => {
  beforeEach(() => {
    resetGridLayoutMemory();
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(gridRectStub);
  });
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    surface = null;
  });

  it.each([
    [375, 2],
    [480, 3],
    [640, 4],
    [768, 5],
    [1024, 6],
    [1280, 7],
  ])('keeps verticals in portrait rows at %ipx with %i columns', (width, columns) => {
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: width >= Number(query.match(/(\d+)px/)?.[1]),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }));
    render(<Harness items={scenes(35)} vertical />);
    const first = screen.getByTestId('virtual-scene-grid').querySelector('[data-index="0"]');
    expect(first?.children).toHaveLength(columns);
    expect(first).toHaveClass('xl:grid-cols-7');
    // A 160px-wide 9:16 thumbnail, 98px of caption and a 20px row gap.
    expect(rowTransformOf('Scene ' + columns)).toContain('translateY(402px)');
  });

  it('switches the film grid and its virtual rows together', () => {
    vi.stubGlobal('matchMedia', () => ({
      matches: true,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }));
    render(<Harness items={scenes(35)} posters />);
    const first = () => screen.getByTestId('virtual-scene-grid').querySelector('[data-index="0"]');
    try {
      act(() => setFilmLayout('poster'));
      expect(first()?.children).toHaveLength(7);
      expect(first()).toHaveClass('xl:grid-cols-7');
      act(() => setFilmLayout('wide'));
      expect(first()?.children).toHaveLength(5);
      expect(first()).toHaveClass('xl:grid-cols-5');
    } finally {
      act(() => setFilmLayout('auto'));
    }
  });

  it.each([
    [375, 2],
    [480, 3],
    [640, 4],
    [768, 3],
    [1024, 4],
    [1279, 4],
    [1280, 5],
  ])('sizes Auto film rows at %ipx with %i columns', (width, columns) => {
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: width >= Number(query.match(/(\d+)px/)?.[1]),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }));
    render(<Harness items={scenes(35)} posters />);
    const grid = screen.getByTestId('virtual-scene-grid');
    expect(grid.querySelector('[data-index="0"]')?.children).toHaveLength(columns);
    const stride = width >= 768 ? 300 : 358;
    expect(grid.style.height).toBe(`${Math.ceil(35 / columns) * stride - 20}px`);
    expect(rowTransformOf('Scene ' + columns)).toContain(`translateY(${stride}px)`);
    scrollTo(Math.ceil(35 / columns) * stride - SURFACE_HEIGHT);
    expect(screen.getByRole('link', { name: 'Scene 34' })).toBeInTheDocument();
  });

  it('renders a bounded number of cards for 5,000 scenes and follows the scroll to the end', () => {
    const items = scenes(5_000);
    const started = performance.now();
    render(<Harness items={items} />);
    const firstRenderMs = performance.now() - started;

    const rendered = screen.getAllByRole('listitem');
    // Three rows in view and three overscan rows below, two cards each.
    expect(rendered.length).toBeLessThanOrEqual(2 * (Math.ceil(SURFACE_HEIGHT / ROW) + 3));
    expect(rendered[0]).toHaveAttribute('aria-setsize', '5000');
    expect(screen.queryByRole('link', { name: 'Scene 4999' })).not.toBeInTheDocument();
    expect(screen.getByTestId('virtual-scene-grid').style.height).toBe(`${2_500 * ROW - 20}px`);
    // A generous bound: rendering all 5,000 cards in jsdom takes far longer.
    expect(firstRenderMs).toBeLessThan(1_000);

    scrollTo(2_500 * ROW - SURFACE_HEIGHT);
    expect(screen.getByRole('link', { name: 'Scene 4999' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Scene 0' })).not.toBeInTheDocument();
    expect(screen.getAllByRole('listitem').length).toBeLessThanOrEqual(
      2 * (Math.ceil(SURFACE_HEIGHT / ROW) + 3)
    );
  });

  it('puts a return to the list on the same row with several pages loaded', () => {
    const items = scenes(150);
    const left = 40 * ROW;
    const first = render(<Harness items={items} />);
    scrollTo(left);
    expect(screen.getByRole('link', { name: 'Scene 80' })).toBeInTheDocument();
    const rowBefore = rowTransformOf('Scene 80');
    const heightBefore = screen.getByTestId('virtual-scene-grid').style.height;
    first.unmount();

    // Back: the router restores <main> to where it was; the first render shows that row.
    render(<Harness items={items} initialScrollTop={left} />);
    expect(screen.getByRole('link', { name: 'Scene 80' })).toBeInTheDocument();
    expect(rowTransformOf('Scene 80')).toBe(rowBefore);
    expect(screen.getByTestId('virtual-scene-grid').style.height).toBe(heightBefore);
    expect(screen.queryByRole('link', { name: 'Scene 0' })).not.toBeInTheDocument();
  });

  it('keeps cards on their rows when earlier pages were dropped and reads them again near the top', () => {
    const onLoadPrevious = vi.fn(async () => undefined);
    const { rerender } = render(
      <Harness
        items={scenes(150, 100)}
        offset={100}
        total={1_000}
        initialScrollTop={60 * ROW}
        hasPreviousPage
        onLoadPrevious={onLoadPrevious}
      />
    );
    // Scene 120 sits on row 60 whether or not the 100 scenes before it are loaded.
    expect(rowTransformOf('Scene 120')).toContain(`translateY(${60 * ROW}px)`);
    expect(onLoadPrevious).not.toHaveBeenCalled();

    scrollTo(48 * ROW);
    expect(document.querySelectorAll('[data-placeholder-card]').length).toBeGreaterThan(0);
    expect(onLoadPrevious).toHaveBeenCalled();

    // The previous page arrives: its scenes fill the placeholders, nothing else moves.
    rerender(
      <Harness
        items={scenes(200, 50)}
        offset={50}
        total={1_000}
        initialScrollTop={48 * ROW}
        hasPreviousPage
        onLoadPrevious={onLoadPrevious}
      />
    );
    expect(rowTransformOf('Scene 99')).toContain(`translateY(${49 * ROW}px)`);
    scrollTo(60 * ROW);
    expect(rowTransformOf('Scene 120')).toContain(`translateY(${60 * ROW}px)`);
  });

  it('loads the next page about one screen before the end, with the button kept', () => {
    const onLoadNext = vi.fn(async () => undefined);
    render(<Harness items={scenes(100)} total={500} hasNextPage onLoadNext={onLoadNext} />);
    // 50 rows of 300px: the end is far below the first screen.
    expect(onLoadNext).not.toHaveBeenCalled();

    // An 800px screen shows about three rows; loading starts once the rows a screen past the
    // visible ones reach row 50, the end of the loaded rows.
    scrollTo(43 * ROW);
    expect(onLoadNext).not.toHaveBeenCalled();
    scrollTo(44 * ROW);
    expect(onLoadNext).toHaveBeenCalledTimes(1);

    act(() => screen.getByRole('button', { name: 'Load more' }).click());
    expect(onLoadNext).toHaveBeenCalledTimes(2);
  });

  it('stops loading on scroll after a failed page and leaves the button', () => {
    const onLoadNext = vi.fn(async () => undefined);
    render(
      <Harness
        items={scenes(100)}
        total={500}
        hasNextPage
        onLoadNext={onLoadNext}
        autoLoadPaused
        initialScrollTop={45 * ROW}
      />
    );
    expect(onLoadNext).not.toHaveBeenCalled();
    act(() => screen.getByRole('button', { name: 'Load more' }).click());
    expect(onLoadNext).toHaveBeenCalledTimes(1);
  });

  it('remembers the measured row height, so a return lays rows out at it before measuring', () => {
    const MEASURED = 350;
    const observed: Element[] = [];
    class MeasuringResizeObserver {
      constructor(private readonly callback: ResizeObserverCallback) {}
      observe(target: Element) {
        observed.push(target);
        if (!(target as HTMLElement).dataset.index) return;
        this.callback(
          [{ target, borderBoxSize: [{ blockSize: MEASURED, inlineSize: 1024 }] } as never],
          this as unknown as ResizeObserver
        );
      }
      unobserve() {}
      disconnect() {}
    }
    vi.stubGlobal('ResizeObserver', MeasuringResizeObserver);
    try {
      // Rows 5 to 9, the placeholders just above the window, are the first ones rendered.
      const first = render(
        <Harness items={scenes(100, 20)} offset={20} total={200} initialScrollTop={8 * ROW} />
      );
      // Rows 0 to 9 are placeholders; the height comes from row 10, the first of real cards.
      const measuredRow = observed.find((element) => (element as HTMLElement).dataset.index);
      expect((measuredRow as HTMLElement).dataset.index).toBe('10');
      expect(rowTransformOf('Scene 20')).toContain(`translateY(${10 * (MEASURED + 20)}px)`);
      first.unmount();

      vi.stubGlobal(
        'ResizeObserver',
        class {
          observe() {}
          unobserve() {}
          disconnect() {}
        }
      );
      render(
        <Harness items={scenes(100, 20)} offset={20} total={200} initialScrollTop={8 * ROW} />
      );
      expect(rowTransformOf('Scene 20')).toContain(`translateY(${10 * (MEASURED + 20)}px)`);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('moves the scroll with the cards when the window is placed again in the whole list', () => {
    const items = scenes(150, 50);
    const { rerender } = render(
      <Harness
        items={items}
        offset={50}
        total={1_000}
        initialScrollTop={40 * ROW}
        hasPreviousPage
      />
    );
    expect(rowTransformOf('Scene 80')).toContain(`translateY(${40 * ROW}px)`);

    // Ten scenes before the window left: the same cards now start at 40, five rows higher.
    rerender(
      <Harness items={items} offset={40} total={990} initialScrollTop={40 * ROW} hasPreviousPage />
    );
    expect(surface!.scrollTop).toBe(35 * ROW);
    expect(rowTransformOf('Scene 80')).toContain(`translateY(${35 * ROW}px)`);
  });

  it('keeps the row holding focus while it scrolls out of view', () => {
    render(<Harness items={scenes(200)} />);
    const link = screen.getByRole('link', { name: 'Scene 0' });
    act(() => link.focus());
    scrollTo(60 * ROW);
    expect(screen.getByRole('link', { name: 'Scene 0' })).toHaveFocus();
    act(() => link.blur());
    expect(screen.queryByRole('link', { name: 'Scene 0' })).not.toBeInTheDocument();
  });

  it('offers a button for the earlier pages', () => {
    const onLoadPrevious = vi.fn(async () => undefined);
    render(
      <Harness
        items={scenes(50, 50)}
        offset={50}
        initialScrollTop={40 * ROW}
        hasPreviousPage
        onLoadPrevious={onLoadPrevious}
      />
    );
    act(() => screen.getByRole('button', { name: 'Load earlier scenes' }).click());
    expect(onLoadPrevious).toHaveBeenCalled();
  });
});
