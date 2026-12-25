import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AppScrollSurfaceProvider } from '../../app/context/AppScrollSurfaceProvider';
import { API_BUDGETS } from '../../server/api-admission.js';
import { resetPagePace, useInfiniteScroll } from '../useInfiniteScroll';

const deferred = () => {
  let resolve!: () => void;
  let reject!: (error: Error) => void;
  const promise = new Promise<void>((yes, no) => {
    resolve = yes;
    reject = no;
  });
  return { promise, resolve, reject };
};
let observers: {
  intersect: () => void;
  observe: ReturnType<typeof vi.fn>;
  options?: IntersectionObserverInit;
}[];
beforeEach(() => {
  vi.useFakeTimers();
  resetPagePace();
  observers = [];
  vi.stubGlobal(
    'IntersectionObserver',
    class {
      observe = vi.fn();
      unobserve = vi.fn();
      disconnect = vi.fn();
      constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
        observers.push({
          options,
          observe: this.observe,
          intersect: () =>
            callback(
              [{ isIntersecting: true } as IntersectionObserverEntry],
              this as unknown as IntersectionObserver
            ),
        });
      }
    }
  );
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it.each(['resolve', 'reject'] as const)(
  'ignores a retired load %s after reset while its replacement is loading',
  async (outcome) => {
    const old = deferred();
    const current = deferred();
    const load = vi.fn().mockReturnValueOnce(old.promise).mockReturnValue(current.promise);
    const { result, unmount } = renderHook(() =>
      useInfiniteScroll({ loading: false, hasMore: true, onLoadMore: load })
    );
    act(() => result.current.sentinelRef(document.createElement('div')));
    act(() => observers.at(-1)!.intersect());
    act(() => result.current.reset());
    act(() => observers.at(-1)!.intersect());
    expect(load).toHaveBeenCalledTimes(2);
    await act(async () =>
      outcome === 'resolve' ? old.resolve() : old.reject(new Error('retired'))
    );
    expect(result.current.isAutoLoading).toBe(true);
    act(() => vi.advanceTimersByTime(1000));
    act(() => observers.at(-1)!.intersect());
    expect(load).toHaveBeenCalledTimes(2);
    await act(async () => current.resolve());
    expect(result.current.isAutoLoading).toBe(false);
    act(() => vi.advanceTimersByTime(800));
    act(() => observers.at(-1)!.intersect());
    expect(load).toHaveBeenCalledTimes(3);
    unmount();
  }
);

it('retires a load when the observer root changes and cancels owned cooldowns on unmount', async () => {
  const old = deferred();
  const current = deferred();
  const load = vi.fn().mockReturnValueOnce(old.promise).mockReturnValue(current.promise);
  const { result, rerender, unmount } = renderHook(
    ({ root }) => useInfiniteScroll({ root, loading: false, hasMore: true, onLoadMore: load }),
    { initialProps: { root: document.createElement('div') } }
  );
  act(() => result.current.sentinelRef(document.createElement('div')));
  act(() => observers.at(-1)!.intersect());
  rerender({ root: document.createElement('div') });
  act(() => observers.at(-1)!.intersect());
  expect(load).toHaveBeenCalledTimes(2);
  await act(async () => old.resolve());
  expect(result.current.isAutoLoading).toBe(true);
  await act(async () => current.resolve());
  expect(vi.getTimerCount()).toBe(1);
  unmount();
  expect(vi.getTimerCount()).toBe(0);
});

it('recovers after a synchronous load failure using the same cooldown as rejected loads', async () => {
  const load = vi
    .fn()
    .mockImplementationOnce(() => {
      throw new Error('load failed');
    })
    .mockResolvedValue(undefined);
  const { result, unmount } = renderHook(() =>
    useInfiniteScroll({ loading: false, hasMore: true, onLoadMore: load })
  );
  act(() => result.current.sentinelRef(document.createElement('div')));
  await act(async () => observers.at(-1)!.intersect());
  expect(result.current.isAutoLoading).toBe(false);
  act(() => vi.advanceTimersByTime(800));
  await act(async () => observers.at(-1)!.intersect());
  expect(load).toHaveBeenCalledTimes(2);
  unmount();
});

describe('waiting between pages', () => {
  type Load = () => Promise<{ isError: boolean } | void>;
  /** A sentinel whose place in the page the test moves, as rows render above it. */
  const mount = (load: Load, hasMore = true) => {
    const sentinel = document.createElement('div');
    const place = { top: 1000 };
    sentinel.getBoundingClientRect = () => ({ top: place.top }) as DOMRect;
    const view = renderHook(
      (props: { loading: boolean; hasMore: boolean }) =>
        useInfiniteScroll({ ...props, onLoadMore: load }),
      { initialProps: { loading: false, hasMore } }
    );
    act(() => view.result.current.sentinelRef(sentinel));
    const intersect = () => act(async () => observers.at(-1)!.intersect());
    return { ...view, place, intersect };
  };

  it('loads the next page at once when the last one made the list longer', async () => {
    const load = vi.fn<Load>().mockResolvedValue({ isError: false });
    const { place, intersect } = mount(load);
    for (let page = 1; page <= 5; page += 1) {
      await intersect();
      expect(load).toHaveBeenCalledTimes(page);
      place.top += 500;
    }
  });

  it('checks the sentinel again as soon as a load settles', async () => {
    const pending = deferred();
    const { intersect } = mount(vi.fn<Load>().mockReturnValue(pending.promise));
    await intersect();
    const before = observers.at(-1)!.observe.mock.calls.length;
    await act(async () => pending.resolve());
    expect(observers.at(-1)!.observe.mock.calls.length).toBeGreaterThan(before);
  });

  it.each([
    ['rejects', () => Promise.reject(new Error('offline'))],
    ['resolves with a query error', () => Promise.resolve({ isError: true })],
  ] as const)('waits before retrying a load that %s, even if the page moved', async (_, fail) => {
    const load = vi.fn<Load>().mockImplementationOnce(fail).mockResolvedValue({ isError: false });
    const { place, intersect } = mount(load);
    await intersect();
    place.top += 100; // an error message above the list
    await intersect();
    act(() => vi.advanceTimersByTime(799));
    await intersect();
    expect(load).toHaveBeenCalledTimes(1);
    act(() => vi.advanceTimersByTime(1));
    await intersect();
    expect(load).toHaveBeenCalledTimes(2);
    // Recovered: no wait after the page that worked.
    place.top += 500;
    await intersect();
    expect(load).toHaveBeenCalledTimes(3);
  });

  it('waits after an empty page, so a run of them is not drained at once', async () => {
    const load = vi.fn<Load>().mockResolvedValue({ isError: false });
    const { intersect } = mount(load);
    for (let page = 1; page <= 3; page += 1) {
      await intersect();
      await intersect();
      expect(load).toHaveBeenCalledTimes(page);
      act(() => vi.advanceTimersByTime(800));
    }
  });

  it('keeps one page in flight however often the sentinel is seen', async () => {
    const pending = deferred();
    const load = vi.fn<Load>().mockReturnValue(pending.promise);
    const { place, intersect, rerender } = mount(load);
    await intersect();
    place.top += 500;
    await intersect();
    rerender({ loading: true, hasMore: true });
    await act(async () => pending.resolve());
    await intersect();
    expect(load).toHaveBeenCalledTimes(1);
    rerender({ loading: false, hasMore: true });
    await intersect();
    expect(load).toHaveBeenCalledTimes(2);
  });

  it('stops after a short last page', async () => {
    const load = vi.fn<Load>().mockResolvedValue({ isError: false });
    const { place, intersect, rerender } = mount(load);
    await intersect();
    place.top += 40;
    rerender({ loading: false, hasMore: false });
    await intersect();
    act(() => vi.advanceTimersByTime(5000));
    await intersect();
    expect(load).toHaveBeenCalledTimes(1);
  });

  it('does nothing more when the list unmounts during a load', async () => {
    const pending = deferred();
    const load = vi.fn<Load>().mockReturnValue(pending.promise);
    const { place, intersect, unmount } = mount(load);
    await intersect();
    unmount();
    place.top += 500;
    await act(async () => pending.resolve());
    await intersect();
    expect(vi.getTimerCount()).toBe(0);
    expect(load).toHaveBeenCalledTimes(1);
  });

  it('looks one screen ahead inside the app scroll surface', () => {
    const surface = document.createElement('main');
    const { result } = renderHook(
      () => useInfiniteScroll({ loading: false, hasMore: true, onLoadMore: async () => {} }),
      {
        wrapper: ({ children }) => (
          <AppScrollSurfaceProvider scrollElement={surface}>{children}</AppScrollSurfaceProvider>
        ),
      }
    );
    act(() => result.current.sentinelRef(document.createElement('div')));
    expect(observers.at(-1)!.options).toEqual({ root: surface, rootMargin: '100% 0px' });
  });
});

describe('pace of page starts', () => {
  /** The end of the list stays in view, as with the End key held; nothing else scrolls. */
  const hold = ({ reply = 30, grow = 500, isError = false } = {}) => {
    vi.stubGlobal(
      'IntersectionObserver',
      class {
        constructor(private callback: IntersectionObserverCallback) {}
        observe() {
          setTimeout(() =>
            this.callback(
              [{ isIntersecting: true } as IntersectionObserverEntry],
              this as unknown as IntersectionObserver
            )
          );
        }
        unobserve() {}
        disconnect() {}
      }
    );
    const starts: number[] = [];
    const flight = { now: 0, peak: 0 };
    let top = 1000;
    const sentinel = document.createElement('div');
    sentinel.getBoundingClientRect = () => ({ top }) as DOMRect;
    const view = renderHook(() =>
      useInfiniteScroll({
        loading: false,
        hasMore: true,
        onLoadMore: async () => {
          starts.push(performance.now());
          flight.peak = Math.max(flight.peak, ++flight.now);
          await new Promise((resolve) => setTimeout(resolve, reply));
          flight.now -= 1;
          top += grow;
          return { isError };
        },
      })
    );
    act(() => view.result.current.sentinelRef(sentinel));
    return { ...view, starts, flight };
  };
  const pass = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

  // Home reads scenes and films in parallel for one page once its picks run out.
  it.each([30, 60])(
    'keeps Home under the browse budget at two requests a page, %i ms replies',
    async (reply) => {
      const { starts, flight, unmount } = hold({ reply });
      await pass(180_000);
      const requests = starts.flatMap((at) => [at, at]);
      const busiest = Math.max(
        ...starts.map((from) => requests.filter((at) => at >= from && at < from + 60_000).length)
      );
      // A quarter of the budget stays for the page's other requests.
      expect(busiest).toBeLessThanOrEqual(API_BUDGETS.browse.client * 0.75);
      expect(starts.at(-1)).toBeGreaterThan(starts[0] + 175_000);
      expect(flight.peak).toBe(1);
      unmount();
    }
  );

  it('measures the pace from start to start, so slow replies add no wait', async () => {
    const { starts, unmount } = hold({ reply: 700 });
    await pass(20_000);
    const gaps = starts.slice(1).map((at, index) => at - starts[index]);
    expect(gaps.length).toBeGreaterThan(20);
    expect(Math.max(...gaps)).toBeLessThan(710);
    unmount();
  });

  it('loads a burst at once, then goes on by itself after the wait', async () => {
    const { starts, unmount } = hold();
    await pass(599);
    expect(starts).toHaveLength(10);
    await pass(60);
    expect(starts).toHaveLength(11);
    unmount();
  });

  it('shares the pace between lists, as they share the budget', async () => {
    const first = hold();
    await pass(599);
    first.unmount();
    const second = hold();
    await pass(300);
    expect(first.starts.length + second.starts.length).toBeLessThanOrEqual(11);
    second.unmount();
  });

  it.each([
    ['empty', { grow: 0 }],
    ['failed', { isError: true }],
  ])('leaves the 800 ms wait after an %s page as it was', async (_, options) => {
    const { starts, unmount } = hold(options);
    await pass(8000);
    const gaps = starts.slice(1).map((at, index) => at - starts[index]);
    expect(gaps.length).toBeGreaterThan(5);
    for (const gap of gaps) expect(gap).toBeGreaterThanOrEqual(830);
    for (const gap of gaps) expect(gap).toBeLessThan(840);
    unmount();
  });

  it('starts nothing after unmounting during the wait', async () => {
    const { starts, unmount } = hold();
    await pass(500);
    expect(starts).toHaveLength(10);
    unmount();
    await pass(5000);
    expect(starts).toHaveLength(10);
    expect(vi.getTimerCount()).toBe(0);
  });
});
