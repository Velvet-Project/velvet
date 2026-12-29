import { afterEach, expect, it, vi } from 'vitest';
import { linkAbortSignals } from '../linkAbortSignals';

function withoutAny() {
  vi.stubGlobal(
    'AbortSignal',
    class extends AbortSignal {
      // Simulate browsers without the static method.
    }
  );
  Object.defineProperty(AbortSignal, 'any', { value: undefined });
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it.each([0, 1])(
  'keeps the first abort reason from input %i without native composition',
  (index) => {
    const sources = [new AbortController(), new AbortController()];
    withoutAny();
    const link = linkAbortSignals(sources[0].signal, sources[1].signal);
    const reason = new Error('request cancelled');
    sources[index].abort(reason);
    sources[1 - index].abort();
    expect(link.signal.aborted).toBe(true);
    expect(link.signal.reason).toBe(reason);
    link.dispose();
  }
);

it('handles an already cancelled source and releases listeners on successful completion', () => {
  const first = new AbortController();
  const second = new AbortController();
  withoutAny();
  const remove = vi.spyOn(first.signal, 'removeEventListener');
  const link = linkAbortSignals(first.signal, second.signal);
  link.dispose();
  expect(remove).toHaveBeenCalledOnce();
  second.abort();
  expect(link.signal.aborted).toBe(false);
  expect(linkAbortSignals(first.signal, second.signal).signal.reason).toBe(second.signal.reason);
  first.abort();
  expect(linkAbortSignals(first.signal, second.signal).signal.reason).toBe(first.signal.reason);
});
