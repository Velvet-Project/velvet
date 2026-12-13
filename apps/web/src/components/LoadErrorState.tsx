import React from 'react';
import { t } from '@lingui/core/macro';

interface LoadErrorStateProps {
  title: string;
  description?: string;
  retryLabel?: string;
  retryAt?: number;
  onRetry: () => void;
  /** Optional way out next to retry, such as a link back to the list. */
  secondaryAction?: React.ReactNode;
}

const LoadErrorState: React.FC<LoadErrorStateProps> = ({
  title,
  description,
  retryLabel,
  retryAt,
  onRetry,
  secondaryAction,
}) => {
  const [, refresh] = React.useReducer((n: number) => n + 1, 0);
  React.useEffect(() => {
    if (!retryAt || retryAt <= Date.now()) return;
    const timer = window.setTimeout(refresh, retryAt - Date.now());
    return () => window.clearTimeout(timer);
  }, [retryAt]);
  // Defaults resolve at render so they follow the active locale.
  const body = description ?? t`Check your connection and try again.`;
  return (
    <div
      role="alert"
      aria-live="assertive"
      className="flex flex-col items-center gap-4 py-12 text-center"
    >
      <div className="text-crimson-400">{title}</div>
      {body ? <div className="text-sm text-pearl-400">{body}</div> : null}
      <div className="flex flex-wrap items-center justify-center gap-3">
        <button
          type="button"
          disabled={Boolean(retryAt && retryAt > Date.now())}
          onClick={onRetry}
          className="min-h-11 rounded-lg bg-crimson-600 px-4 py-2 text-sm font-medium text-pearl-50 transition-colors duration-150 hover:bg-crimson-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-500 focus-visible:ring-offset-2 focus-visible:ring-offset-noir-950"
        >
          {retryLabel ?? t`Try Again`}
        </button>
        {secondaryAction}
      </div>
    </div>
  );
};

export default React.memo(LoadErrorState);
