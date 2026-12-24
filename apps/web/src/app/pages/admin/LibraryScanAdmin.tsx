import React, { useEffect, useMemo, useState } from 'react';
import { plural, t } from '@lingui/core/macro';
import { useQuery } from '@tanstack/react-query';
import {
  ArrowPathIcon,
  CheckCircleIcon,
  ExclamationTriangleIcon,
  StopIcon,
} from '@heroicons/react/24/outline';

import type { Library, LibrarySource } from '../../../platform/admin/librarySourcesApi';
import {
  isActiveLibraryScan,
  type ScanJob,
  type ScanJobStatus,
} from '../../../platform/admin/libraryScansApi';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  cancelLibraryScanMutation,
  libraryScansQuery,
} from '../../../platform/admin/libraryScansQueries';
import { getFormattingLocale } from '../../../i18n/formattingLocale';
import ScanVerification from './ScanVerification';
import ModalDialogShell from '../../../components/ModalDialogShell';

interface LibraryScanAdminProps {
  library: Library;
  sources: LibrarySource[];
}

const SCAN_STATUS_PRESENTATION = {
  queued: {
    tone: 'text-crimson-300',
    Icon: ArrowPathIcon,
    spins: true,
    cancellable: true,
  },
  running: {
    tone: 'text-crimson-300',
    Icon: ArrowPathIcon,
    spins: true,
    cancellable: true,
  },
  cancelling: {
    tone: 'text-crimson-300',
    Icon: ArrowPathIcon,
    spins: true,
    cancellable: false,
  },
  completed: {
    tone: 'text-emerald-400',
    Icon: CheckCircleIcon,
    spins: false,
    cancellable: false,
  },
  failed: {
    tone: 'text-amber-300',
    Icon: ExclamationTriangleIcon,
    spins: false,
    cancellable: false,
  },
  cancelled: {
    tone: 'text-pearl-500',
    Icon: StopIcon,
    spins: false,
    cancellable: false,
  },
} satisfies Record<
  ScanJobStatus,
  {
    tone: string;
    Icon: typeof ArrowPathIcon;
    spins: boolean;
    cancellable: boolean;
  }
>;

const formatElapsed = (job: ScanJob, now: number): string => {
  const start = Date.parse(job.startedAt ?? job.createdAt);
  const end = job.completedAt ? Date.parse(job.completedAt) : now;
  const seconds = Math.max(0, Math.floor((end - start) / 1000));
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m ${String(seconds % 60).padStart(2, '0')}s`;
  return `${Math.floor(minutes / 60)}h ${String(minutes % 60).padStart(2, '0')}m`;
};

const formatScanStatus = (
  status: ScanJobStatus,
  libraryName: string,
  phase?: ScanJob['phase']
): string => {
  if (status === 'running') {
    if (phase === 'discovering') return t`Discovering files in ${libraryName}`;
    if (phase === 'verifying') return t`Verifying files in ${libraryName}`;
    if (phase === 'reconciling') return t`Finishing ${libraryName} scan`;
  }
  switch (status) {
    case 'queued':
      return t`${libraryName} scan queued`;
    case 'running':
      return t`Scanning ${libraryName}`;
    case 'cancelling':
      return t`Canceling ${libraryName} scan`;
    case 'completed':
      return t`${libraryName} scan completed`;
    case 'failed':
      return t`${libraryName} scan completed with errors`;
    case 'cancelled':
      return t`${libraryName} scan canceled`;
  }
};

const formatEnabledSources = (sources: LibrarySource[]): string => {
  const enabled = sources.filter((source) => source.enabled);
  if (enabled.length === 0) return t`No enabled locations`;
  if (enabled.length === 1) {
    const [{ name, locator }] = enabled;
    return t`1 enabled location: ${name} — ${locator}`;
  }

  const count = enabled.length;
  const names = enabled
    .slice(0, 2)
    .map((source) => source.name)
    .join(', ');
  const remaining = count - Math.min(count, 2);
  return remaining > 0
    ? plural(count, {
        one: `# enabled location: ${names}, and ${remaining} more`,
        other: `# enabled locations: ${names}, and ${remaining} more`,
      })
    : plural(count, {
        one: `# enabled location: ${names}`,
        other: `# enabled locations: ${names}`,
      });
};

const scopedLocationLabel = ({ name, locator }: LibrarySource): string =>
  t`Location: ${name} — ${locator}`;

const LibraryScanAdmin: React.FC<LibraryScanAdminProps> = ({ library, sources }) => {
  const [confirmCancellation, setConfirmCancellation] = useState(false);
  const [showIssues, setShowIssues] = useState(false);
  const [now, setNow] = useState(() => Date.now());

  const scansQuery = useQuery(libraryScansQuery(library.id));
  const latestScan = scansQuery.data?.find(isActiveLibraryScan) ?? scansQuery.data?.[0];
  const isActive = latestScan ? isActiveLibraryScan(latestScan) : false;
  const statusPresentation = latestScan
    ? SCAN_STATUS_PRESENTATION[latestScan.status]
    : SCAN_STATUS_PRESENTATION.queued;
  const StatusIcon = statusPresentation.Icon;
  const scopedSource = latestScan?.sourceId
    ? sources.find((source) => source.id === latestScan.sourceId)
    : undefined;
  const scopeName = latestScan?.sourceId
    ? (scopedSource?.name ?? t`Selected location`)
    : library.name;
  const scanStatus = latestScan
    ? formatScanStatus(latestScan.status, scopeName, latestScan.phase)
    : formatScanStatus('queued', library.name);
  const enabledSources = latestScan?.sourceId
    ? scopedSource
      ? scopedLocationLabel(scopedSource)
      : t`Single location (no longer configured)`
    : formatEnabledSources(sources);

  useEffect(() => {
    setConfirmCancellation(false);
  }, [library.id, latestScan?.id]);

  useEffect(() => {
    if (!isActive) return;
    setNow(Date.now());
    const interval = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(interval);
  }, [isActive]);

  const sourceNames = useMemo(
    () => new Map(sources.map((source) => [source.id, source.name])),
    [sources]
  );

  const cancelMutation = useAdminMutation(cancelLibraryScanMutation, {
    onSuccess: () => setConfirmCancellation(false),
  });

  const mutationError = cancelMutation.error;
  const verification =
    latestScan?.status === 'running' &&
    latestScan.verification?.knownFiles &&
    (latestScan.phase === 'verifying' || latestScan.phase === 'discovering')
      ? latestScan.verification
      : undefined;

  const emptyFiles = latestScan?.emptyFiles;
  const counters = latestScan ? (
    <dl className="grid grid-cols-2 divide-x divide-y divide-noir-700 sm:grid-cols-3 lg:grid-cols-4">
      {[
        [
          latestScan.phase === 'discovering' ? t`Found so far` : t`Files found`,
          latestScan.observedFiles,
        ],
        [t`Checked this pass`, latestScan.hashedFiles + latestScan.unchangedFiles],
        [t`Newly verified`, latestScan.newFiles ?? t`Unknown`],
        [t`Changed`, latestScan.changedFiles ?? t`Unknown`],
        [
          t`Other rechecks`,
          Math.max(
            0,
            latestScan.hashedFiles - (latestScan.newFiles ?? 0) - (latestScan.changedFiles ?? 0)
          ),
        ],
        [t`Reused verification`, latestScan.unchangedFiles],
        [
          isActive ? t`Pending checks` : t`Remaining`,
          Math.max(
            0,
            latestScan.observedFiles -
              latestScan.hashedFiles -
              latestScan.unchangedFiles -
              latestScan.failedFiles -
              (emptyFiles?.count ?? 0)
          ),
        ],
        verification
          ? [t`Hashed this pass`, latestScan.hashedFiles]
          : [t`Elapsed`, formatElapsed(latestScan, now)],
      ].map(([label, value]) => (
        <div key={label} className="min-w-0 px-3 py-3">
          <dt className="text-xs uppercase tracking-wide text-pearl-500">{label}</dt>
          <dd className="mt-1 text-sm font-medium tabular-nums text-pearl-200">
            {typeof value === 'number' ? value.toLocaleString(getFormattingLocale()) : value}
          </dd>
        </div>
      ))}
    </dl>
  ) : null;
  return (
    <>
      <section
        id="library-scan"
        aria-label={t`Library scan`}
        className="admin-section-anchor space-y-4"
      >
        {mutationError ? (
          <div
            role="alert"
            className="rounded-md border border-crimson-800 bg-crimson-950/30 p-3 text-sm text-crimson-200"
          >
            {mutationError.message}
          </div>
        ) : null}

        {scansQuery.isPending ? (
          <div className="flex min-h-36 items-center justify-center rounded-lg border border-noir-700 bg-noir-850 text-sm text-pearl-500">
            {t`Loading scan history…`}
          </div>
        ) : scansQuery.isError ? (
          <div
            role="alert"
            className="flex min-h-40 flex-col items-center justify-center gap-3 rounded-lg border border-noir-700 bg-noir-850 p-6 text-center"
          >
            <ExclamationTriangleIcon className="h-6 w-6 text-crimson-400" />
            <p className="text-sm font-medium text-pearl-200">
              {t`Scan history could not be loaded.`}
            </p>
            <button
              type="button"
              onClick={() => void scansQuery.refetch()}
              className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800"
            >
              {t`Try again`}
            </button>
          </div>
        ) : latestScan ? (
          <div className="overflow-hidden rounded-lg border border-noir-700 bg-noir-850">
            <div className="flex flex-col gap-3 border-b border-noir-700 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
              <div className="flex min-w-0 items-start gap-2.5">
                <StatusIcon
                  className={`mt-0.5 h-5 w-5 flex-none ${statusPresentation.tone} ${statusPresentation.spins ? 'animate-spin motion-reduced:animate-none' : ''}`}
                />
                <div className="min-w-0">
                  <p
                    aria-live="polite"
                    aria-atomic="true"
                    className={`text-sm font-medium ${statusPresentation.tone}`}
                  >
                    {scanStatus}
                  </p>
                  <p className="mt-0.5 break-words text-xs leading-5 text-pearl-500">
                    {enabledSources}
                  </p>
                </div>
              </div>

              {statusPresentation.cancellable && !confirmCancellation ? (
                <button
                  type="button"
                  onClick={() => setConfirmCancellation(true)}
                  className="inline-flex min-h-[44px] items-center justify-center gap-2 rounded-md border border-noir-600 px-3 text-sm text-pearl-300 hover:bg-noir-800 hover:text-pearl-100"
                >
                  <StopIcon className="h-4 w-4" />
                  {t`Cancel scan`}
                </button>
              ) : null}
            </div>

            {confirmCancellation ? (
              <div className="flex flex-col gap-3 border-b border-noir-700 bg-noir-900/60 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
                <p className="text-sm text-pearl-300">
                  {t`Stop this scan after the current work settles?`}
                </p>
                <div className="flex gap-2">
                  <button
                    type="button"
                    disabled={cancelMutation.isPending}
                    onClick={() =>
                      cancelMutation.mutate({ libraryId: library.id, scanId: latestScan.id })
                    }
                    className="min-h-[44px] rounded-md border border-crimson-800 px-3 text-sm text-crimson-300 hover:bg-crimson-950/40 disabled:opacity-45"
                  >
                    {cancelMutation.isPending ? t`Requesting…` : t`Confirm cancellation`}
                  </button>
                  <button
                    type="button"
                    disabled={cancelMutation.isPending}
                    onClick={() => setConfirmCancellation(false)}
                    className="min-h-[44px] rounded-md px-3 text-sm text-pearl-400 hover:bg-noir-800 hover:text-pearl-200"
                  >
                    {t`Keep scanning`}
                  </button>
                </div>
              </div>
            ) : null}

            {verification ? (
              <>
                <ScanVerification
                  progress={verification}
                  discovering={latestScan.phase === 'discovering'}
                  sampledAt={scansQuery.dataUpdatedAt}
                  elapsed={formatElapsed(latestScan, now)}
                />
                <details className="border-t border-noir-700">
                  <summary className="min-h-11 cursor-pointer px-4 py-3 text-sm font-medium text-pearl-300 hover:text-pearl-100 focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-crimson-400">{t`Current pass`}</summary>
                  {counters}
                </details>
              </>
            ) : (
              counters
            )}

            {emptyFiles ? (
              <div className="flex items-start gap-2 border-t border-noir-700 px-4 py-3 text-sm">
                <ExclamationTriangleIcon
                  aria-hidden="true"
                  className="mt-0.5 h-5 w-5 shrink-0 text-amber-300"
                />
                <div className="min-w-0">
                  <p className="font-medium text-pearl-100">
                    {plural(emptyFiles.count, {
                      one: 'Skipped # empty file',
                      other: 'Skipped # empty files',
                    })}
                  </p>
                  <p className="mt-1 text-pearl-300 [overflow-wrap:anywhere]">
                    {emptyFiles.count > 1 ? t`First skipped file` + ' · ' : null}
                    <bdi>{sourceNames.get(emptyFiles.sourceId) ?? t`Unknown source`}</bdi>
                    {' / '}
                    <bdi dir="ltr">{emptyFiles.firstRelativePath}</bdi>
                  </p>
                  <p className="mt-1 text-pearl-400">{t`Scan again once the files contain data.`}</p>
                </div>
              </div>
            ) : null}

            {latestScan.error ? (
              <div className="border-t border-noir-700 px-4 py-3 text-sm text-crimson-200">
                {latestScan.error}
              </div>
            ) : null}

            {latestScan.missingFiles > 0 || latestScan.failedFiles > 0 ? (
              <button
                type="button"
                onClick={() => setShowIssues(true)}
                className="flex min-h-[64px] w-full items-center justify-between gap-4 border-t border-noir-700 px-4 py-3 text-start transition-colors hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-crimson-400"
                aria-label={t`View scan issues`}
              >
                <span>
                  <span className="block text-xs font-medium uppercase tracking-wide text-pearl-500">
                    {t`Scan issues`}
                  </span>
                  <span className="mt-1 block text-sm text-pearl-400">
                    {latestScan.missingFiles > 0
                      ? plural(latestScan.missingFiles, {
                          one: '# previously indexed file was not found.',
                          other: '# previously indexed files were not found.',
                        })
                      : null}
                    {latestScan.missingFiles > 0 && latestScan.failedFiles > 0 ? ' ' : null}
                    {latestScan.failedFiles > 0
                      ? plural(latestScan.failedFiles, {
                          one: '# file could not be checked.',
                          other: '# files could not be checked.',
                        })
                      : null}
                  </span>
                </span>
                <span className="shrink-0 text-sm text-crimson-300 underline decoration-crimson-700 underline-offset-4">
                  {t`View details`}
                </span>
              </button>
            ) : null}

            <div className="flex flex-col gap-2 border-t border-noir-700 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
              <p className="text-sm font-medium text-pearl-200">{t`Metadata matching`}</p>
              <a
                href="#operational-jobs"
                className="text-sm text-crimson-300 underline decoration-crimson-700 underline-offset-4 hover:text-crimson-200"
              >
                {t`View matching activity`}
              </a>
            </div>
          </div>
        ) : (
          <div className="flex min-h-36 flex-col items-center justify-center rounded-lg border border-dashed border-noir-600 bg-noir-850/60 p-6 text-center">
            <p className="text-sm font-medium text-pearl-300">{t`No scans yet.`}</p>
          </div>
        )}
      </section>
      <ModalDialogShell
        isOpen={showIssues && Boolean(latestScan)}
        title={t`Scan issues`}
        subtitle={library.name}
        closeLabel={t`Close scan issues`}
        closeOnBackdropClick
        maxWidthClass="max-w-xl"
        onClose={() => setShowIssues(false)}
      >
        {latestScan ? (
          <div className="min-h-0 overflow-y-auto px-4 py-5 sm:px-6">
            <dl className="grid gap-4 sm:grid-cols-2">
              <div>
                <dt className="text-sm font-medium text-pearl-200">{t`Missing files`}</dt>
                <dd className="mt-1 text-sm tabular-nums text-pearl-400">
                  {plural(latestScan.missingFiles, {
                    one: '# previously indexed',
                    other: '# previously indexed',
                  })}
                </dd>
              </div>
              <div>
                <dt className="text-sm font-medium text-pearl-200">{t`Failed checks`}</dt>
                <dd className="mt-1 text-sm tabular-nums text-pearl-400">
                  {plural(latestScan.failedFiles, { one: '# file', other: '# files' })}
                </dd>
              </div>
            </dl>

            {latestScan.sourceErrors.length > 0 ? (
              <div className="mt-6 border-t border-noir-700 pt-5">
                <h3 className="text-sm font-medium text-pearl-100">{t`Affected locations`}</h3>
                <ul className="mt-3 divide-y divide-noir-700">
                  {latestScan.sourceErrors.map((sourceError) => (
                    <li
                      key={`${sourceError.sourceId}-${sourceError.code}`}
                      className="py-3 text-sm"
                    >
                      <p className="font-medium text-pearl-200">
                        {sourceNames.get(sourceError.sourceId) ?? t`Unknown source`}
                      </p>
                      <p className="mt-1 text-pearl-500">{sourceError.message}</p>
                    </li>
                  ))}
                </ul>
              </div>
            ) : (
              <p className="mt-6 border-t border-noir-700 pt-5 text-sm text-pearl-500">
                {t`This scan only retained aggregate file counts. Run a targeted retry after checking that every enabled location is online.`}
              </p>
            )}
            <div className="mt-6 flex justify-end border-t border-noir-700 pt-4">
              <button
                type="button"
                onClick={() => setShowIssues(false)}
                className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800"
              >
                {t`Done`}
              </button>
            </div>
          </div>
        ) : null}
      </ModalDialogShell>
    </>
  );
};

export default LibraryScanAdmin;
