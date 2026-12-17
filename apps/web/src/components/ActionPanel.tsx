import { CardAction, type Action } from './CardAction';
import React, { useLayoutEffect, useRef } from 'react';
import { createPortal } from 'react-dom';
import { t } from '@lingui/core/macro';
import { XMarkIcon } from '@heroicons/react/24/outline';

type NoticeProps = { notice: string; dismiss: (text: string) => void };

export default function ActionPanel(
  props: NoticeProps | React.ComponentProps<typeof ActionDialog>
) {
  return 'notice' in props ? <CardNotice {...props} /> : <ActionDialog {...props} />;
}

function ActionDialog({
  anchor,
  title,
  children,
  actions,
  count,
  close,
}: {
  anchor: React.RefObject<HTMLButtonElement | null>;
  title: string;
  children: React.ReactNode;
  count?: number;
  actions?: Action[];
  close: (notice?: string) => void;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  useLayoutEffect(() => {
    const panel = ref.current!;
    const button = anchor.current!;
    const place = () => {
      if (window.innerWidth < 640) {
        panel.style.removeProperty('left');
        panel.style.removeProperty('top');
        return;
      }
      const box = button.getBoundingClientRect();
      const { offsetWidth: w, offsetHeight: h } = panel;
      panel.style.left = Math.max(8, Math.min(innerWidth - w - 8, box.right - w)) + 'px';
      panel.style.top =
        Math.max(
          8,
          Math.min(
            innerHeight - h - 8,
            box.bottom + h + 8 <= innerHeight ? box.bottom : box.top - h
          )
        ) + 'px';
    };
    if (panel.showModal) panel.showModal();
    else panel.open = true;
    place();
    const observer = typeof ResizeObserver === 'function' ? new ResizeObserver(place) : null;
    observer?.observe(panel);
    window.addEventListener('resize', place);
    const overflow = document.body.style.overflow;
    document.body.style.overflow = 'hidden';
    return () => {
      observer?.disconnect();
      window.removeEventListener('resize', place);
      document.body.style.overflow = overflow;
      panel.close?.();
      button.focus({ preventScroll: true });
    };
  }, [anchor]);
  return createPortal(
    <dialog
      ref={ref}
      aria-label={title}
      onCancel={() => close()}
      onKeyDown={(e) => {
        e.stopPropagation();
        if (e.key === 'Escape') {
          e.preventDefault();
          close();
        }
        if (['ArrowDown', 'ArrowUp'].includes(e.key)) {
          e.preventDefault();
          const buttons = Array.from(
            e.currentTarget.querySelectorAll('button:enabled, a[href]')
          ) as HTMLElement[];
          const i = buttons.indexOf(document.activeElement as HTMLElement);
          buttons[
            (i + (e.key === 'ArrowDown' ? 1 : -1) + buttons.length) % buttons.length
          ]?.focus();
        }
      }}
      onClick={(e) => {
        e.stopPropagation();
        if (e.target === e.currentTarget) close();
      }}
      style={{ maxHeight: '80dvh' }}
      className={`fixed m-0 max-w-full left-0 top-auto bottom-0 w-full rounded-t-2xl sm:bottom-auto ${count && count > 6 ? 'sm:w-[32rem]' : 'sm:w-72'} sm:rounded-xl overflow-y-auto border border-noir-700 bg-noir-850 p-0 text-pearl-100 shadow-2xl`}
    >
      <div className="p-2" style={{ paddingBottom: 'max(8px, env(safe-area-inset-bottom))' }}>
        <div className="flex items-center justify-between gap-2 border-b border-noir-700 ps-3">
          <strong className="truncate text-sm" dir="auto">
            {title}
          </strong>
          {count !== undefined && (
            <span
              aria-hidden="true"
              className="me-auto rounded-full bg-noir-700 px-2 text-xs tabular-nums text-pearl-200"
            >
              {count}
            </span>
          )}
          <button
            type="button"
            onClick={() => close()}
            aria-label={t`Close`}
            className="shrink-0 rounded-lg p-3 hover:bg-noir-700"
          >
            <XMarkIcon className="h-5 w-5" />
          </button>
        </div>
        {actions?.map((action) => (
          <CardAction key={action.label} {...action} close={close} />
        ))}
        {children}
      </div>
    </dialog>,
    document.body
  );
}

function CardNotice({ notice, dismiss }: NoticeProps) {
  React.useEffect(() => {
    const id = setTimeout(() => dismiss(''), 3000);
    return () => clearTimeout(id);
  }, [notice, dismiss]);
  return createPortal(
    <div
      role="status"
      className="fixed top-4 start-4 z-50 rounded-lg bg-noir-800 px-4 py-3 text-sm text-pearl-100 shadow-xl"
    >
      {notice}
    </div>,
    document.body
  );
}
