import { Link } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';
import { Suspense, useLayoutEffect, useRef, useState } from 'react';
import { ActionPanel } from './actionPanelChunk';

export default function useCardCast(
  cast: readonly { id: string; name: string }[],
  compact: boolean
) {
  const row = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const [count, setCount] = useState(Math.min(4, cast.length));
  const [open, setOpen] = useState(false);
  useLayoutEffect(() => {
    const el = row.current!;
    if (!el || !window.ResizeObserver) return;
    const observer = new ResizeObserver(() => {
      const available = el.clientWidth;
      const gap = parseFloat(getComputedStyle(el).columnGap) || 0;
      let width = 0;
      let fit = 0;
      if (!available) return;
      for (let i = 0; i < Math.min(4, cast.length); i++) {
        width += el.children[i].getBoundingClientRect().width + (i ? gap : 0);
        if (width > available) break;
        if (i === cast.length - 1 || width + gap + 40 <= available) fit = i + 1;
      }
      setCount(fit);
    });
    observer.observe(el);
    observer.observe(el.children[0]);
    return () => observer.disconnect();
  }, [cast, compact]);
  if (!compact || !cast.length) return null;
  const link = ({ id, name }: (typeof cast)[number], panel = false) => (
    <Link
      key={id}
      to="/performer/$id"
      params={{ id }}
      search={{}}
      dir="auto"
      className={
        panel
          ? 'flex min-h-11 min-w-0 items-center rounded-lg px-3 text-sm leading-5 text-pearl-200 hover:bg-noir-700 focus-visible:bg-noir-700 focus-visible:outline-offset-[-2px]'
          : 'shrink-0 whitespace-nowrap hover:text-crimson-300 hover:underline focus-visible:underline'
      }
      onClick={panel ? () => setOpen(false) : undefined}
    >
      {panel ? <bdi className="min-w-0 [overflow-wrap:anywhere]">{name}</bdi> : name}
    </Link>
  );
  return (
    <div
      ref={row}
      className="relative flex h-6 items-baseline gap-2 overflow-hidden text-xs leading-6 text-pearl-400"
    >
      {cast.slice(0, 4).map((person, i) =>
        i < count ? (
          link(person)
        ) : (
          <span
            key={person.id}
            aria-hidden="true"
            style={{ visibility: 'hidden' }}
            className="order-last shrink-0 whitespace-nowrap"
          >
            {person.name}
          </span>
        )
      )}
      {(count < cast.length || open) && (
        <button
          ref={trigger}
          type="button"
          aria-haspopup="dialog"
          aria-expanded={open}
          aria-label={t`Performers` + ' +' + (cast.length - count)}
          className="min-w-6 shrink-0 rounded-sm text-crimson-300 hover:underline focus-visible:outline focus-visible:-outline-offset-2"
          onClick={() => setOpen(true)}
        >
          +{cast.length - count}
        </button>
      )}
      {open && (
        <Suspense fallback={null}>
          <ActionPanel
            anchor={trigger}
            title={t`Performers`}
            count={cast.length}
            close={() => setOpen(false)}
          >
            <div
              className={`mt-1 grid max-h-[min(56dvh,22rem)] overflow-y-auto overscroll-contain ${cast.length > 6 ? 'sm:grid-cols-2 sm:gap-x-2' : ''}`}
            >
              {cast.map((person) => link(person, true))}
            </div>
          </ActionPanel>
        </Suspense>
      )}
    </div>
  );
}
