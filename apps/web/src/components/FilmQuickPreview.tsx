import React, { useEffect, useRef, useState } from 'react';

type Frame = { width: number; left: number; top: number; height: number };

// Keep the original grid slot in flow. The same card, video, links and
// scrubber expand together, so crossing a poster edge doesn't stop playback.
export default function FilmQuickPreview({
  children,
  allowed,
}: {
  children: React.ReactNode;
  allowed: boolean;
}) {
  const [frame, setFrame] = useState<Frame | null>(null);
  const pointer = useRef<number | null>(null);
  const expanded = allowed ? frame : null;
  const close = () => setFrame(null);
  useEffect(() => {
    if (!frame) return;
    if (!allowed) {
      close();
      return;
    }
    window.addEventListener('resize', close);
    window.addEventListener('blur', close);
    document.addEventListener('visibilitychange', close);
    return () => {
      window.removeEventListener('resize', close);
      window.removeEventListener('blur', close);
      document.removeEventListener('visibilitychange', close);
    };
  }, [frame, allowed]);
  function expand(card: HTMLDivElement, ribbon = false) {
    if (frame || !allowed) return;
    const rect = card.getBoundingClientRect();
    const viewport = document.documentElement.clientWidth;
    const width = Math.min(420, Math.max(324, rect.width * 2.35), viewport - 24);
    if (rect.width <= 0 || width <= rect.width) return;
    const left =
      Math.max(12, Math.min(viewport - width - 12, rect.left + (rect.width - width) / 2)) -
      rect.left;
    const oldMedia = (rect.width - 2) * 1.5;
    const newMedia = ((width - 2) * 9) / 16;
    const delta = oldMedia - newMedia;
    // If the mouse arrived over the timeline, keep the ribbon underneath it.
    const y = pointer.current === null ? oldMedia / 2 : pointer.current - rect.top;
    const top =
      ribbon || y > oldMedia - 44 ? delta : Math.min(y - 1, Math.max(y - newMedia + 1, delta / 2));
    setFrame({ left, width, top, height: rect.height });
  }
  return (
    <div className="relative min-w-0" style={expanded ? { height: expanded.height } : undefined}>
      <div
        data-testid={expanded ? 'film-quick-preview' : undefined}
        className={
          expanded ? 'absolute z-30 rounded-lg shadow-2xl ring-1 ring-white/15' : undefined
        }
        style={
          expanded ? { width: expanded.width, top: expanded.top, left: expanded.left } : undefined
        }
        onPointerEnter={(e) => {
          if (e.pointerType === 'mouse') pointer.current = e.clientY;
        }}
        onPointerMoveCapture={(e) => {
          if (e.pointerType !== 'mouse') return;
          pointer.current = e.clientY;
          if (e.target instanceof HTMLInputElement && e.target.type === 'range')
            expand(e.currentTarget, true);
        }}
        onPlayingCapture={(e) => expand(e.currentTarget)}
        onPointerLeave={() => {
          pointer.current = null;
          close();
        }}
        onPointerCancel={close}
        onKeyDownCapture={(e) => {
          if (e.key === 'Escape') close();
        }}
        onBlur={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget)) close();
        }}
        data-film-expanded={expanded ? 'true' : undefined}
      >
        {children}
      </div>
    </div>
  );
}
