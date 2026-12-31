import InternalLink from '../platform/router/InternalLink';
import React from 'react';
import { Popover, PopoverButton, PopoverPanel } from '@headlessui/react';
import { useQuery } from '@tanstack/react-query';
import {
  ArrowPathIcon,
  ChevronRightIcon,
  ClockIcon,
  CpuChipIcon,
  ExclamationTriangleIcon,
  PauseIcon,
  PlayIcon,
} from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';
import { getFormattingLocale } from '../i18n/formattingLocale';
import {
  processingMonitorQuery,
  processingPolicyPatchMutation,
} from '../platform/admin/processingControl';
import { useAdminMutation } from '../platform/admin/adminMutation';
import { jobTiming } from '../platform/admin/jobTiming';
import type { OperationalJob } from '../platform/admin/jobsApi';
import {
  formatStallTime,
  pausedDeviceCause,
  pausedDeviceFallback,
} from '../platform/admin/hardwareStallCopy';
import type {
  HardwareStallStatus,
  ProcessingFailureReason,
  ProcessingPolicyPatch,
} from '../platform/velvet/generated';

const formatCount = (value: number): string =>
  new Intl.NumberFormat(getFormattingLocale()).format(value);

const jobLabel = (job: OperationalJob): string => {
  if (job.type === 'generated_asset') {
    if (job.assetType === 'perceptual_fingerprint') return t`Fingerprinting`;
    if (job.assetType === 'sprite' || job.assetType === 'vtt') return t`Seek previews`;
    return t`Media processing`;
  }
  if (job.type === 'metadata_provider') return t`Metadata refresh`;
  if (job.type === 'library_scan' || job.type === 'path_scan') return t`Library scan`;
  return t`Background task`;
};

/** A failure code in plain words; one the client does not know is shown as the code. */
const failureReasonLabel = (code: string): string => {
  switch (code) {
    case 'provider_failed':
      return t`Metadata provider errors`;
    case 'upstream_unavailable':
      return t`Metadata provider unavailable`;
    case 'source_unavailable':
      return t`Media file unavailable`;
    case 'result_too_large':
      return t`Provider response too large`;
    case 'invalid_result':
      return t`Invalid provider response`;
    case 'timeout':
      return t`Timed out`;
    case 'authentication_failed':
      return t`Provider sign-in rejected`;
    case 'permission_denied':
      return t`Provider access denied`;
    case 'plugin_update_required':
      // A saved API Key waits for its plugin's update to be approved.
      return t`Plugin update awaiting approval`;
    case 'plugin_failed':
    case 'plugin_unavailable':
      return t`Plugin errors`;
    case 'software_generation_failed':
      return t`Media processing errors`;
    case 'generation_timeout':
      return t`Media processing timed out`;
    case 'rate_limited':
      // Only a lookup with no retry scheduled is a failure.
      return t`Provider rate limit (not retried)`;
    case 'hardware_decode_stalled':
      return t`GPU stopped responding`;
    case 'media_damaged':
      return t`Damaged media`;
    case 'unknown':
      return t`Unknown error`;
    default:
      return code.replaceAll('_', ' ');
  }
};

interface RunGroup {
  key: string;
  label: string;
  jobs: OperationalJob[];
  current: number;
  total: number;
  unit: string;
}

/**
 * Runs of the same kind and unit are one row: two metadata refreshes of one entity each read as
 * "Metadata refresh, 2 running", not two identical rows.
 */
const groupRuns = (jobs: readonly OperationalJob[]): RunGroup[] => {
  const groups = new Map<string, RunGroup>();
  for (const job of jobs) {
    const label = jobLabel(job);
    const key = `${label}\u0000${job.progress.unit}`;
    const group = groups.get(key) ?? {
      key,
      label,
      jobs: [],
      current: 0,
      total: 0,
      unit: job.progress.unit,
    };
    group.jobs.push(job);
    group.current += job.progress.current;
    group.total += job.progress.total;
    groups.set(key, group);
  }
  return Array.from(groups.values());
};

const RunRow: React.FC<{ group: RunGroup; paused: boolean }> = ({ group, paused }) => {
  const count = group.jobs.length;
  const label = group.label;
  const title = count > 1 ? t`${label}, ${count} running` : label;
  // A bar only says something when there is more than one item to count.
  if (group.total <= count) {
    return (
      <li className="flex min-h-[36px] items-center gap-2 py-1.5 text-sm">
        <ArrowPathIcon
          className="h-4 w-4 flex-shrink-0 animate-spin text-pearl-400 motion-reduced:animate-none"
          aria-hidden="true"
        />
        <span>{title}</span>
      </li>
    );
  }
  const timing = !paused && count === 1 ? jobTiming(group.jobs[0]) : null;
  const minutes = timing?.remainingMinutes ? Math.ceil(timing.remainingMinutes) : null;
  const current = formatCount(group.current);
  const total = formatCount(group.total);
  return (
    <li className="py-2">
      <div className="flex items-baseline justify-between gap-3 text-sm">
        <span>{title}</span>
        <span className="flex-shrink-0 text-xs tabular-nums text-pearl-400">
          {current} / {total} {group.unit}
        </span>
      </div>
      <progress
        aria-label={title}
        max={group.total}
        value={group.current}
        className="mt-1.5 h-1.5 w-full appearance-none overflow-hidden rounded-sm bg-noir-700 [&::-webkit-progress-bar]:bg-noir-700 [&::-webkit-progress-value]:bg-crimson-400 [&::-moz-progress-bar]:bg-crimson-400"
      />
      {minutes && (
        <p className="mt-1 text-xs text-pearl-400">{t`About ${minutes} min at the current pace`}</p>
      )}
    </li>
  );
};

const FailureSummary: React.FC<{
  failed: number;
  rateLimited: number;
  reasons: readonly ProcessingFailureReason[];
}> = ({ failed, rateLimited, reasons }) => {
  if (failed === 0 && rateLimited === 0) return null;
  const failedCount = formatCount(failed);
  const rateLimitedCount = formatCount(rateLimited);
  return (
    <div className="mt-3 space-y-1 text-sm">
      {failed > 0 && (
        <details className="group rounded-md border border-amber-400/30 bg-amber-950/20">
          <summary className="flex min-h-[44px] cursor-pointer list-none items-center gap-2 px-3 text-amber-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 [&::-webkit-details-marker]:hidden">
            <ExclamationTriangleIcon className="h-4 w-4 flex-shrink-0" aria-hidden="true" />
            <span className="flex-1">{t`${failedCount} failed in the last 24 hours`}</span>
            <ChevronRightIcon
              className="h-4 w-4 flex-shrink-0 transition-transform group-open:rotate-90 rtl:-scale-x-100 rtl:group-open:scale-x-100 motion-reduced:transition-none"
              aria-hidden="true"
            />
          </summary>
          <div className="border-t border-amber-800/40 px-3 pb-2">
            {reasons.length > 0 && (
              <ul
                className="mt-2 space-y-1 text-xs text-pearl-300"
                aria-label={t`Failures by reason`}
              >
                {reasons.map((reason) => (
                  <li key={reason.code} className="flex justify-between gap-3">
                    <span>{failureReasonLabel(reason.code)}</span>
                    <span className="tabular-nums text-pearl-400">{formatCount(reason.count)}</span>
                  </li>
                ))}
              </ul>
            )}
            <InternalLink
              href="/admin?status=failed#operational-jobs"
              className="mt-1 inline-flex min-h-[44px] items-center text-sm text-crimson-300 underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
            >{t`View failures`}</InternalLink>
          </div>
        </details>
      )}
      {rateLimited > 0 && (
        <p className="flex items-center gap-2 px-1 text-xs text-pearl-400">
          <ClockIcon className="h-4 w-4 flex-shrink-0" aria-hidden="true" />
          {t`${rateLimitedCount} lookups wait to retry after provider rate limits`}
        </p>
      )}
    </div>
  );
};

/**
 * A pause control as a row: what it controls, its state now, and the one action that changes
 * it. The state is text, never color alone.
 */
const PauseRow: React.FC<{
  label: string;
  paused: boolean;
  actionLabel: string;
  disabled: boolean;
  onToggle: () => void;
}> = ({ label, paused, actionLabel, disabled, onToggle }) => (
  <div className="flex min-h-[44px] items-center justify-between gap-3">
    <div className="min-w-0">
      <p className="text-sm">{label}</p>
      <p className={`text-xs ${paused ? 'text-amber-300' : 'text-pearl-400'}`}>
        {paused ? t`Paused` : t`Running`}
      </p>
    </div>
    <button
      type="button"
      disabled={disabled}
      onClick={onToggle}
      aria-label={actionLabel}
      className="inline-flex min-h-[44px] min-w-20 flex-shrink-0 items-center justify-center gap-1.5 rounded-md border border-noir-600 px-3 text-sm hover:bg-noir-800 disabled:opacity-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
    >
      {paused ? (
        <PlayIcon className="h-4 w-4" aria-hidden="true" />
      ) : (
        <PauseIcon className="h-4 w-4" aria-hidden="true" />
      )}
      {paused ? t`Resume` : t`Pause`}
    </button>
  </div>
);

/**
 * GPUs paused after a hardware run on them stalled and why. The section shows only
 * while a device is paused: the breaker keeps its last playback stall after the cooldown, and a
 * recovered GPU is not news. That stall shows only while its own device is still paused.
 */
const HardwareStallSection: React.FC<{ status?: HardwareStallStatus }> = ({ status }) => {
  const paused = status?.pausedDevices ?? [];
  const lastPlayback = status?.lastPlaybackStall ?? null;
  if (paused.length === 0) return null;
  const playback =
    lastPlayback && paused.some((device) => device.device === lastPlayback.device)
      ? lastPlayback
      : null;
  return (
    <section aria-label={t`GPU status`} className="mt-3 border-t border-noir-700 pt-3">
      <h3 className="text-xs font-medium uppercase tracking-wide text-pearl-400">{t`GPU status`}</h3>
      <ul className="mt-2 space-y-2">
        {paused.map((device) => (
          <li key={device.device} className="text-sm">
            <p className="flex flex-wrap items-baseline gap-x-2">
              <span className="font-medium text-amber-200">{t`GPU paused`}</span>
              <code className="break-all font-mono text-xs text-pearl-300">{device.device}</code>
            </p>
            <p className="mt-0.5 text-xs leading-5 text-pearl-300">
              {pausedDeviceCause(device)} {pausedDeviceFallback(device)}
            </p>
          </li>
        ))}
      </ul>
      {playback && (
        <p className="mt-2 text-xs leading-5 text-pearl-400">
          {playback.stage === 'mid_stream'
            ? t`Last playback stall: mid-stream on ${playback.device} at ${formatStallTime(playback.at)}; the session was ended for restart.`
            : t`Last playback stall: before the first segment on ${playback.device} at ${formatStallTime(playback.at)}; it continued in software.`}
        </p>
      )}
    </section>
  );
};

/**
 * Files kept off every GPU after a GPU stalled on them: one heavy file is
 * quarantined instead of pausing the GPU. Shown only while the list is not empty; it links to
 * the list in Activity, where an administrator decides. While the list has not loaded (its
 * storage did not answer at start) every file decodes in software, and that is shown instead.
 */
const GpuQuarantineLine: React.FC<{ status?: HardwareStallStatus }> = ({ status }) => {
  if (status?.quarantineListNotLoaded) {
    return (
      <p
        role="status"
        className="mt-3 flex items-center gap-2 border-t border-noir-700 pt-3 text-sm text-amber-200"
      >
        <CpuChipIcon className="h-4 w-4 flex-shrink-0" aria-hidden="true" />
        {t`GPU quarantine list not loaded yet: every file decodes in software until it loads.`}
      </p>
    );
  }
  const files = status?.quarantinedFiles ?? 0;
  if (files <= 0) return null;
  const awaiting = status?.quarantineAwaitingReview ?? 0;
  const fileCount = formatCount(files);
  const awaitingCount = formatCount(awaiting);
  return (
    <p className="mt-3 flex items-center gap-2 border-t border-noir-700 pt-3 text-sm">
      <CpuChipIcon className="h-4 w-4 flex-shrink-0 text-pearl-400" aria-hidden="true" />
      <InternalLink
        href="/admin#operational-jobs"
        className="inline-flex min-h-[44px] items-center text-pearl-200 underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
      >
        {awaiting > 0
          ? t`Files kept off the GPU: ${fileCount}, ${awaitingCount} awaiting review`
          : t`Files kept off the GPU: ${fileCount}`}
      </InternalLink>
    </p>
  );
};

// PopoverPanel mounts its children only while open. Subscribe to the same
// query then to refresh a stale badge immediately and keep live controls.
const LiveProcessingUpdates = () => {
  useQuery({ ...processingMonitorQuery(), notifyOnChangeProps: [] });
  return null;
};

const BackgroundTaskMonitor: React.FC = () => {
  const query = useQuery({
    ...processingMonitorQuery(),
    staleTime: 30_000,
    refetchInterval: 30_000,
  });
  // Each control saves only its own setting (PATCH), never the page's whole snapshot.
  const change = useAdminMutation(processingPolicyPatchMutation);
  const data = query.data;
  const count = data ? data.queued + data.running : 0;
  const queued = formatCount(data?.queued ?? 0);
  const running = formatCount(data?.running ?? 0);
  const sampled = formatCount(data?.activeJobs.length ?? 0);
  const runs = React.useMemo(() => groupRuns(data?.activeJobs ?? []), [data?.activeJobs]);
  const save = (patch: ProcessingPolicyPatch) => change.mutate(patch);
  return (
    <Popover className="relative ms-auto flex-shrink-0 lg:ms-0">
      <PopoverButton
        className="inline-flex min-h-[44px] items-center gap-1 rounded-md px-2 text-sm text-pearl-300 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
        aria-label={
          data
            ? `${t`Background activity`}, ${t`${queued} queued`}, ${t`${running} running`}${data.paused ? `, ${t`GPU/CPU work paused`}` : ''}${data.metadataLookupsPaused ? `, ${t`Metadata lookups paused`}` : ''}`
            : t`Background activity`
        }
      >
        {data?.paused ? (
          <PauseIcon className="h-5 w-5" aria-hidden="true" />
        ) : (
          <ClockIcon className="h-5 w-5" aria-hidden="true" />
        )}
        {count > 0 && (
          <span className="tabular-nums">{count > 999 ? '999+' : formatCount(count)}</span>
        )}
      </PopoverButton>
      <PopoverPanel
        anchor="bottom end"
        className="z-[250] max-h-[min(600px,calc(100dvh-10rem))] w-[min(24rem,calc(100vw-2rem))] overflow-y-auto rounded-lg border border-noir-700 bg-noir-900 p-4 text-pearl-100 [--anchor-gap:8px] focus:outline-none"
      >
        <LiveProcessingUpdates />
        <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
          <h2 className="text-base font-semibold">{t`Background activity`}</h2>
          {data && (
            <p className="flex gap-3 text-sm tabular-nums text-pearl-300">
              <span>{t`${queued} queued`}</span>
              <span>{t`${running} running`}</span>
            </p>
          )}
        </div>
        {query.isError ? (
          <div className="mt-3 text-sm">
            <p role="alert">{t`Could not load background activity.`}</p>
            <button
              type="button"
              className="mt-1 min-h-[44px] underline underline-offset-4"
              onClick={() => void query.refetch()}
            >{t`Try again`}</button>
          </div>
        ) : !data ? (
          <p role="status" className="mt-3 text-sm text-pearl-400">{t`Loading…`}</p>
        ) : (
          <>
            <FailureSummary
              failed={data.failed}
              rateLimited={data.rateLimited ?? 0}
              reasons={data.failedReasons ?? []}
            />

            <section
              aria-label={t`Controls`}
              className="mt-3 space-y-1 border-t border-noir-700 pt-2"
            >
              <PauseRow
                label={t`GPU/CPU work`}
                paused={data.paused}
                actionLabel={
                  data.paused ? t`Resume GPU/CPU work` : t`Pause GPU/CPU background work`
                }
                disabled={change.isPending}
                onToggle={() => save({ paused: !data.paused })}
              />
              <PauseRow
                label={t`Metadata lookups`}
                paused={data.metadataLookupsPaused ?? false}
                actionLabel={
                  data.metadataLookupsPaused
                    ? t`Resume metadata lookups`
                    : t`Pause metadata lookups`
                }
                disabled={change.isPending}
                onToggle={() =>
                  save({ metadataLookupsPaused: !(data.metadataLookupsPaused ?? false) })
                }
              />
              <label className="block pt-1 text-xs text-pearl-400">
                <span className="block whitespace-nowrap">{t`Processing intensity`}</span>
                <select
                  aria-label={t`Processing intensity`}
                  value={data.mode}
                  disabled={change.isPending}
                  onChange={(event) =>
                    save({ mode: event.target.value as 'low' | 'standard' | 'high' })
                  }
                  className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-2 text-sm text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                >
                  <option value="low">{t`Low`}</option>
                  <option value="standard">{t`Standard`}</option>
                  <option value="high">{t`High`}</option>
                </select>
              </label>
              <p className="pt-1 text-xs leading-5 text-pearl-400">
                {data.paused
                  ? t`New GPU/CPU work is paused. Current operations finish safely. Metadata lookups keep running.`
                  : t`Playback and forced lookups keep their own priority.`}
              </p>
              {data.metadataLookupsPaused && (
                <p className="text-xs leading-5 text-pearl-400">{t`New metadata lookups are paused. Forced lookups still run.`}</p>
              )}
              {change.isError && (
                <p
                  role="alert"
                  className="text-sm text-amber-300"
                >{t`Could not save processing settings. Try again.`}</p>
              )}
            </section>

            {runs.length > 0 ? (
              <section aria-label={t`Running now`} className="mt-3 border-t border-noir-700 pt-2">
                <ul className="divide-y divide-noir-800">
                  {runs.map((group) => (
                    <RunRow key={group.key} group={group} paused={data.paused} />
                  ))}
                </ul>
                {data.running > data.activeJobs.length && (
                  <p className="mt-1 text-xs text-pearl-500">{t`Showing ${sampled} of ${running} running`}</p>
                )}
              </section>
            ) : (
              data.queued === 0 &&
              data.running === 0 && (
                <p className="mt-3 text-sm text-pearl-400">{t`No background work queued.`}</p>
              )
            )}
            <HardwareStallSection status={data.hardwareStall} />
            <GpuQuarantineLine status={data.hardwareStall} />
            <InternalLink
              href="/admin#operational-jobs"
              className="mt-2 inline-flex min-h-[44px] items-center text-sm text-crimson-300 underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
            >{t`View all activity`}</InternalLink>
          </>
        )}
      </PopoverPanel>
    </Popover>
  );
};
export default BackgroundTaskMonitor;
