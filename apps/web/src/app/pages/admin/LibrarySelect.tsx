import React, { useEffect, useEffectEvent } from 'react';
import { t } from '@lingui/core/macro';

import type { VelvetLibrary } from '../../../platform/velvet/canonicalScenesSdk';

/** Picks the library a page works on. Velvet has one library, so it shows only for more. */
const LibrarySelect: React.FC<{
  libraries: readonly VelvetLibrary[] | undefined;
  value: string;
  onChange: (libraryId: string) => void;
  disabled?: boolean;
  className?: string;
}> = ({ libraries = [], value, onChange, disabled, className = '' }) => {
  // A deleted library must not stay selected, least of all while the picker is hidden.
  const firstId = libraries[0]?.id;
  const isGone = Boolean(value && firstId) && !libraries.some(({ id }) => id === value);
  const reset = useEffectEvent(() => {
    if (firstId) onChange(firstId);
  });
  useEffect(() => {
    if (isGone) reset();
  }, [isGone]);

  if (libraries.length <= 1) return null;
  return (
    <label className={`text-xs font-medium text-pearl-400 ${className}`}>
      {t`Library`}
      <select
        value={value}
        disabled={disabled}
        onChange={(event) => onChange(event.target.value)}
        className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
      >
        {libraries.map((library) => (
          <option key={library.id} value={library.id}>
            {library.name}
          </option>
        ))}
      </select>
    </label>
  );
};

export default LibrarySelect;
