import { useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import { t } from '@lingui/core/macro';
import { ChevronLeftIcon, ChevronRightIcon } from '@heroicons/react/24/outline';

import { useAppLocale } from '../../../i18n/LinguiAppProvider';

const scrollSign = (rail: HTMLElement) => (getComputedStyle(rail).direction === 'rtl' ? -1 : 1);

const buttonClass =
  'absolute top-1/2 z-40 flex h-11 w-11 -translate-y-1/2 items-center justify-center rounded-md border border-noir-700 bg-noir-950/90 text-pearl-100 hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400';

export default function HomepageScrollRail({
  children,
  className,
}: {
  children: ReactNode;
  className: string;
}) {
  const { locale } = useAppLocale();
  const railRef = useRef<HTMLDivElement>(null);
  const [edge, setEdge] = useState<'fits' | 'start' | 'middle' | 'end'>('fits');

  const syncPosition = (rail: HTMLElement) => {
    const max = rail.scrollWidth - rail.clientWidth;
    // RTL starts at zero on the right and scrolls toward increasingly negative offsets.
    const offset = rail.scrollLeft * scrollSign(rail);
    setEdge(max <= 1 ? 'fits' : offset <= 1 ? 'start' : offset >= max - 1 ? 'end' : 'middle');
  };

  useLayoutEffect(() => {
    const rail = railRef.current;
    if (!rail) return;
    syncPosition(rail);
    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(() => syncPosition(rail));
    observer.observe(rail);
    for (const item of rail.children) observer.observe(item);
    return () => observer.disconnect();
  }, [children, locale]);

  const scrollPage = (step: number) => {
    const rail = railRef.current;
    if (rail) rail.scrollBy({ left: step * scrollSign(rail) * rail.clientWidth });
  };

  return (
    <div className="relative isolate">
      <div
        ref={railRef}
        className={`flex snap-x snap-proximity overflow-x-auto pb-2 ${className}`}
        onScroll={(event) => syncPosition(event.currentTarget)}
      >
        {children}
      </div>
      {(edge === 'middle' || edge === 'end') && (
        <button
          type="button"
          className={`${buttonClass} start-1`}
          aria-label={t`Previous`}
          onClick={() => scrollPage(-1)}
        >
          <ChevronLeftIcon className="h-5 w-5 rtl:-scale-x-100" aria-hidden="true" />
        </button>
      )}
      {(edge === 'middle' || edge === 'start') && (
        <button
          type="button"
          className={`${buttonClass} end-1`}
          aria-label={t`Next`}
          onClick={() => scrollPage(1)}
        >
          <ChevronRightIcon className="h-5 w-5 rtl:-scale-x-100" aria-hidden="true" />
        </button>
      )}
    </div>
  );
}
