import React, { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { plural, t } from '@lingui/core/macro';
import type {
  LibrarySourceContentType,
  SourceChoice,
  SourceSuggestion,
} from '../../../platform/admin/librarySourcesApi';
import {
  applySourceTypesMutation,
  sourceTypeReviewQuery,
} from '../../../platform/admin/librarySourcesQueries';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import AdminErrorNotice from './AdminErrorNotice';

const locationTypes = (): Record<LibrarySourceContentType, string> => ({
  mixed: t`Mixed`,
  scene: t`Scenes`,
  film: t`Films`,
  gallery: t`Galleries`,
});

export function LocationTypeLabel({ value }: { value: LibrarySourceContentType }) {
  return <>{locationTypes()[value]}</>;
}

export function LocationTypeSelect({
  label,
  value,
  onChange,
}: {
  label: string;
  value: LibrarySourceContentType;
  onChange: (value: LibrarySourceContentType) => void;
}) {
  return (
    <select
      aria-label={label}
      value={value}
      className="min-h-[44px] rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
      onChange={(event) => onChange(event.target.value as LibrarySourceContentType)}
    >
      {Object.entries(locationTypes()).map(([key, name]) => (
        <option key={key} value={key}>
          {name}
        </option>
      ))}
    </select>
  );
}

const button =
  'min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-45';

function Review({ libraryId, close }: { libraryId: string; close: (count?: number) => void }) {
  const review = useQuery(sourceTypeReviewQuery(libraryId));
  const [edits, setEdits] = useState<Record<string, Partial<SourceChoice>>>({});
  const apply = useAdminMutation(applySourceTypesMutation, {
    onSuccess: ({ updated }) => close(updated),
  });
  const choice = ({ sourceId, revision, contentType }: SourceSuggestion): SourceChoice => ({
    sourceId,
    revision,
    contentType,
    ...edits[sourceId],
  });
  const change = (id: string, patch: Partial<SourceChoice>) =>
    setEdits((prev) => ({ ...prev, [id]: { ...prev[id], ...patch } }));
  const items = (review.data ?? [])
    .map(choice)
    .filter((item) => item.contentType !== 'mixed' || item.enableVR);
  const count = items.length;
  const error = review.error ?? apply.error;
  return (
    <div className="space-y-3 rounded-lg border border-noir-700 p-4 text-sm text-pearl-300">
      <h3 className="font-medium text-pearl-100">{t`Review location types`}</h3>
      <p>{t`Suggestions use folder names. Choose Mixed to skip a type change. Counts include available videos without manual overrides. Copies can appear in more than one location.`}</p>
      {review.isPending && <p role="status">{t`Checking locations…`}</p>}
      {review.data?.length === 0 && <p>{t`No enabled mixed filesystem locations to review.`}</p>}
      <fieldset disabled={apply.isPending} className="min-w-0 divide-y divide-noir-700">
        {review.data?.map((row) => {
          const { sourceId, name, titleCount } = row;
          const selected = choice(row);
          return (
            <div key={sourceId} className="flex flex-wrap items-center justify-between gap-3 py-3">
              <div className="min-w-0">
                <div className="break-words font-medium text-pearl-100">{name}</div>
                <p className="break-all font-mono text-xs text-pearl-400">{row.locator}</p>
                <p className="text-xs">
                  {plural(titleCount, { one: '# eligible title', other: '# eligible titles' })}
                </p>
              </div>
              <div className="flex flex-wrap items-center gap-3">
                {row.suggestVR && selected.contentType !== 'gallery' && (
                  <label className="flex items-center gap-2">
                    <input
                      type="checkbox"
                      checked={!!selected.enableVR}
                      onChange={(event) => change(sourceId, { enableVR: event.target.checked })}
                    />
                    {t`Enable VR detection for ${name}`}
                  </label>
                )}
                <LocationTypeSelect
                  label={t`Type for ${name}`}
                  value={selected.contentType}
                  onChange={(contentType) =>
                    change(sourceId, {
                      contentType,
                      enableVR: contentType === 'gallery' ? false : selected.enableVR,
                    })
                  }
                />
              </div>
            </div>
          );
        })}
      </fieldset>
      {error && (
        <AdminErrorNotice
          summary={t`Review the locations again before applying changes.`}
          detail={error.message}
        />
      )}
      {count > 500 && <p role="alert">{t`Select up to 500 changes at once.`}</p>}
      <div className="flex flex-wrap gap-2">
        {error ? (
          <button
            type="button"
            className={button}
            onClick={() => {
              apply.reset();
              setEdits({});
              void review.refetch();
            }}
          >{t`Refresh review`}</button>
        ) : (
          <button
            type="button"
            disabled={!count || count > 500 || apply.isPending || review.isFetching}
            onClick={() => apply.mutate({ libraryId, items })}
            className="min-h-[44px] rounded-md bg-crimson-600 px-4 text-pearl-50 disabled:opacity-45"
          >
            {apply.isPending
              ? t`Applying…`
              : plural(count, { one: 'Apply to # location', other: 'Apply to # locations' })}
          </button>
        )}
        <button
          type="button"
          disabled={apply.isPending}
          className={button}
          onClick={() => close()}
        >{t`Cancel`}</button>
      </div>
    </div>
  );
}

export default function LocationTypeReview({
  libraryId,
  eligible,
}: {
  libraryId: string;
  eligible: boolean;
}) {
  const [open, setOpen] = useState(false);
  const [updated, setUpdated] = useState<number>();
  if (!eligible && !open && updated === undefined) return null;
  if (open)
    return (
      <Review
        libraryId={libraryId}
        close={(count) => {
          setUpdated(count);
          setOpen(false);
        }}
      />
    );
  return (
    <div className="flex flex-wrap items-center gap-3">
      {eligible && (
        <button
          className={button}
          type="button"
          onClick={() => setOpen(true)}
        >{t`Review location types`}</button>
      )}
      {updated !== undefined && (
        <span role="status" className="text-sm text-pearl-300">
          {plural(updated, { one: 'Updated # location', other: 'Updated # locations' })}
        </span>
      )}
    </div>
  );
}
