import React, { useState } from 'react';
import { t } from '@lingui/core/macro';
export const ActionPanel = React.lazy(() => import('./ActionPanel'));

export interface Action {
  label: string;
  run: (event: React.MouseEvent<HTMLButtonElement>) => unknown;
  icon?: React.ElementType;
  success?: string;
  expanded?: boolean;
}

export function CardAction({
  label,
  run,
  icon: Icon,
  close,
  success,
  expanded,
}: Action & { close: (notice?: string) => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(false);
  return (
    <>
      <button
        type="button"
        disabled={busy}
        aria-busy={busy}
        aria-expanded={expanded}
        className="flex min-h-[44px] w-full items-center gap-3 rounded-lg px-3 py-2 text-start text-sm hover:bg-noir-700 focus-visible:bg-noir-700 disabled:opacity-50"
        onClick={async (e) => {
          e.stopPropagation();
          setBusy(true);
          setError(false);
          try {
            await run(e);
            close(success);
          } catch {
            setError(true);
          } finally {
            setBusy(false);
          }
        }}
      >
        {Icon && <Icon className="h-5 w-5 shrink-0 text-pearl-400" aria-hidden="true" />}
        <span className="truncate">{label}</span>
      </button>
      {error && (
        <p
          role="alert"
          className="px-3 text-sm text-red-400"
        >{t`Could not complete this action. Try again.`}</p>
      )}
    </>
  );
}
