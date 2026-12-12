import React, { useEffect, useRef, useState } from 'react';
import { MagnifyingGlassMinusIcon, MagnifyingGlassPlusIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';

type Point = { x: number; y: number };
type View = Point & { scale: number };
type Contact = React.PointerEvent<HTMLDivElement>;
type Props = {
  src: string;
  title: string;
  cached: boolean;
  onPage?: (step: number) => void;
  onDismiss: () => void;
};

const fit: View = { x: 0, y: 0, scale: 1 };
const distance = (a: Point, b: Point) => Math.hypot(a.x - b.x, a.y - b.y);
const midpoint = (a: Point, b: Point) => ({ x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 });
const clampPan = (offset: number, size: number, viewport: number) => {
  const limit = Math.max(0, (size - viewport) / 2);
  return Math.max(-limit, Math.min(limit, offset));
};

// The grid keys this component by photo, so a page change drops every contact and zoom.
export default function AlbumPhoto({ src, title, cached, onPage, onDismiss }: Props) {
  const image = useRef<HTMLImageElement>(null);
  const pointers = useRef(new Map<number, Point>());
  const gesture = useRef<{ origin: Point; at: number; pinch: boolean } | null>(null);
  const tap = useRef<{ point: Point; at: number } | null>(null);
  const [view, setView] = useState(fit);
  const [dragging, setDragging] = useState(false);

  useEffect(() => {
    const reset = () => {
      pointers.current.clear();
      gesture.current = null;
      tap.current = null;
      setView(fit);
      setDragging(false);
    };
    window.addEventListener('resize', reset);
    return () => window.removeEventListener('resize', reset);
  }, []);

  // Center-relative coordinates keep the same point of the photograph under the fingers.
  function transform(from: Point, to: Point, ratio: number) {
    const photo = image.current;
    const stage = photo?.parentElement;
    if (!photo || !stage) return;
    const width = photo.offsetWidth;
    const height = photo.offsetHeight;
    const box = stage.getBoundingClientRect();
    setView((previous) => {
      const scale = Math.min(5, Math.max(1, previous.scale * ratio));
      if (scale === 1) return fit;
      const factor = scale / previous.scale;
      const cx = box.left + box.width / 2;
      const cy = box.top + box.height / 2;
      return {
        scale,
        x: clampPan(to.x - cx - (from.x - cx - previous.x) * factor, width * scale, box.width),
        y: clampPan(to.y - cy - (from.y - cy - previous.y) * factor, height * scale, box.height),
      };
    });
  }

  function start(event: Contact) {
    const active = pointers.current;
    if (event.button !== 0 || active.size >= 2) return;
    event.currentTarget.setPointerCapture?.(event.pointerId);
    const point = { x: event.clientX, y: event.clientY };
    active.set(event.pointerId, point);
    setDragging(true);
    if (active.size === 1) {
      gesture.current = { origin: point, at: event.timeStamp, pinch: false };
    } else if (gesture.current) {
      gesture.current.pinch = true;
      tap.current = null;
      setView((previous) => (previous.scale === 1 ? fit : previous));
    }
  }

  function move(event: Contact) {
    const active = pointers.current;
    const before = active.get(event.pointerId);
    const session = gesture.current;
    if (!before || !session) return;
    const point = { x: event.clientX, y: event.clientY };
    active.set(event.pointerId, point);
    const other = Array.from(active.values()).find((p) => p !== point);
    if (other) {
      transform(
        midpoint(other, before),
        midpoint(other, point),
        distance(other, point) / Math.max(1, distance(other, before))
      );
    } else if (view.scale > 1 || session.pinch) {
      transform(before, point, 1);
    } else {
      const x = point.x - session.origin.x;
      const y = point.y - session.origin.y;
      setView(
        Math.abs(x) > Math.abs(y) ? { ...fit, x: onPage ? x : 0 } : { ...fit, y: Math.max(0, y) }
      );
    }
  }

  function end(event: Contact) {
    const active = pointers.current;
    if (!active.delete(event.pointerId) || active.size) return;
    setDragging(false);
    const session = gesture.current;
    gesture.current = null;
    if (!session) return;
    if (view.scale === 1) setView(fit);
    // Lifting either finger after a pinch must never page, even at minimum scale.
    if (event.type !== 'pointerup' || session.pinch) {
      tap.current = null;
      return;
    }
    const point = { x: event.clientX, y: event.clientY };
    const dx = point.x - session.origin.x;
    const dy = point.y - session.origin.y;
    const previous = tap.current;
    tap.current = null;
    if (Math.hypot(dx, dy) < 10 && event.timeStamp - session.at < 300) {
      if (previous && event.timeStamp - previous.at < 340 && distance(previous.point, point) < 36) {
        if (view.scale > 1) setView(fit);
        else transform(point, point, 2.5);
      } else {
        tap.current = { point, at: event.timeStamp };
      }
    } else if (view.scale === 1) {
      if (Math.abs(dx) >= 48 && Math.abs(dx) > 1.3 * Math.abs(dy)) {
        const rtl = getComputedStyle(event.currentTarget).direction === 'rtl';
        onPage?.(dx < 0 !== rtl ? 1 : -1);
      } else if (dy > 100 && dy > 1.5 * Math.abs(dx)) {
        onDismiss();
      }
    }
  }

  const zoomed = view.scale > 1;
  const Icon = zoomed ? MagnifyingGlassMinusIcon : MagnifyingGlassPlusIcon;
  return (
    <>
      <div
        className="absolute inset-0 flex touch-none select-none items-center justify-center overflow-hidden"
        onPointerDown={start}
        onPointerMove={move}
        onPointerUp={end}
        onPointerCancel={end}
        onLostPointerCapture={end}
      >
        <img
          ref={image}
          src={src}
          alt={title}
          draggable={false}
          className="max-h-full max-w-full object-contain motion-safe:transition-transform motion-safe:duration-150"
          style={{
            transform: `translate3d(${view.x}px, ${view.y}px, 0) scale(${view.scale})`,
            transition: dragging ? 'none' : undefined,
          }}
        />
      </div>
      {cached && (
        <p
          role="status"
          className="pointer-events-none absolute bottom-2 max-w-[65%] rounded bg-noir-900/90 p-2 text-sm text-amber-200"
        >
          {t`Original unavailable · showing the cached thumbnail`}
        </p>
      )}
      <button
        type="button"
        aria-label={t`Zoom`}
        aria-pressed={zoomed}
        className="absolute bottom-2 end-2 flex min-h-[44px] min-w-[44px] items-center justify-center gap-1 rounded-full bg-noir-900/90 px-2 text-xs tabular-nums text-pearl-100 hover:bg-noir-800 sm:end-4"
        onClick={() => setView(zoomed ? fit : { ...fit, scale: 2.5 })}
      >
        <Icon className="h-5 w-5" />
        {zoomed && <span>{Math.round(view.scale * 100)}%</span>}
      </button>
    </>
  );
}
