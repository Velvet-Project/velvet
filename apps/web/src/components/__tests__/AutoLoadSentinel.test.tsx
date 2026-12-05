import React from 'react';
import { act, render } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { AppScrollSurfaceProvider } from '../../app/context/AppScrollSurfaceProvider';
import AutoLoadSentinel from '../AutoLoadSentinel';

class ControlledIntersectionObserver {
  static instances: ControlledIntersectionObserver[] = [];
  readonly targets = new Set<Element>();
  constructor(
    readonly callback: IntersectionObserverCallback,
    readonly options: IntersectionObserverInit = {}
  ) {
    ControlledIntersectionObserver.instances.push(this);
  }
  observe(target: Element) {
    this.targets.add(target);
  }
  unobserve(target: Element) {
    this.targets.delete(target);
  }
  disconnect() {
    this.targets.clear();
  }
  takeRecords() {
    return [];
  }
  intersect() {
    this.callback(
      [...this.targets].map(
        (target) => ({ isIntersecting: true, target }) as IntersectionObserverEntry
      ),
      this as unknown as IntersectionObserver
    );
  }
}

const latestObserver = () => ControlledIntersectionObserver.instances.at(-1)!;

describe('AutoLoadSentinel', () => {
  beforeEach(() => {
    ControlledIntersectionObserver.instances = [];
    vi.stubGlobal('IntersectionObserver', ControlledIntersectionObserver);
  });
  afterEach(() => vi.unstubAllGlobals());

  it('loads the next page a screen before the end of the app scroll surface', async () => {
    const surface = document.createElement('main');
    const onLoadMore = vi.fn(async () => undefined);
    render(
      <AppScrollSurfaceProvider scrollElement={surface}>
        <AutoLoadSentinel hasNextPage isFetchingNextPage={false} onLoadMore={onLoadMore} />
      </AppScrollSurfaceProvider>
    );

    const observer = latestObserver();
    expect(observer.options.root).toBe(surface);
    expect(observer.options.rootMargin).toBe('100% 0px');
    await act(async () => observer.intersect());
    expect(onLoadMore).toHaveBeenCalledTimes(1);
  });

  it('waits while a page is loading', async () => {
    const onLoadMore = vi.fn(async () => undefined);
    render(<AutoLoadSentinel hasNextPage isFetchingNextPage onLoadMore={onLoadMore} />);
    await act(async () => latestObserver().intersect());
    expect(onLoadMore).not.toHaveBeenCalled();
  });

  it('stops loading on scroll after a failed page', async () => {
    const onLoadMore = vi.fn(async () => undefined);
    render(
      <AutoLoadSentinel hasNextPage isFetchingNextPage={false} paused onLoadMore={onLoadMore} />
    );
    await act(async () => latestObserver().intersect());
    expect(onLoadMore).not.toHaveBeenCalled();
  });

  it('does nothing without an observer; the page button loads instead', () => {
    vi.stubGlobal('IntersectionObserver', undefined);
    const onLoadMore = vi.fn(async () => undefined);
    expect(() =>
      render(<AutoLoadSentinel hasNextPage isFetchingNextPage={false} onLoadMore={onLoadMore} />)
    ).not.toThrow();
    expect(onLoadMore).not.toHaveBeenCalled();
  });
});
