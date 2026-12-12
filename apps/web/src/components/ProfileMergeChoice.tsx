import React, { useState } from 'react';
import { t } from '@lingui/core/macro';

type Keep = 'this' | 'other';

export default function ProfileMergeChoice({
  currentName,
  resultName,
  disabled,
  pending,
  onConfirm,
}: {
  currentName: string;
  resultName: string;
  disabled?: boolean;
  pending: boolean;
  onConfirm: (keep: Keep) => void;
}) {
  const [keep, setKeep] = useState<Keep | null>(null);
  const button =
    'min-h-[44px] max-w-full break-words rounded-md border border-noir-600 px-3 text-sm text-pearl-100 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50';
  return (
    <div className="flex flex-wrap gap-2">
      {keep ? (
        <>
          <p role="status" className="w-full break-words text-sm text-pearl-200">
            {keep === 'this'
              ? t`Merge the search result (${resultName}) into the current profile (${currentName})?`
              : t`Merge the current profile (${currentName}) into the search result (${resultName})?`}
          </p>
          <button
            type="button"
            className="min-h-[44px] rounded-md bg-crimson-600 px-3 text-sm text-pearl-50 hover:bg-crimson-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50"
            disabled={pending || disabled}
            onClick={() => onConfirm(keep)}
          >
            {pending ? t`Merging…` : t`Confirm merge`}
          </button>
          <button
            type="button"
            className={button}
            disabled={pending}
            onClick={() => setKeep(null)}
          >{t`Cancel`}</button>
        </>
      ) : (
        <>
          <button
            type="button"
            className={button}
            disabled={pending || disabled}
            onClick={() => setKeep('this')}
          >{t`Keep current profile (${currentName})`}</button>
          <button
            type="button"
            className={button}
            disabled={pending || disabled}
            onClick={() => setKeep('other')}
          >{t`Keep search result (${resultName})`}</button>
        </>
      )}
    </div>
  );
}
