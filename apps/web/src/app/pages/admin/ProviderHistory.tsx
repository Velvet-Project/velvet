import { t } from '@lingui/core/macro';
import { useQuery } from '@tanstack/react-query';
import { getFormattingLocale } from '../../../i18n/formattingLocale';
import {
  listMetadataProviderEvents,
  type MetadataProviderEvent,
} from '../../../platform/admin/metadataApi';
import { queryKeys } from '../../../platform/query/keys';

// Events have no shared run identifier. Only time a single request and terminal
// event for the same entity and actor, dropping repeated or truncated pairs.
function summarize(events: MetadataProviderEvent[]) {
  const pairs = new Map<string, number[]>();
  const limits: number[] = [];
  for (const event of events) {
    const when = Date.parse(event.occurredAt);
    if (!Number.isFinite(when)) continue;
    const failed = event.action === 'run_failed';
    if (failed && (event.detail as { code?: unknown } | null)?.code === 'rate_limited')
      limits.push(when);
    if (
      !event.entityId ||
      !(failed || event.action === 'run_completed' || event.action === 'run_requested')
    )
      continue;
    const key = JSON.stringify([event.entityId, event.actor]);
    const pair = pairs.get(key) ?? [];
    // A repeated phase makes the entire sample for this entity ambiguous.
    const phase = event.action === 'run_requested' ? 0 : 1;
    pair[phase] = pair[phase] === undefined ? when : NaN;
    pairs.set(key, pair);
  }
  const times = Array.from(pairs.values(), ([start, end]) => end - start)
    .filter((ms) => ms > 0)
    .sort((a, b) => a - b);
  const mid = Math.floor(times.length / 2);
  const median = !times.length
    ? 0
    : times.length % 2
      ? times[mid]
      : (times[mid - 1] + times[mid]) / 2;
  return {
    limits: limits.sort((a, b) => b - a),
    median,
    samples: times.length,
    count: events.length,
  };
}

export default function ProviderHistory({
  libraryId,
  providerId,
}: {
  libraryId: string;
  providerId: string;
}) {
  const query = useQuery({
    queryKey: queryKeys.metadataProviderEvents(libraryId, providerId),
    queryFn: async ({ signal }) =>
      summarize(
        (await listMetadataProviderEvents(libraryId, providerId, signal)).filter(
          (event) => event.libraryId === libraryId && event.providerId === providerId
        )
      ),
    staleTime: 30_000,
    refetchInterval: 60_000,
  });
  if (query.isError) return <p role="alert">{t`Could not load lookup history.`}</p>;
  if (!query.data) return <p role="status">{t`Loading…`}</p>;
  const { limits, median, samples, count } = query.data;
  const locale = getFormattingLocale();
  const ms = Math.round(median).toLocaleString(locale);
  return (
    <div className="space-y-2">
      <p>{t`Recent events: ${count} · Rate limits: ${limits.length}`}</p>
      <p>
        {samples
          ? t`Median lookup time: ${ms} ms (${samples} timed)`
          : t`No complete timing samples.`}
      </p>
      <p className="text-pearl-400">{t`Timing includes retries and local processing. Only unique request and result pairs are timed.`}</p>
      {limits.length > 0 && (
        <ol className="max-h-32 overflow-auto text-amber-200">
          {limits.map((value, index) => (
            <li key={index}>
              {new Date(value).toLocaleString(locale)} · {t`Rate limited (429)`}
            </li>
          ))}
        </ol>
      )}
    </div>
  );
}
