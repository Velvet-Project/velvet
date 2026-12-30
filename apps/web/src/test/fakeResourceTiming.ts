import { vi } from 'vitest';

type Listener = (list: { getEntries: () => unknown[] }) => void;

/** Stands in for the browser's resource timing. Undone by vi.unstubAllGlobals(). */
export function fakeResourceTiming() {
  const listeners = new Set<Listener>();
  const before: unknown[] = [];
  vi.stubGlobal(
    'PerformanceObserver',
    class {
      private readonly listener: Listener;
      constructor(listener: Listener) {
        this.listener = listener;
      }
      observe({ buffered }: { buffered?: boolean }) {
        listeners.add(this.listener);
        if (buffered && before.length) this.listener({ getEntries: () => before });
      }
      disconnect() {
        listeners.delete(this.listener);
      }
    }
  );
  return {
    listeners,
    /** A piece of a session that took `ms` to arrive after a `wait`, ending `ago` ms before now. */
    piece: (
      session: string,
      {
        mbit = 8,
        ms = 1_000,
        ago = 0,
        wait = 10,
        ...entry
      }: Record<string, number> & { mbit?: number } = {}
    ) => {
      const responseEnd = performance.now() - ago;
      const told = {
        name: `https://velvet.test/api/v1/playback-sessions/${session}/resources/piece`,
        transferSize: (mbit * 1_000_000 * (ms / 1_000)) / 8,
        requestStart: responseEnd - ms - wait,
        responseStart: responseEnd - ms,
        responseEnd,
        ...entry,
      };
      before.push(told);
      for (const listener of listeners) listener({ getEntries: () => [told] });
    },
  };
}
