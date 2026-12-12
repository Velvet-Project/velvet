import React, { useLayoutEffect, useRef } from 'react';
import { createPortal } from 'react-dom';

// Keep the poster as the hit target. An expanded video must never start
// intercepting pointer events meant for the next card or the scrubber.
export default function FilmQuickPreview({ children }: { children: React.ReactNode }) {
  const anchor = useRef<HTMLSpanElement>(null);
  const panel = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const element = panel.current;
    const slot = anchor.current;
    if (!element || !slot) return;
    function place() {
      if (!element || !slot) return;
      const rect = slot.getBoundingClientRect();
      const viewport = document.documentElement.clientWidth;
      const height = window.innerHeight;
      const width = Math.min(
        384,
        Math.max(288, rect.width * 2.25),
        viewport - 24,
        ((height - 24) * 16) / 9
      );
      const visible =
        width > 0 &&
        rect.width > 0 &&
        rect.bottom > 0 &&
        rect.top < height &&
        rect.right > 0 &&
        rect.left < viewport;
      element.hidden = !visible;
      if (!visible) return;
      element.style.width = width + 'px';
      element.style.left =
        Math.max(12, Math.min(viewport - width - 12, rect.left + (rect.width - width) / 2)) + 'px';
      element.style.top =
        Math.max(
          12,
          Math.min(height - (width * 9) / 16 - 12, rect.top + (rect.height - (width * 9) / 16) / 2)
        ) + 'px';
    }
    place();
    window.addEventListener('resize', place);
    window.addEventListener('scroll', place, true);
    return () => {
      window.removeEventListener('resize', place);
      window.removeEventListener('scroll', place, true);
    };
  }, []);
  return (
    <>
      <span ref={anchor} className="absolute inset-0" />
      {createPortal(
        <div
          ref={panel}
          data-testid="film-quick-preview"
          aria-hidden="true"
          className="pointer-events-none fixed z-40 aspect-video overflow-hidden rounded-lg opacity-0 shadow-2xl ring-1 ring-white/20 transition-opacity has-[video.opacity-100]:opacity-100 motion-reduce:transition-none [&_video:not([data-preview-eye])]:object-contain has-[video.opacity-100]:bg-black"
        >
          {children}
        </div>,
        document.body
      )}
    </>
  );
}
