import React, { useEffect, useMemo, useState } from 'react';
import { t } from '@lingui/core/macro';
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { ArrowPathIcon, StopIcon } from '@heroicons/react/24/outline';

import { getFormattingLocale } from '../../../i18n/formattingLocale';
import { metadataProvidersQuery } from '../../../platform/admin/metadataQueries';
import { jobTiming } from '../../../platform/admin/jobTiming';
import {
  metadataDiagnostic,
  metadataJobOutcome,
  metadataJobSubject,
} from '../../../platform/admin/metadataJobOutcome';
import type {
  OperationalJob,
  OperationalJobStatus,
  OperationalJobType,
} from '../../../platform/admin/jobsApi';
import { ACTIVE_OPERATIONAL_JOB_STATUSES } from '../../../platform/admin/operationalJobEvents';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  cancelOperationalJobMutation,
  operationalJobQuery,
  operationalJobsQuery,
  useOperationalJobEventFeed,
} from '../../../platform/admin/jobsQueries';
import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';

// Labels are built at render time so they follow the active locale.
const statusLabels = (): Record<OperationalJobStatus, string> => ({
  queued: t`Queued`,
  running: t`Running`,
  cancelling: t`Canceling`,
  succeeded: t`Succeeded`,
  failed: t`Failed`,
  cancelled: t`Canceled`,
});
const typeLabels = (): Record<OperationalJobType, string> => ({
  library_scan: t`Library scan`,
  path_scan: t`Targeted file scan`,
  synthetic_media: t`Synthetic media check`,
  assisted_apply: t`Assisted curation apply`,
  generated_asset: t`Generated media`,
  metadata_provider: t`Metadata refresh`,
  extension_task: t`Extension task`,
  fingerprint_backfill: t`Fingerprint backfill`,
  fingerprint_retry: t`Fingerprint retry`,
  vr_reclassification: t`VR reclassification`,
  performer_identity_backfill: t`Duplicate performer check`,
});
const MetadataOutcomeDetails: React.FC<{ job: OperationalJob; providerName?: string }> = ({
  job,
  providerName,
}) => {
  if (job.type !== 'metadata_provider' || job.status !== 'succeeded') return null;
  const subject = metadataJobSubject(job);
  const outcome = metadataJobOutcome(job);
  const diagnostic = metadataDiagnostic(job);
  return (
    <div
      id={`metadata-outcome-${job.id}`}
      className="space-y-3 border-t border-noir-700 px-4 py-3 text-sm text-pearl-300"
    >
      <p>{outcome.description}</p>
      <dl className="space-y-2 text-xs">
        <div>
          <dt className="text-pearl-500">{t`Provider`}</dt>
          <dd className="mt-1 break-words">
            {providerName ?? subject.providerId ?? t`Not recorded`}
          </dd>
        </div>
        <div>
          <dt className="text-pearl-500">{t`Entity ID`}</dt>
          <dd className="mt-1 break-all">{subject.entityId ?? t`Not recorded`}</dd>
        </div>
      </dl>
      {diagnostic && (
        <div className="space-y-1 text-xs leading-5">
          <p>{diagnostic.message}</p>
          <p className="text-pearl-500">{diagnostic.code}</p>
        </div>
      )}
      {outcome.code === 'claims_rejected' ? (
        <>
          <p className="text-xs leading-5">
            {t`This activity did not record the rejected field or underlying reason. Review the entity’s provider match and metadata before retrying.`}
          </p>
          <a
            href="#metadata-providers"
            className="inline-flex min-h-[44px] items-center underline underline-offset-4 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
          >
            {t`Review metadata providers`}
          </a>
        </>
      ) : null}
    </div>
  );
};

const jobTypeLabel = (job: OperationalJob): string => {
  const assetLabels: Record<string, string> = {
    perceptual_fingerprint: t`Fingerprinting`,
    thumbnail: t`Thumbnail generation`,
    preview: t`Hover-preview generation`,
    preview_stereo: t`3D hover-preview generation`,
    clip: t`Preview clip generation`,
    transcoded_rendition: t`Video conversion`,
    sprite: t`Seek-bar image generation`,
    vtt: t`Seek-bar map generation`,
  };
  const assetType = job.assetType?.replaceAll('_', ' ') ?? '';
  return job.type === 'generated_asset' && job.assetType
    ? (assetLabels[job.assetType] ?? t`Generated media: ${assetType}`)
    : typeLabels()[job.type];
};

const metadataOutcomeLabel = (job: OperationalJob): string | null => {
  if (job.type !== 'metadata_provider' || job.status !== 'succeeded') {
    return null;
  }
  return metadataJobOutcome(job).label;
};

const jobStatusLabel = (job: OperationalJob): string =>
  metadataOutcomeLabel(job) ?? statusLabels()[job.status];

const retryLabel = ({ attempt, maxAttempts }: OperationalJob): string =>
  t`retry ${attempt} of ${maxAttempts}`;

const averageRateLabel = (perMinute: number, unit: string): string => {
  const rate = perMinute.toLocaleString(getFormattingLocale(), { maximumFractionDigits: 1 });
  return t`Average ${rate} ${unit}/min for this job`;
};

const remainingLabel = (remainingMinutes: number): string => {
  const minutes = Math.max(1, Math.ceil(remainingMinutes));
  return t`Estimated ${minutes} min remaining`;
};

const formatTimestamp = (value: string | null): string =>
  value
    ? new Intl.DateTimeFormat(getFormattingLocale(), {
        dateStyle: 'medium',
        timeStyle: 'medium',
      }).format(new Date(value))
    : '—';

// A link can open Activity on one job: /admin?library=<id>&job=<id>#operational-jobs,
// or on one status: /admin?status=failed#operational-jobs (the background activity panel's
// failures).
const linkedJob = (key: 'library' | 'job' | 'status'): string =>
  typeof window === 'undefined' ? '' : (new URLSearchParams(window.location.search).get(key) ?? '');

const linkedStatus = (): OperationalJobStatus | '' => {
  const value = linkedJob('status');
  return value in statusLabels() ? (value as OperationalJobStatus) : '';
};

const JobOperationsAdmin: React.FC = () => {
  const [libraryId, setLibraryId] = useState(() => linkedJob('library'));
  const [status, setStatus] = useState<OperationalJobStatus | ''>(linkedStatus);
  const [type, setType] = useState<OperationalJobType | ''>('');
  const [selectedId, setSelectedId] = useState(() => linkedJob('job'));

  const libraries = useQuery(librariesQueryOptions());
  useEffect(() => {
    if (!libraryId && libraries.data?.[0]) setLibraryId(libraries.data[0].id);
  }, [libraries.data, libraryId]);

  const jobs = useInfiniteQuery(operationalJobsQuery(libraryId, status, type));
  const allJobs = useMemo(() => jobs.data?.pages.flatMap((page) => page.items) ?? [], [jobs.data]);
  useEffect(() => {
    if (!selectedId && allJobs[0]) setSelectedId(allJobs[0].id);
  }, [allJobs, selectedId]);

  const selectedFromList = allJobs.find((job) => job.id === selectedId) ?? null;
  const selectedQuery = useQuery({
    ...operationalJobQuery(libraryId, selectedId),
    initialData: selectedFromList ?? undefined,
  });
  const selected = selectedQuery.data ?? selectedFromList;
  const timing = selected ? jobTiming(selected) : null;
  const providers = useQuery({
    ...metadataProvidersQuery(libraryId),
    enabled: Boolean(libraryId && selected?.type === 'metadata_provider'),
  });
  const selectedProviderId = selected ? metadataJobSubject(selected).providerId : null;
  const selectedProviderName = providers.data?.find(
    (provider) => provider.id === selectedProviderId
  )?.name;

  const { events, query: eventQuery } = useOperationalJobEventFeed(
    libraryId,
    selectedId,
    Boolean(selected && ACTIVE_OPERATIONAL_JOB_STATUSES.has(selected.status))
  );

  const cancel = useAdminMutation(cancelOperationalJobMutation);

  const error =
    libraries.error || jobs.error || selectedQuery.error || eventQuery.error || cancel.error;

  return (
    <section
      id="operational-jobs"
      className="admin-section-anchor mt-10 border-t border-noir-700 pt-8"
    >
      <div>
        <h2 className="text-lg font-semibold text-pearl-50">{t`Activity`}</h2>
        <p className="mt-1 max-w-3xl text-sm text-pearl-500">
          {t`See scans, metadata updates, and background media work. Active items update here automatically.`}
        </p>
      </div>

      <div className="mt-5 grid gap-3 md:grid-cols-3">
        <label className="text-xs font-medium text-pearl-400">
          {t`Library`}
          <select
            value={libraryId}
            onChange={(event) => {
              setLibraryId(event.target.value);
              setSelectedId('');
            }}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
          >
            {(libraries.data ?? []).map((library) => (
              <option key={library.id} value={library.id}>
                {library.name}
              </option>
            ))}
          </select>
        </label>
        <label className="text-xs font-medium text-pearl-400">
          {t`Status`}
          <select
            value={status}
            onChange={(event) => {
              setStatus(event.target.value as OperationalJobStatus | '');
              setSelectedId('');
            }}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
          >
            <option value="">{t`All statuses`}</option>
            {(Object.keys(statusLabels()) as OperationalJobStatus[]).map((value) => (
              <option key={value} value={value}>
                {statusLabels()[value]}
              </option>
            ))}
          </select>
        </label>
        <label className="text-xs font-medium text-pearl-400">
          {t`Operation`}
          <select
            value={type}
            onChange={(event) => {
              setType(event.target.value as OperationalJobType | '');
              setSelectedId('');
            }}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
          >
            <option value="">{t`All operations`}</option>
            {(Object.keys(typeLabels()) as OperationalJobType[]).map((value) => (
              <option key={value} value={value}>
                {typeLabels()[value]}
              </option>
            ))}
          </select>
        </label>
      </div>

      {error && (
        <div
          role="alert"
          className="mt-4 rounded-md border border-crimson-700/70 bg-crimson-950/40 px-3 py-2 text-sm text-crimson-200"
        >
          <p>{t`Activity could not be refreshed. Check the server connection and try again.`}</p>
          <details className="mt-1 text-xs text-crimson-300">
            <summary className="min-h-[44px] cursor-pointer py-2">{t`Error details`}</summary>
            <p className="break-words pb-2 font-mono">{error.message}</p>
          </details>
        </div>
      )}

      <div className="mt-6 grid gap-6 xl:grid-cols-[minmax(300px,0.85fr)_minmax(440px,1.15fr)]">
        <div className="overflow-hidden rounded-lg border border-noir-700 bg-noir-900">
          {jobs.isPending ? (
            <p role="status" className="p-4 text-sm text-pearl-500">
              {t`Loading activity…`}
            </p>
          ) : allJobs.length ? (
            <>
              <ul className="divide-y divide-noir-700">
                {allJobs.map((job) => (
                  <li key={job.id}>
                    <button
                      type="button"
                      onClick={() => setSelectedId(job.id)}
                      aria-pressed={selectedId === job.id}
                      aria-expanded={metadataOutcomeLabel(job) ? selectedId === job.id : undefined}
                      aria-controls={
                        selected?.id === job.id && metadataOutcomeLabel(selected)
                          ? `metadata-outcome-${job.id}`
                          : undefined
                      }
                      className={`min-h-[72px] w-full px-4 py-3 text-start transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-crimson-400 ${selectedId === job.id ? 'bg-noir-800' : 'hover:bg-noir-850'}`}
                    >
                      <span className="flex items-center justify-between gap-3 text-sm">
                        <span className="font-medium text-pearl-100">{jobTypeLabel(job)}</span>
                        <span className="text-pearl-400">{jobStatusLabel(job)}</span>
                      </span>
                      <span className="mt-1 block text-xs tabular-nums text-pearl-500">
                        {job.progress.current}
                        {job.progress.total ? ` / ${job.progress.total}` : ''} {job.progress.unit}
                        {job.deferralReason && (
                          <span className="mt-1 block">{job.deferralReason}</span>
                        )}
                        {job.attempt > 1 ? ` · ${retryLabel(job)}` : ''}
                      </span>
                    </button>
                    {selected?.id === job.id && metadataOutcomeLabel(selected) ? (
                      <MetadataOutcomeDetails job={selected} providerName={selectedProviderName} />
                    ) : null}
                  </li>
                ))}
              </ul>
              {jobs.hasNextPage && (
                <button
                  type="button"
                  onClick={() => void jobs.fetchNextPage()}
                  disabled={jobs.isFetchingNextPage}
                  className="min-h-[44px] w-full border-t border-noir-700 px-4 text-sm text-pearl-300 transition-colors hover:bg-noir-850 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-crimson-400 disabled:opacity-50"
                >
                  {jobs.isFetchingNextPage ? t`Loading…` : t`Load more`}
                </button>
              )}
            </>
          ) : (
            <p className="p-4 text-sm leading-6 text-pearl-500">
              {t`No activity matches these filters. Change a filter to see more.`}
            </p>
          )}
        </div>

        {selected ? (
          <article className="rounded-lg border border-noir-700 bg-noir-900 p-4">
            <details className="mb-4 text-xs text-pearl-400">
              <summary className="cursor-pointer py-2">{t`Worker resource readings`}</summary>
              <p>{t`Latest worker sample, not this job’s resource usage.`}</p>
              <ul className="mt-2 space-y-1">
                {(selected.resourceReadings ?? [t`Resource measurements are unavailable.`]).map(
                  (reading) => (
                    <li key={reading}>{reading}</li>
                  )
                )}
              </ul>
            </details>
            <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
              <div>
                <h3 className="text-sm font-semibold text-pearl-100">{jobTypeLabel(selected)}</h3>
                <p aria-live="polite" className="mt-1 text-sm text-pearl-400">
                  {jobStatusLabel(selected)}
                </p>
              </div>
              {ACTIVE_OPERATIONAL_JOB_STATUSES.has(selected.status) && (
                <button
                  type="button"
                  onClick={() => {
                    if (window.confirm(t`Request cancellation for this operation?`))
                      cancel.mutate(selected);
                  }}
                  disabled={cancel.isPending || selected.status === 'cancelling'}
                  className="inline-flex min-h-[44px] items-center justify-center gap-2 rounded-md border border-noir-600 px-3 text-sm text-pearl-300 hover:bg-noir-800 disabled:opacity-50"
                >
                  <StopIcon className="h-4 w-4" />
                  {selected.status === 'cancelling' ? t`Cancellation requested` : t`Cancel`}
                </button>
              )}
            </div>

            <div className="mt-4">
              <div className="flex justify-between gap-3 text-xs text-pearl-400">
                <span>{t`Progress`}</span>
                <span className="tabular-nums">
                  {selected.progress.current}
                  {selected.progress.total ? ` / ${selected.progress.total}` : ''}{' '}
                  {selected.progress.unit}
                </span>
              </div>
              <progress
                value={selected.progress.current}
                max={Math.max(selected.progress.total, selected.progress.current, 1)}
                className="mt-2 h-2 w-full accent-crimson-500"
              />
              {timing ? (
                <p className="mt-2 text-xs text-pearl-500">
                  {averageRateLabel(timing.perMinute, selected.progress.unit)}
                  {timing.remainingMinutes !== null
                    ? ` · ${remainingLabel(timing.remainingMinutes)}`
                    : ''}
                </p>
              ) : selected.status === 'running' ? (
                <p className="mt-2 text-xs text-pearl-500">
                  {t`Rate and ETA are unavailable until measurable progress is reported.`}
                </p>
              ) : null}
            </div>

            <dl className="mt-5 grid gap-x-6 gap-y-3 text-sm sm:grid-cols-2">
              <div>
                <dt className="text-xs text-pearl-500">{t`Started`}</dt>
                <dd className="mt-1 text-pearl-300">{formatTimestamp(selected.startedAt)}</dd>
              </div>
              <div>
                <dt className="text-xs text-pearl-500">{t`Completed`}</dt>
                <dd className="mt-1 text-pearl-300">{formatTimestamp(selected.completedAt)}</dd>
              </div>
            </dl>

            {selected.error.message && (
              <p
                role="alert"
                className="mt-4 rounded-md border border-crimson-700/70 bg-crimson-950/40 px-3 py-2 text-sm text-crimson-200"
              >
                {selected.error.message} {t`Review the technical details below.`}
              </p>
            )}

            <details className="mt-6 border-t border-noir-700 pt-4">
              <summary className="min-h-[44px] cursor-pointer text-sm font-medium text-pearl-300">
                {t`Technical details`}
              </summary>
              <dl className="grid gap-x-6 gap-y-3 text-sm sm:grid-cols-2">
                <div>
                  <dt className="text-xs text-pearl-500">{t`Activity ID`}</dt>
                  <dd className="mt-1 break-all font-mono text-xs text-pearl-300">{selected.id}</dd>
                </div>
                <div>
                  <dt className="text-xs text-pearl-500">{t`Parent activity`}</dt>
                  <dd className="mt-1 break-all font-mono text-xs text-pearl-300">
                    {selected.parentJobId || t`None`}
                  </dd>
                </div>
              </dl>
              {selected.error.message && (
                <div className="mt-5">
                  <h4 className="text-xs font-medium text-pearl-500">{t`Reported error`}</h4>
                  <p className="mt-2 break-words rounded-md bg-noir-850 p-3 font-mono text-xs text-pearl-300">
                    {selected.error.message}
                    {selected.error.code ? ` (${selected.error.code})` : ''}
                  </p>
                </div>
              )}
              {selected.result !== null &&
                typeof selected.result === 'object' &&
                Object.keys(selected.result as Record<string, unknown>).length > 0 && (
                  <div className="mt-5">
                    <h4 className="text-xs font-medium text-pearl-500">{t`Terminal result`}</h4>
                    <pre className="mt-2 whitespace-pre-wrap break-all rounded-md bg-noir-850 p-3 text-xs text-pearl-300">
                      {JSON.stringify(selected.result, null, 2)}
                    </pre>
                  </div>
                )}
              <h4 className="mt-5 text-sm font-medium text-pearl-200">{t`Subtasks`}</h4>
              {selected.subtasks.length ? (
                <ul className="mt-3 divide-y divide-noir-700 border-y border-noir-700">
                  {selected.subtasks.map((subtask) => (
                    <li
                      key={subtask.id}
                      className="flex min-h-[52px] items-center justify-between gap-4 py-2 text-sm"
                    >
                      <span className="text-pearl-300">{subtask.label}</span>
                      <span className="text-pearl-500">{statusLabels()[subtask.status]}</span>
                    </li>
                  ))}
                </ul>
              ) : (
                <p className="mt-2 text-sm text-pearl-500">{t`No subtasks reported.`}</p>
              )}
            </details>

            <div className="mt-6 border-t border-noir-700 pt-4">
              <div className="flex items-center justify-between gap-3">
                <h4 className="text-sm font-medium text-pearl-200">{t`Updates`}</h4>
                {eventQuery.isFetching && (
                  <ArrowPathIcon
                    aria-label={t`Refreshing events`}
                    className="h-4 w-4 animate-spin text-pearl-500"
                  />
                )}
              </div>
              {events.length ? (
                <ol className="mt-3 space-y-2">
                  {events.map((event) => (
                    <li
                      key={event.sequence}
                      className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1 border-b border-noir-700/60 pb-2 text-xs"
                    >
                      <span className="tabular-nums text-pearl-400">
                        {formatTimestamp(event.createdAt)}
                      </span>
                      <span className="text-pearl-300">
                        {event.type.replaceAll('_', ' ')} · {statusLabels()[event.status]}
                      </span>
                    </li>
                  ))}
                </ol>
              ) : (
                <p className="mt-2 text-sm text-pearl-500">{t`Waiting for the first update…`}</p>
              )}
            </div>
          </article>
        ) : (
          <div className="rounded-lg border border-noir-700 bg-noir-900 p-4 text-sm text-pearl-500">
            {t`Select an activity to see its progress and updates.`}
          </div>
        )}
      </div>
    </section>
  );
};

export default JobOperationsAdmin;
