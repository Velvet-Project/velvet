import AdminFields, { AdminTableFrame } from './AdminFields';
import React from 'react';
import { plural, t } from '@lingui/core/macro';
import { useInfiniteQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from '@tanstack/react-router';

import { getFormattingLocale } from '../../../i18n/formattingLocale';
import {
  decideGpuQuarantineInBatches,
  gpuQuarantineQuery,
  refreshAfterGpuQuarantineDecision,
  type GpuQuarantineBatchFailure,
  type GpuQuarantineFilter,
} from '../../../platform/admin/gpuQuarantine';
import {
  quarantineCauseLabel,
  quarantineOperationLabel,
  quarantineSourceLabel,
} from '../../../platform/admin/hardwareStallCopy';
import type { GpuQuarantineDecision, GpuQuarantineEntry } from '../../../platform/velvet/generated';

const headClass = 'px-3 py-2 text-start font-medium text-pearl-400';
const cellClass = 'px-3 py-2 align-top text-pearl-200';
const buttonClass =
  'min-h-[44px] rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100 hover:bg-noir-800 disabled:opacity-50';

const formatWhen = (value: string): string => {
  const date = new Date(value);
  return Number.isNaN(date.getTime())
    ? value
    : date.toLocaleString(getFormattingLocale(), { dateStyle: 'medium', timeStyle: 'short' });
};

const decisionLabel = (entry: GpuQuarantineEntry): string => {
  switch (entry.decision) {
    case 'keep_cpu':
      return t`Kept on CPU`;
    case 'gpu_failing':
      return t`GPU was failing`;
    default:
      return t`Awaiting review`;
  }
};

const decisionTone = (decision: GpuQuarantineEntry['decision']): string =>
  decision === 'pending' ? 'text-amber-200' : 'text-pearl-300';

/** The scene title and file name; either may be missing (a file no scene uses yet). */
const FileCell: React.FC<{ entry: GpuQuarantineEntry }> = ({ entry }) => {
  const title = entry.sceneTitle || entry.fileName || entry.blobId;
  return (
    <div className="max-w-[24rem] break-all">
      {entry.sceneId ? (
        <Link
          to="/scene/$id"
          params={{ id: entry.sceneId }}
          className="break-words text-pearl-100 hover:underline"
        >
          {title}
        </Link>
      ) : (
        <span className="break-words text-pearl-100">{title}</span>
      )}
      {entry.fileName && entry.fileName !== title ? (
        <p className="break-all font-mono text-xs text-pearl-500">{entry.fileName}</p>
      ) : null}
    </div>
  );
};

interface SaveState {
  done: number;
  total: number;
}

/**
 * Files a GPU stopped responding on. One heavy file is quarantined instead of
 * pausing the GPU: its work runs in software and the GPU keeps serving everything else. Files
 * that stalled while the GPU itself was failing are marked so; like every file, nothing takes them
 * off the list but an administrator, and the row says when their GPU has recovered since. The
 * server adds files on its own; here an administrator allows a file on the GPU
 * again (a new stall brings it back) or keeps it on the CPU for good, one at a time or for any
 * number selected, sent 100 at a time with progress. The list loads a page at a time and can be
 * narrowed to one status.
 */
const GpuQuarantineAdmin: React.FC = () => {
  const client = useQueryClient();
  const [filter, setFilter] = React.useState<GpuQuarantineFilter>(undefined);
  const list = useInfiniteQuery(gpuQuarantineQuery(filter));
  const [selected, setSelected] = React.useState<ReadonlySet<string>>(() => new Set());
  const [saving, setSaving] = React.useState<SaveState | null>(null);
  const [failures, setFailures] = React.useState<readonly GpuQuarantineBatchFailure[]>([]);
  const items = React.useMemo(
    () => list.data?.pages.flatMap((page) => page.items) ?? [],
    [list.data?.pages]
  );
  const counts = list.data?.pages[0];
  const total = !counts
    ? 0
    : filter === 'pending'
      ? counts.awaitingReview
      : filter === 'gpu_failing'
        ? counts.gpuFailing
        : filter === 'keep_cpu'
          ? counts.keptOnCpu
          : counts.quarantinedFiles;
  // A selection only holds files still on the loaded list.
  const selectedIds = items.filter((item) => selected.has(item.blobId)).map((item) => item.blobId);
  const selectedCount = selectedIds.length;
  const allSelected = items.length > 0 && selectedCount === items.length;
  const busy = saving !== null;

  const run = async (decision: GpuQuarantineDecision['decision'], blobIds: string[]) => {
    if (blobIds.length === 0 || busy) return;
    setFailures([]);
    setSaving({ done: 0, total: blobIds.length });
    try {
      const result = await decideGpuQuarantineInBatches(decision, blobIds, (done, all) =>
        setSaving({ done, total: all })
      );
      setFailures(result.failures);
      // Files that were saved leave the selection; a failed batch's stay for another try.
      const failed = new Set(result.failed);
      setSelected((current) => {
        const next = new Set(current);
        for (const blob of blobIds) if (!failed.has(blob)) next.delete(blob);
        return next;
      });
      await refreshAfterGpuQuarantineDecision(client);
    } finally {
      setSaving(null);
    }
  };
  const toggle = (blob: string) =>
    setSelected((current) => {
      const next = new Set(current);
      if (next.has(blob)) next.delete(blob);
      else next.add(blob);
      return next;
    });
  const changeFilter = (value: string) => {
    setFilter(value === '' ? undefined : (value as GpuQuarantineFilter));
    setSelected(new Set());
    setFailures([]);
  };

  return (
    <section aria-labelledby="gpu-quarantine-heading" className="mt-8">
      <h3 id="gpu-quarantine-heading" className="text-sm font-medium text-pearl-100">
        {t`Files kept off the GPU`}
      </h3>
      <p className="mt-1 max-w-3xl text-sm text-pearl-500">
        {t`A GPU stopped responding on these files. Their previews, seek-bar images, covers and playback conversions run in software, and the GPU keeps serving everything else. Allow a file on the GPU again, or keep it on the CPU.`}
      </p>
      <p className="mt-1 max-w-3xl text-sm text-pearl-500">
        {t`When the GPU itself was failing, the files that stalled on it are marked so. They stay here until you decide, and show when their GPU has recovered.`}
      </p>
      <label className="mt-3 flex flex-wrap items-center gap-2 text-sm text-pearl-300">
        <span>{t`Filter by status`}</span>
        <select
          value={filter ?? ''}
          onChange={(event) => changeFilter(event.target.value)}
          className="min-h-[44px] rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
        >
          <option value="">{t`All files`}</option>
          <option value="pending">{t`Awaiting review`}</option>
          <option value="gpu_failing">{t`GPU was failing`}</option>
          <option value="keep_cpu">{t`Kept on CPU`}</option>
        </select>
      </label>
      {list.isPending ? (
        <p role="status" className="mt-3 text-sm text-pearl-500">
          {t`Loading…`}
        </p>
      ) : null}
      {list.isError ? (
        <p role="alert" className="mt-3 text-sm text-crimson-300">
          {t`The list of files kept off the GPU could not be loaded.`}
        </p>
      ) : null}
      {list.isSuccess && items.length === 0 ? (
        <p className="mt-3 text-sm text-pearl-500">
          {filter ? t`No files match this filter.` : t`No files are kept off the GPU.`}
        </p>
      ) : null}
      {items.length > 0 ? (
        <>
          <div
            role="toolbar"
            aria-label={t`Selected files`}
            className="mt-3 flex flex-wrap items-center gap-3"
          >
            <span className="text-sm text-pearl-400" aria-live="polite">
              {plural(selectedCount, { one: '# file selected', other: '# files selected' })}
            </span>
            <button
              type="button"
              className={buttonClass}
              disabled={selectedCount === 0 || busy}
              onClick={() => void run('allow_gpu', selectedIds)}
            >
              {t`Allow GPU again`}
            </button>
            <button
              type="button"
              className={buttonClass}
              disabled={selectedCount === 0 || busy}
              onClick={() => void run('keep_cpu', selectedIds)}
            >
              {t`Keep on CPU`}
            </button>
            {saving ? (
              <span role="status" className="text-sm text-pearl-300">
                {t`Saving ${saving.done} of ${saving.total} files…`}
              </span>
            ) : null}
          </div>
          {failures.length > 0 ? (
            <ul role="alert" className="mt-2 space-y-1 text-sm text-crimson-300">
              {failures.map((failure) =>
                failure.first === 1 && failure.last === 1 ? (
                  <li key="single">{t`The decision could not be saved. Try again.`}</li>
                ) : (
                  <li key={failure.first}>
                    {t`Files ${failure.first} to ${failure.last} of the selection could not be saved. They stay selected; try again.`}
                  </li>
                )
              )}
            </ul>
          ) : null}
          <AdminTableFrame className="mt-3 overflow-x-auto rounded-md border border-noir-700">
            <table className="w-full text-sm" aria-label={t`Files kept off the GPU`}>
              <thead className="border-b border-noir-700 bg-noir-850">
                <tr>
                  <th scope="col" className="w-10 px-3 py-2">
                    <input
                      type="checkbox"
                      aria-label={t`Select all files`}
                      checked={allSelected}
                      onChange={() =>
                        setSelected(
                          allSelected ? new Set() : new Set(items.map((item) => item.blobId))
                        )
                      }
                    />
                  </th>
                  <th scope="col" className={headClass}>
                    {t`File`}
                  </th>
                  <AdminFields
                    wide
                    labels={[
                      t`Source`,
                      t`Stalled in`,
                      t`Device`,
                      t`Last stall`,
                      t`Stalls`,
                      t`Status`,
                    ]}
                  >
                    <th scope="col" className={headClass}>
                      {t`Source`}
                    </th>
                    <th scope="col" className={headClass}>
                      {t`Stalled in`}
                    </th>
                    <th scope="col" className={headClass}>
                      {t`Device`}
                    </th>
                    <th scope="col" className={headClass}>
                      {t`Last stall`}
                    </th>
                    <th scope="col" className={`${headClass} text-end`}>
                      {t`Stalls`}
                    </th>
                    <th scope="col" className={headClass}>
                      {t`Status`}
                    </th>
                  </AdminFields>
                  <th scope="col" className={headClass}>
                    <span className="sr-only">{t`Actions`}</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {items.map((entry) => {
                  const name = entry.sceneTitle || entry.fileName || entry.blobId;
                  return (
                    <tr key={entry.blobId} className="border-b border-noir-700 last:border-0">
                      <td className="px-3 py-2 align-top">
                        <input
                          type="checkbox"
                          aria-label={t`Select ${name}`}
                          checked={selected.has(entry.blobId)}
                          onChange={() => toggle(entry.blobId)}
                        />
                      </td>
                      <td className={cellClass}>
                        <FileCell entry={entry} />
                      </td>
                      <AdminFields
                        wide
                        labels={[
                          t`Source`,
                          t`Stalled in`,
                          t`Device`,
                          t`Last stall`,
                          t`Stalls`,
                          t`Status`,
                        ]}
                      >
                        <td className={`${cellClass} whitespace-nowrap`}>
                          {quarantineSourceLabel(entry.media, entry.sourceClass)}
                        </td>
                        <td className={`${cellClass} whitespace-nowrap`}>
                          {quarantineOperationLabel(entry.operation)}
                          {quarantineCauseLabel(entry.trigger) ? (
                            <p className="text-xs text-pearl-500">
                              {quarantineCauseLabel(entry.trigger)}
                            </p>
                          ) : null}
                        </td>
                        <td className={cellClass}>
                          <code className="break-all font-mono text-xs text-pearl-300">
                            {entry.device}
                          </code>
                        </td>
                        <td className={`${cellClass} whitespace-nowrap`}>
                          <time dateTime={entry.lastStalledAt}>
                            {formatWhen(entry.lastStalledAt)}
                          </time>
                        </td>
                        <td className={`${cellClass} text-end tabular-nums`}>
                          {entry.stalls.toLocaleString(getFormattingLocale())}
                        </td>
                        <td className={`${cellClass} whitespace-nowrap`}>
                          <span className={decisionTone(entry.decision)}>
                            {decisionLabel(entry)}
                          </span>
                          {entry.decision === 'gpu_failing' && entry.gpuRecovered ? (
                            <p className="text-xs text-pearl-500">{t`The GPU has recovered since`}</p>
                          ) : null}
                        </td>
                      </AdminFields>
                      <td className="px-3 py-2 align-top">
                        <div className="flex flex-wrap gap-2">
                          <button
                            type="button"
                            className={buttonClass}
                            disabled={busy}
                            aria-label={t`Allow GPU again for ${name}`}
                            onClick={() => void run('allow_gpu', [entry.blobId])}
                          >
                            {t`Allow GPU again`}
                          </button>
                          {entry.decision !== 'keep_cpu' ? (
                            <button
                              type="button"
                              className={buttonClass}
                              disabled={busy}
                              aria-label={t`Keep ${name} on CPU`}
                              onClick={() => void run('keep_cpu', [entry.blobId])}
                            >
                              {t`Keep on CPU`}
                            </button>
                          ) : null}
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </AdminTableFrame>
          <div className="mt-2 flex flex-wrap items-center gap-3">
            {total > items.length ? (
              <p className="text-xs text-pearl-500">
                {t`Showing ${items.length} of ${total} files.`}
              </p>
            ) : null}
            {list.hasNextPage ? (
              <button
                type="button"
                className={buttonClass}
                disabled={list.isFetchingNextPage}
                onClick={() => void list.fetchNextPage()}
              >
                {t`Load more`}
              </button>
            ) : null}
          </div>
        </>
      ) : null}
    </section>
  );
};

export default GpuQuarantineAdmin;
