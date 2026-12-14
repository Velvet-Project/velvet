import React from 'react';
import { t } from '@lingui/core/macro';

export const PluginReviewBadge = () => (
  <span className="ms-2 inline-flex whitespace-nowrap rounded-full bg-amber-400/10 px-2 py-0.5 text-xs font-medium text-amber-200">
    {t`In review`}
  </span>
);

export const PrivatePluginBadge = () => (
  <span className="ms-2 inline-flex whitespace-nowrap rounded-full bg-noir-700 px-2 py-0.5 text-xs font-medium text-pearl-200">
    {t`Private`}
  </span>
);
