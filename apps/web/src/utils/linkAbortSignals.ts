// Keep cancellation working in browsers without AbortSignal.any. Release
// fallback listeners when the request settles, even on long-lived accounts.
export function linkAbortSignals(first: AbortSignal, second?: AbortSignal) {
  if (!second || first === second || first.aborted) return { signal: first, dispose: noop };
  if (second.aborted) return { signal: second, dispose: noop };
  if (typeof AbortSignal.any === 'function')
    return { signal: AbortSignal.any([first, second]), dispose: noop };

  const controller = new AbortController();
  const dispose = () => {
    first.removeEventListener('abort', cancel);
    second.removeEventListener('abort', cancel);
  };
  const cancel = () => {
    dispose();
    controller.abort(first.aborted ? first.reason : second.reason);
  };
  first.addEventListener('abort', cancel);
  second.addEventListener('abort', cancel);
  return { signal: controller.signal, dispose };
}

function noop() {}
