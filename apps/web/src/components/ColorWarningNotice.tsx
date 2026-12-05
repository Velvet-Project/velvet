import React, { useState } from 'react';
import { t } from '@lingui/core/macro';

/**
 * Says the plan's colors can't be shown correctly here. The viewer can dismiss it for this
 * playback; the player's menu still offers a converted plan.
 */
const ColorWarningNotice: React.FC = () => {
  const [dismissed, setDismissed] = useState(false);
  if (dismissed) return null;
  return (
    <div
      data-testid="video-color-warning"
      className="pointer-events-none absolute start-4 top-4 z-10 flex max-w-[80%] items-start gap-2 rounded-md bg-noir-950/80 py-2 pe-1 ps-3 text-sm font-medium text-pearl-50"
    >
      <p className="py-0.5">{t`This video's colors can't be shown correctly on this device.`}</p>
      <button
        type="button"
        onClick={() => setDismissed(true)}
        aria-label={t`Dismiss color warning`}
        className="pointer-events-auto -my-1 flex h-8 w-8 shrink-0 items-center justify-center rounded-md text-pearl-300 hover:bg-white/10 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
      >
        <svg aria-hidden="true" viewBox="0 0 20 20" className="h-4 w-4 fill-current">
          <path d="M5.28 4.22a.75.75 0 0 0-1.06 1.06L8.94 10l-4.72 4.72a.75.75 0 1 0 1.06 1.06L10 11.06l4.72 4.72a.75.75 0 1 0 1.06-1.06L11.06 10l4.72-4.72a.75.75 0 0 0-1.06-1.06L10 8.94 5.28 4.22Z" />
        </svg>
      </button>
    </div>
  );
};

export default ColorWarningNotice;
