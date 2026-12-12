// Cards share the viewport and only need the first intersection.
const pending = new Map<Element, () => void>();
let observer: IntersectionObserver | undefined;

function remove(element: Element) {
  if (!pending.delete(element)) return;
  observer?.unobserve(element);
  if (!pending.size) {
    observer?.disconnect();
    observer = undefined;
  }
}

export function observeArtwork(element: Element, visible: () => void) {
  if (typeof IntersectionObserver === 'undefined') {
    visible();
    return;
  }
  observer ??= new IntersectionObserver((entries) => {
    for (const entry of entries) {
      if (!entry.isIntersecting) continue;
      const notify = pending.get(entry.target);
      remove(entry.target);
      notify?.();
    }
  });
  pending.set(element, visible);
  observer.observe(element);
  return () => remove(element);
}
