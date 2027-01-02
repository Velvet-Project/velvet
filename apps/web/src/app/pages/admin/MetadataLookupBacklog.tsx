import React from 'react';
import { useQueries } from '@tanstack/react-query';
import { Trans } from '@lingui/react/macro';
import { t } from '@lingui/core/macro';

import { pluginDisplayName } from '../../../platform/admin/pluginDisplayName';
import { getFormattingLocale } from '../../../i18n/formattingLocale';
import {
  metadataProviderBacklogQuery,
  type MetadataProviderBacklogItem,
} from '../../../platform/admin/metadataBacklog';

const ProviderHistory = React.lazy(() => import('./ProviderHistory'));

interface BacklogLibrary {
  id: string;
  name: string;
}

const formatWhen = (value?: string): string =>
  value
    ? new Intl.DateTimeFormat(getFormattingLocale(), {
        dateStyle: 'medium',
        timeStyle: 'short',
      }).format(new Date(value))
    : '—';

const formatCount = (value: number): string =>
  new Intl.NumberFormat(getFormattingLocale()).format(value);

// A completed request supersedes an earlier error. Review and no-match outcomes
// indicate a working connection, even though the job records them as failures.
function backlogEstimate(item: MetadataProviderBacklogItem, paused: boolean) {
  if (
    !item.overdue ||
    paused ||
    !item.enabled ||
    !item.outboundEnabled ||
    item.hold?.active ||
    !item.fetched24h
  )
    return null;
  const hours = (item.overdue * 24) / item.fetched24h;
  if (hours < 1) return t`Under 1 h`;
  if (hours < 48) return t`About ${formatCount(Math.ceil(hours))} h`;
  return t`About ${formatCount(Math.ceil(hours / 24))} days`;
}

const ProviderStatus = ({ item }: { item: MetadataProviderBacklogItem }) => {
  const active = item.hold?.active;
  const latestError =
    item.lastErrorAt &&
    (!item.lastSuccessAt || Date.parse(item.lastErrorAt) > Date.parse(item.lastSuccessAt))
      ? item.lastErrorCode
      : undefined;
  let label = t`No activity`;
  let tone = 'bg-noir-800 text-pearl-300';
  if (!item.enabled || !item.outboundEnabled) label = t`Off`;
  else if (active || latestError === 'rate_limited') {
    label =
      item.hold?.reason === 'rate_limited' || latestError === 'rate_limited'
        ? t`Rate limited (429)`
        : t`On hold`;
    tone = 'bg-amber-400/10 text-amber-200';
  } else if (latestError === 'match_review_required') label = t`Review required`;
  else if (latestError === 'no_match') label = t`No match`;
  else if (latestError) {
    label =
      latestError === 'invalid_result'
        ? t`Invalid response`
        : latestError === 'upstream_unavailable'
          ? t`Unavailable`
          : latestError === 'authentication_failed'
            ? t`Check credentials`
            : t`Error`;
    tone = 'bg-red-400/10 text-red-200';
  } else if (item.lastSuccessAt) {
    label = t`Successful`;
    tone = 'bg-emerald-400/10 text-emerald-200';
  }
  return (
    <span className={`inline-flex rounded px-2 py-1 text-xs font-medium ${tone}`}>{label}</span>
  );
};

// Subscribe to the shared backlog cache without creating another polling timer.
// Show a hold across any library, otherwise show the most recent event.
export const ConnectionStatus = ({
  providers,
}: {
  providers: { id: string; libraryId: string }[];
}) => {
  const queries = useQueries({
    queries: providers.map((provider) => ({
      ...metadataProviderBacklogQuery(provider.libraryId),
      enabled: false,
      refetchInterval: false as const,
    })),
  });
  const items = queries.flatMap((query, index) =>
    query.isError
      ? []
      : (query.data?.items.filter((item) => item.providerId === providers[index].id) ?? [])
  );
  const latest = (item: MetadataProviderBacklogItem) =>
    Math.max(Date.parse(item.lastErrorAt ?? '') || 0, Date.parse(item.lastSuccessAt ?? '') || 0);
  const current =
    items.find((item) => item.hold?.active) ?? items.sort((a, b) => latest(b) - latest(a))[0];
  return current ? <ProviderStatus item={current} /> : null;
};

/** Why a provider is held, in words; an unknown code is shown as it is. */
const holdReasonText = (reason: string): string => {
  if (reason === 'retry_after') return t`The service asked Velvet to wait until then.`;
  if (reason === 'rate_limited') return t`The service limited requests, so Velvet waits a minute.`;
  return t`Reason: ${reason}`;
};

const HoldCell: React.FC<{ item: MetadataProviderBacklogItem }> = ({ item }) => {
  const hold = item.hold;
  if (!hold) return <span className="text-pearl-500">{t`None`}</span>;
  if (!hold.active)
    return (
      <span className="text-pearl-400">
        <Trans>
          Ended <time dateTime={hold.until}>{formatWhen(hold.until)}</time>
        </Trans>
      </span>
    );
  const deferred = formatCount(hold.deferredTargets);
  return (
    <span className="text-amber-200">
      <Trans>
        Until <time dateTime={hold.until}>{formatWhen(hold.until)}</time>
      </Trans>
      {hold.reason ? <span className="block text-xs">{holdReasonText(hold.reason)}</span> : null}
      <span className="block text-xs">{t`${deferred} lookups wait for it to end`}</span>
    </span>
  );
};

/**
 * Each provider's lookup backlog per library: how many lookups are due and how far behind they
 * are, how many entities were fetched lately, the last success and error, and any Provider Hold.
 */
const MetadataLookupBacklog: React.FC<{
  libraries: BacklogLibrary[];
  providers: { id: string; libraryId: string; pluginId?: string | null }[];
}> = ({ libraries, providers }) => {
  const queries = useQueries({
    queries: libraries.map((library) => metadataProviderBacklogQuery(library.id)),
  });
  const [history, setHistory] = React.useState<string>();
  if (!libraries.length) return null;
  const paused = queries.some((query) => query.data?.metadataLookupsPaused);
  return (
    <div className="mt-8">
      <h3 className="text-sm font-medium text-pearl-100">
        <Trans>Lookup backlog</Trans>
      </h3>
      <p className="mt-1 text-xs leading-5 text-pearl-400">
        <Trans>
          Hourly averages count distinct successful lookups over 24 hours. History shows up to 100
          recent events per provider. Estimates assume the same pace and no new work.
        </Trans>
      </p>
      {paused ? (
        <p role="status" className="mt-2 text-sm text-amber-200">
          <Trans>Metadata lookups are paused. Resume them from Background activity.</Trans>
        </p>
      ) : null}
      {libraries.map((library, index) => {
        const query = queries[index];
        const items = query?.data?.items ?? [];
        return (
          <div key={library.id} className="mt-3">
            {libraries.length > 1 ? (
              <h4 className="text-xs font-medium uppercase tracking-wide text-pearl-400">
                {library.name}
              </h4>
            ) : null}
            {query?.isError ? (
              <p role="alert" className="mt-1 text-sm text-crimson-200">
                <Trans>The lookup backlog could not be loaded.</Trans>
              </p>
            ) : !query?.data ? (
              <p role="status" className="mt-1 text-sm text-pearl-400">{t`Loading…`}</p>
            ) : !items.length ? (
              <p className="mt-1 text-sm text-pearl-400">
                <Trans>No providers in this library.</Trans>
              </p>
            ) : (
              <ul
                aria-label={t`Lookup backlog for ${library.name}`}
                className="mt-3 divide-y divide-noir-700 rounded-lg border border-noir-700"
              >
                {items.map((item) => {
                  const key = JSON.stringify([library.id, item.providerId]);
                  const provider = providers.find(
                    (p) => p.id === item.providerId && p.libraryId === library.id
                  );
                  const name = pluginDisplayName(provider?.pluginId, item.name);
                  const expanded = key === history;
                  const estimate = backlogEstimate(item, Boolean(paused));
                  const rate = (item.fetched24h / 24).toLocaleString(getFormattingLocale(), {
                    maximumFractionDigits: 2,
                  });
                  return (
                    <li key={key} className="min-w-0 px-4 py-3 text-xs text-pearl-400 tabular-nums">
                      <div className="grid grid-cols-2 items-center gap-x-4 gap-y-2 lg:grid-cols-[minmax(0,1.3fr)_1fr_1fr_auto_auto]">
                        <div className="col-span-2 flex flex-wrap items-center gap-2 lg:col-span-1">
                          <strong className="break-words text-sm font-medium text-pearl-100">
                            {name}
                          </strong>
                          <ProviderStatus item={item} />
                        </div>
                        <div>
                          {t`Due now`}
                          <div className="mt-1 text-sm text-pearl-100">{t`${formatCount(item.overdue)} of ${formatCount(item.targets)}`}</div>
                          {estimate && <div>{estimate}</div>}
                        </div>
                        <div>
                          {t`Fetched (24 h / 7 d)`}
                          <div className="mt-1 text-sm text-pearl-100">
                            {formatCount(item.fetched24h)} / {formatCount(item.fetched7d)}
                          </div>
                        </div>
                        <div>{t`${rate} / hour`}</div>
                        <button
                          type="button"
                          className="flex min-h-11 items-center justify-end gap-3 text-crimson-300"
                          aria-expanded={expanded}
                          aria-label={t`Lookup history for ${name}`}
                          onClick={() => setHistory(expanded ? undefined : key)}
                        >
                          {t`History`}
                          <span aria-hidden="true">{expanded ? '−' : '+'}</span>
                        </button>
                      </div>
                      {item.hold?.active && (
                        <div className="mt-2">
                          <HoldCell item={item} />
                        </div>
                      )}
                      {expanded && (
                        <div className="mt-3 space-y-3 border-t border-noir-700 pt-3">
                          <dl className="grid grid-cols-2 gap-3 sm:grid-cols-3 [&_dd]:mt-1 [&_dd]:text-pearl-200">
                            <div>
                              <dt>{t`Oldest due`}</dt>
                              <dd>{formatWhen(item.oldestDueAt)}</dd>
                            </div>
                            <div>
                              <dt>{t`Last success`}</dt>
                              <dd>{formatWhen(item.lastSuccessAt)}</dd>
                            </div>
                            <div>
                              <dt>{t`Last error`}</dt>
                              <dd>
                                {formatWhen(item.lastErrorAt)}
                                <span className="block break-all text-pearl-400">
                                  {item.lastErrorCode}
                                </span>
                              </dd>
                            </div>
                          </dl>
                          {item.hold && !item.hold.active && (
                            <div>
                              {t`Hold`} · <HoldCell item={item} />
                            </div>
                          )}
                          <React.Suspense fallback={<p role="status">{t`Loading…`}</p>}>
                            <ProviderHistory libraryId={library.id} providerId={item.providerId} />
                          </React.Suspense>
                        </div>
                      )}
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
        );
      })}
    </div>
  );
};

export default MetadataLookupBacklog;
