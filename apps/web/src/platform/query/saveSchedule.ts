// A save copies the whole cache on the main thread. The first change is saved almost at once,
// since a page cannot reliably save while it is being left; further ones are combined.
const SETTLE_MS = 50;
const SAVE_INTERVAL_MS = 250;

/** Combines save requests into one save at a time, at most one per interval. */
export const createSaveSchedule = (save: () => Promise<void>) => {
  let waiting: { done: Promise<void>; end: (result?: Promise<void>) => void } | undefined;
  let running: Promise<void> | undefined;
  let lastStart = -Infinity;

  const start = () => {
    let end!: (result?: Promise<void>) => void;
    const current = { done: new Promise<void>((resolve) => (end = resolve)), end };
    setTimeout(
      () =>
        void (async () => {
          await running?.catch(() => undefined);
          if (waiting !== current) return; // Cancelled.
          // Requests from here on, also those of the save itself, belong to the next one.
          waiting = undefined;
          lastStart = performance.now();
          end((running = save()));
        })(),
      Math.max(SETTLE_MS, lastStart + SAVE_INTERVAL_MS - performance.now())
    );
    return current;
  };

  return {
    /** Resolves when the combined save finished or was dropped. */
    request: (): Promise<void> => (waiting ??= start()).done,
    cancel: (): void => {
      waiting?.end();
      waiting = undefined;
    },
    /** Lets the next save start without waiting for the interval. */
    skipInterval: (): void => {
      lastStart = -Infinity;
    },
  };
};
