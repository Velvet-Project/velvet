import React, { useState } from 'react';
import { plural, t } from '@lingui/core/macro';
import { useQuery } from '@tanstack/react-query';

import { getFormattingLocale } from '../../../i18n/formattingLocale';
import type { OperationalJob } from '../../../platform/admin/jobsApi';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  libraryFingerprintsQuery,
  startLibraryFingerprintOperationMutation,
} from '../../../platform/admin/generatedAssetsQueries';

type FingerprintOperation = 'queue-missing' | 'retry-failed';

function failureLabel(reason: string) {
  switch (reason) {
    case 'media_damaged':
      return t`Decode error — check the source file`;
    case 'source_unavailable':
      return t`Source unavailable — check the storage connection`;
    case 'fingerprint_deferred_slow_seek':
      return t`Slow seek — retry deferred`;
    case 'software_generation_failed':
      return t`Software generation failed`;
    case 'media_decode_failed':
    case 'media_undecodable':
      return t`Unsupported or unreadable video`;
    default:
      return reason.replaceAll('_', ' ');
  }
}

const ACTIVE_OPERATION_STATUSES = new Set<string>(['queued', 'running', 'cancelling']);

const formatCount = (value: number): string => value.toLocaleString(getFormattingLocale());

const queuedCount = (job: OperationalJob): number | null => {
  const result = job.result as { queued?: unknown } | null;
  return result && typeof result.queued === 'number' ? result.queued : null;
};

const OperationProgress: React.FC<{ job: OperationalJob | null }> = ({ job }) => {
  if (!job) return null;
  let text: string;
  if (ACTIVE_OPERATION_STATUSES.has(job.status)) {
    const current = formatCount(job.progress.current);
    const total = formatCount(Math.max(job.progress.total, job.progress.current));
    text = t`In progress: ${current} of ${total} checked`;
  } else if (job.status === 'succeeded' && queuedCount(job) !== null) {
    const queued = queuedCount(job) ?? 0;
    text = plural(queued, { one: 'Last run queued # job.', other: 'Last run queued # jobs.' });
  } else {
    text = t`The last run did not finish. Start it again to continue.`;
  }
  return (
    <p className="mt-1 text-xs text-pearl-500" aria-live="polite">
      {text}
    </p>
  );
};

const LibraryFingerprintsAdmin: React.FC<{ libraryId: string }> = ({ libraryId }) => {
  const [confirming, setConfirming] = useState<FingerprintOperation | null>(null);
  const [reason, setReason] = useState<string>();
  const status = useQuery(libraryFingerprintsQuery(libraryId));
  const start = useAdminMutation(startLibraryFingerprintOperationMutation, {
    onSuccess: () => setConfirming(null),
  });
  const data = status.data;
  const queueActive = Boolean(
    data?.queueMissing && ACTIVE_OPERATION_STATUSES.has(data.queueMissing.status)
  );
  const retryActive = Boolean(
    data?.retryFailed && ACTIVE_OPERATION_STATUSES.has(data.retryFailed.status)
  );

  const eligible =
    data?.failedByReason.reduce(
      (sum, row) => sum + (!reason || reason === row.reason ? row.count - (row.deferred ?? 0) : 0),
      0
    ) ?? 0;
  const confirmText = (operation: FingerprintOperation): string =>
    operation === 'queue-missing'
      ? plural(data?.queueable ?? 0, {
          one: 'Queue a fingerprint job for # video that has none?',
          other: 'Queue fingerprint jobs for # videos that have none?',
        })
      : plural(eligible, {
          one: 'Requeue # failed fingerprint job, including canceled ones and ones past the automatic retry limit?',
          other:
            'Requeue # failed fingerprint jobs, including canceled ones and ones past the automatic retry limit?',
        });

  return (
    <section
      id="library-fingerprints"
      aria-labelledby="library-fingerprints-title"
      className="mt-5 rounded-lg border border-noir-700 bg-noir-900 p-4"
    >
      <h3 id="library-fingerprints-title" className="text-sm font-semibold text-pearl-100">
        {t`Fingerprints`}
      </h3>
      <p className="mt-1 max-w-3xl text-xs text-pearl-500">
        {t`Exact Stash-compatible pHash coverage for this library. Fingerprint jobs run in the background and resume after a restart.`}
      </p>
      {status.isPending ? (
        <p role="status" className="mt-3 text-sm text-pearl-500">
          {t`Loading fingerprint status…`}
        </p>
      ) : null}
      {status.isError ? (
        <div role="alert" className="mt-3 text-sm text-pearl-300">
          {t`Fingerprint status could not be loaded.`}
          <button
            type="button"
            onClick={() => void status.refetch()}
            className="ms-3 min-h-[44px] text-crimson-300 underline"
          >
            {t`Try again`}
          </button>
        </div>
      ) : null}
      {data ? (
        <>
          <dl className="mt-3 grid gap-x-6 gap-y-2 text-sm sm:grid-cols-3">
            {(
              [
                [t`With fingerprint`, data.withFingerprint],
                [t`Missing`, data.missing],
                [t`Queued`, data.queued],
                [t`Running`, data.running],
                [t`Failed`, data.failed],
                [t`Completed in the last 24 hours`, data.completedLast24Hours],
              ] as const
            ).map(([label, value]) => (
              <div key={label} className="flex justify-between gap-3 sm:block">
                <dt className="text-xs text-pearl-500">{label}</dt>
                <dd className="font-medium text-pearl-100">{formatCount(value)}</dd>
              </div>
            ))}
          </dl>
          {data.failedByReason.length ? (
            <div className="mt-3">
              <p className="text-xs font-medium text-pearl-400">{t`Failures by reason`}</p>
              <ul className="mt-1 space-y-1 text-xs text-pearl-400">
                {data.failedByReason.map((failure) => (
                  <li key={failure.reason} className="flex gap-3">
                    <span className="text-pearl-300" title={failure.reason}>
                      {failureLabel(failure.reason)}
                    </span>
                    <span>{formatCount(failure.count)}</span>
                    {failure.deferred !== undefined && (
                      <button
                        type="button"
                        className="min-h-11 text-crimson-300 disabled:opacity-50"
                        disabled={
                          failure.count <= failure.deferred ||
                          retryActive ||
                          start.isPending ||
                          !!confirming
                        }
                        onClick={() => {
                          setReason(failure.reason);
                          setConfirming('retry-failed');
                        }}
                      >
                        {t`Retry eligible`} ({failure.count - failure.deferred})
                      </button>
                    )}
                  </li>
                ))}
              </ul>
            </div>
          ) : null}
          <div className="mt-4 grid gap-4 sm:grid-cols-2">
            {(
              [
                [
                  'queue-missing',
                  t`Queue all missing`,
                  data.queueable,
                  queueActive,
                  data.queueMissing,
                ],
                ['retry-failed', t`Retry failed`, data.failed, retryActive, data.retryFailed],
              ] as const
            ).map(([operation, label, affected, active, job]) => (
              <div key={operation}>
                <button
                  type="button"
                  disabled={affected === 0 || active || start.isPending || confirming !== null}
                  onClick={() => {
                    setReason(undefined);
                    setConfirming(operation);
                  }}
                  className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-45"
                >
                  {label}
                </button>
                <OperationProgress job={job} />
              </div>
            ))}
          </div>
          {confirming ? (
            <div className="mt-3 flex flex-col gap-3 rounded-md border border-noir-700 bg-noir-850 px-3 py-3 sm:flex-row sm:items-center sm:justify-between">
              <p className="text-sm text-pearl-300">
                {confirming === 'retry-failed' && reason && (
                  <strong className="block">{failureLabel(reason)}</strong>
                )}
                {confirmText(confirming)}
              </p>
              {confirming === 'retry-failed' && (
                <p className="text-sm text-pearl-300">{t`Check unavailable or damaged sources first. Jobs still waiting after a slow seek will be skipped.`}</p>
              )}
              <div className="flex gap-2">
                <button
                  type="button"
                  disabled={start.isPending || (confirming === 'retry-failed' && eligible === 0)}
                  onClick={() => start.mutate({ libraryId, operation: confirming, reason })}
                  className="min-h-[44px] rounded-md bg-crimson-700 px-3 text-sm font-medium text-white hover:bg-crimson-600 disabled:opacity-50"
                >
                  {start.isPending ? t`Queueing…` : t`Confirm`}
                </button>
                <button
                  type="button"
                  disabled={start.isPending}
                  onClick={() => setConfirming(null)}
                  className="min-h-[44px] rounded-md px-3 text-sm text-pearl-400 hover:bg-noir-800 hover:text-pearl-200"
                >
                  {t`Cancel`}
                </button>
              </div>
            </div>
          ) : null}
        </>
      ) : null}
      {start.isError ? (
        <p role="alert" className="mt-3 text-sm text-crimson-200">
          {t`The fingerprint operation could not be started. Refresh the status and try again.`}
        </p>
      ) : null}
    </section>
  );
};

export default LibraryFingerprintsAdmin;
