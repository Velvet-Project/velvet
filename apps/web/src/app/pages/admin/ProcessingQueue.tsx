import { t } from '@lingui/core/macro';
import { useEffect, useState } from 'react';
import type { LibraryProcessingSummary } from '../../../platform/admin/libraryProcessingApi';
import { getFormattingLocale } from '../../../i18n/formattingLocale';

type Sample = LibraryProcessingSummary['inspections'] & { at: number };
const format = (value: number) => value.toLocaleString(getFormattingLocale());
const remaining = (item: Sample) => item.pending + item.running;
const size = (item: Sample) => remaining(item) + item.ready + item.failed;

// The API reports snapshots, not a completion counter. Reset on a changed
// population, retries or a polling gap so a rescan cannot look like throughput.
function append(history: Sample[], next: Sample) {
  const last = history.at(-1);
  if (
    !last ||
    next.at - last.at > 45_000 ||
    next.at <= last.at ||
    size(next) !== size(last) ||
    next.ready < last.ready ||
    next.failed !== last.failed ||
    !remaining(last)
  )
    return [next];
  return [...history.filter((item) => next.at - item.at <= 120_000), next];
}

export default function ProcessingQueue({
  label,
  counts,
  at,
  paused,
}: {
  label: string;
  counts: LibraryProcessingSummary['inspections'];
  at: number;
  paused?: boolean;
}) {
  const [samples, setSamples] = useState<Sample[]>([]);
  useEffect(() => {
    setSamples((history) => append(paused ? [] : history, { ...counts, at }));
  }, [counts, at, paused]);
  const current = { ...counts, at };
  const first = samples[0];
  const elapsed = first ? (at - first.at) / 60_000 : 0;
  const timed = samples.at(-1)?.at === at && elapsed >= 0.5;
  const completed = timed ? counts.ready - first.ready : 0;
  const rate = timed ? completed / elapsed : 0;
  const left = remaining(current);
  const total = size(current);
  const minutes = rate ? Math.ceil(left / rate) : 0;
  return (
    <div className="min-w-0 space-y-2 p-4 text-sm tabular-nums">
      <div className="flex flex-wrap items-baseline justify-between gap-x-3">
        <h3 className="font-medium text-pearl-100">{label}</h3>
        <span className="text-pearl-200">{t`${format(left)} remaining`}</span>
      </div>
      <div aria-hidden="true" className="flex h-1.5 overflow-hidden rounded-full bg-noir-700">
        {total > 0 && (
          <>
            <span
              className="bg-crimson-400"
              style={{ width: `${(100 * counts.ready) / total}%` }}
            />
            <span className="bg-amber-300" style={{ width: `${(100 * counts.failed) / total}%` }} />
          </>
        )}
      </div>
      <p className="text-xs text-pearl-400">
        {t`${format(counts.ready)} ready · ${format(counts.pending)} waiting · ${format(counts.running)} running`}{' '}
        ·{' '}
        <span className={counts.failed ? 'text-amber-200' : ''}>
          {t`${format(counts.failed)} failed`}
        </span>
      </p>
      {left > 0 && !paused && (
        <p className="text-xs text-pearl-200">
          {timed ? (
            <>
              {t`${rate.toLocaleString(getFormattingLocale(), { maximumFractionDigits: 1 })} / min · ${format(Math.round(elapsed * 60))} s sampled`}
              {completed >= 2 && counts.running > 0 && (
                <>
                  {' '}
                  ·{' '}
                  {minutes >= 120
                    ? t`About ${format(Math.ceil(minutes / 60))} hr left`
                    : t`About ${format(minutes)} min left`}
                </>
              )}
            </>
          ) : (
            t`Measuring progress…`
          )}
        </p>
      )}
    </div>
  );
}
