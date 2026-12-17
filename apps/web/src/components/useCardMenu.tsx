import { ActionPanel, CardAction, type Action } from './CardAction';
import React, { Suspense, useRef, useState } from 'react';
import { t } from '@lingui/core/macro';

export interface MenuProps {
  title: string;
  actions?: Action[];
  preload?: () => Promise<unknown>;
  children?: (close: () => void) => React.ReactNode;
  className?: string;
}

export function useCardMenu() {
  const ref = useRef<HTMLButtonElement | null>(null);
  const [active, setActive] = useState<string | null>(null);
  const [notice, setNotice] = useState('');
  React.useEffect(() => {
    if (!notice) return;
    const id = setTimeout(() => setNotice(''), 3000);
    return () => clearTimeout(id);
  }, [notice]);
  const close = (text?: string) => {
    setNotice(typeof text === 'string' ? text : '');
    setActive(null);
  };
  function render(
    id: string,
    { title, actions, preload, children, className = 'absolute end-1 bottom-1' }: MenuProps
  ) {
    const open = active === id;
    const warm = () => {
      void Promise.allSettled([import('./ActionPanel'), preload?.()]);
    };
    return (
      <>
        <button
          type="button"
          aria-label={t`More actions for ${title}`}
          onPointerEnter={warm}
          onFocus={warm}
          aria-haspopup="dialog"
          aria-expanded={open}
          className={`card-more z-10 flex h-11 w-11 items-center justify-center rounded-full text-pearl-400 hover:text-pearl-100 focus-visible:ring-2 focus-visible:ring-crimson-400 ${className}`}
          onClick={(e) => {
            e.stopPropagation();
            e.preventDefault();
            ref.current = e.currentTarget;
            setActive(id);
          }}
        />
        {notice && (
          <div
            role="status"
            className="fixed top-4 start-4 z-50 rounded-lg bg-noir-800 px-4 py-3 text-sm text-pearl-100 shadow-xl"
          >
            {notice}
          </div>
        )}
        {open && (
          <Suspense fallback={null}>
            <ActionPanel anchor={ref} title={title} close={close}>
              {actions?.map((action) => (
                <CardAction key={action.label} {...action} close={close} />
              ))}
              {children?.(close)}
            </ActionPanel>
          </Suspense>
        )}
      </>
    );
  }
  return { active, render };
}
