import { useBrowseReady } from '../../platform/performance/useJourney';
import React, { useState } from 'react';
import { Link } from '@tanstack/react-router';
import { useMutation } from '@tanstack/react-query';
import { t } from '@lingui/core/macro';
import { useLingui } from '@lingui/react';
import { ArrowPathIcon, BellIcon } from '@heroicons/react/24/outline';
import { getFormattingLocale } from '../../i18n/formattingLocale';
import CollectionNavigation from '../../components/CollectionNavigation';
import { useReleaseFollowing } from '../../modules/user-data/useReleaseFollowing';
import {
  checkBrowserReleaseFollowing,
  exportReleaseFollowing,
  updateReleaseFollowing,
} from '../../modules/user-data/releaseFollowing';
import type { ReleaseInboxItem } from '../../platform/velvet/releaseFollowingSdk';

const statusLabel = (status: string): string => {
  if (status === 'ok') return t`Up to date`;
  if (status === 'queued') return t`Waiting for first check`;
  if (status === 'permission_denied') return t`JavDB blocked this check. We’ll try again later.`;
  if (status === 'authentication_failed') return t`JavDB requires sign-in.`;
  if (status === 'plugin_unavailable') return t`Ask an administrator to enable or update JavDB.`;
  if (status === 'rate_limited') return t`Waiting for JavDB. We’ll try again later.`;
  return t`Could not check for releases. We’ll try again later.`;
};
const button =
  'inline-flex min-h-[44px] items-center justify-center gap-2 rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50';
export default function NewReleases() {
  const { i18n } = useLingui();
  const data = useReleaseFollowing();
  const [filter, setFilter] = useState<'new' | 'wanted' | 'ignored' | 'all'>('new');
  const [exportError, setExportError] = useState('');
  const change = useMutation({
    mutationFn: (command: Parameters<typeof updateReleaseFollowing>[0]) =>
      updateReleaseFollowing(command),
    onSuccess: () => data.refetch(),
  });
  const refresh = useMutation({
    mutationFn: async () => {
      await checkBrowserReleaseFollowing();
      await data.refetch();
    },
  });
  useBrowseReady(data.isSuccess);
  const follows = data.data?.follows ?? [];
  const releases = data.data?.items ?? [];
  const items = releases.filter((item) => filter === 'all' || item.state === filter);
  const date = (raw: string) =>
    new Date(raw).toLocaleString(getFormattingLocale(i18n.locale), {
      dateStyle: 'medium',
      timeStyle: 'short',
    });
  const download = async () => {
    try {
      const snapshot = await exportReleaseFollowing();
      const url = URL.createObjectURL(
        new Blob([JSON.stringify(snapshot, null, 2)], { type: 'application/json' })
      );
      const link = document.createElement('a');
      link.href = url;
      link.download = 'velvet-release-following.json';
      link.click();
      URL.revokeObjectURL(url);
      setExportError('');
    } catch {
      setExportError(t`Release data could not be exported.`);
    }
  };
  const stateLabel = (state: ReleaseInboxItem['state']) =>
    state === 'wanted' ? t`Wanted` : state === 'ignored' ? t`Ignored` : t`New`;
  return (
    <article className="mx-auto min-h-screen max-w-7xl bg-noir-950 px-4 py-8 pb-24 text-pearl-100">
      <header className="mb-8 flex flex-wrap items-center justify-between gap-4">
        <div className="flex min-w-0 items-center gap-3">
          <BellIcon className="h-6 w-6 shrink-0 text-crimson-400" aria-hidden="true" />
          <div>
            <h1 className="font-display text-2xl text-pearl-50">{t`New releases`}</h1>
            <p className="mt-1 text-sm text-pearl-400">{t`From performers you follow`}</p>
          </div>
        </div>
        <button
          type="button"
          className={button}
          disabled={refresh.isPending || data.isPending}
          onClick={() => refresh.mutate()}
        >
          <ArrowPathIcon className="h-4 w-4" aria-hidden="true" />
          {refresh.isPending ? t`Refreshing…` : t`Refresh`}
        </button>
      </header>
      <CollectionNavigation active="releases" />
      {(data.error ?? change.error ?? refresh.error) && (
        <p role="alert" className="mt-5 text-sm text-crimson-300">
          {(data.error ?? change.error ?? refresh.error)?.message}
        </p>
      )}
      {data.isPending ? (
        <p role="status" className="mt-6 text-sm text-pearl-400">{t`Loading releases…`}</p>
      ) : data.data ? (
        <>
          {follows.length > 0 && (
            <details className="mb-6 border-b border-noir-700 pb-3">
              <summary className="min-h-[44px] cursor-pointer py-3 text-sm font-medium text-pearl-300 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400">
                {t`Following (${follows.length})`}
              </summary>
              <ul className="divide-y divide-noir-700">
                {follows.map((follow) => (
                  <li
                    key={follow.id}
                    className="flex flex-wrap items-center justify-between gap-3 py-3"
                  >
                    <div className="min-w-0 flex-1">
                      <Link
                        to="/performer/$id"
                        params={{ id: follow.performerId }}
                        className="break-words text-sm font-medium text-pearl-100 underline-offset-4 hover:underline"
                      >
                        {follow.name}
                      </Link>
                      <p className="mt-1 text-sm text-pearl-400">{statusLabel(follow.status)}</p>
                      <p className="mt-1 text-xs text-pearl-400">
                        {follow.lastCheckedAt
                          ? t`Last checked ${date(follow.lastCheckedAt)} · Next check ${date(follow.nextCheckAt)}`
                          : t`Next check ${date(follow.nextCheckAt)}`}
                      </p>
                    </div>
                    <button
                      type="button"
                      className={button}
                      disabled={change.isPending}
                      onClick={() => change.mutate({ operation: 'unfollow', followId: follow.id })}
                      aria-label={t`Stop following ${follow.name}`}
                    >{t`Stop following`}</button>
                  </li>
                ))}
              </ul>
            </details>
          )}
          <nav
            aria-label={t`Release filters`}
            className="mb-6 grid grid-cols-2 gap-2 border-b border-noir-700 pb-4 sm:flex sm:flex-wrap sm:gap-0.5 sm:pb-0"
          >
            {(['new', 'wanted', 'ignored', 'all'] as const).map((value) => (
              <button
                type="button"
                key={value}
                aria-pressed={filter === value}
                onClick={() => setFilter(value)}
                aria-label={value === 'all' ? t`All` : stateLabel(value)}
                className={`relative flex min-h-[44px] items-center justify-between gap-3 rounded-lg border px-3 py-3 text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 sm:justify-start sm:rounded-none sm:border-0 sm:py-2.5 ${filter === value ? 'border-crimson-500/30 bg-crimson-600/15 text-pearl-50 sm:bg-transparent' : 'border-noir-700 bg-noir-850 text-pearl-400 hover:text-pearl-200'}`}
              >
                <span>{value === 'all' ? t`All` : stateLabel(value)}</span>
                <span
                  aria-hidden="true"
                  className={`rounded-full px-2 py-0.5 text-xs tabular-nums ${filter === value ? 'bg-crimson-600/80 text-pearl-50' : 'bg-noir-800 text-pearl-400'}`}
                >
                  {value === 'all'
                    ? releases.length
                    : releases.filter((item) => item.state === value).length}
                </span>
                {filter === value && (
                  <span className="absolute bottom-0 inset-x-2 hidden h-0.5 rounded-full bg-crimson-500 sm:block" />
                )}
              </button>
            ))}
          </nav>
          {items.length === 0 ? (
            <div
              role="status"
              className="flex min-h-[300px] flex-col items-center justify-center rounded-lg border border-noir-700 bg-noir-850 px-6 py-10 text-center"
            >
              <BellIcon className="mb-4 h-10 w-10 text-pearl-400" aria-hidden="true" />
              <h2 className="text-lg font-medium text-pearl-50">
                {releases.length === 0 ? t`No releases yet` : t`No releases in this view`}
              </h2>
              {follows.length === 0 && releases.length === 0 ? (
                <>
                  <p className="mt-2 max-w-md text-sm text-pearl-400">{t`Follow releases on a performer’s profile to see what’s new.`}</p>
                  <Link to="/performers" className={`${button} mt-5`}>{t`Browse performers`}</Link>
                </>
              ) : releases.length === 0 ? (
                <p className="mt-2 max-w-md text-sm text-pearl-400">{t`New releases will appear after your followed performers are checked.`}</p>
              ) : null}
            </div>
          ) : (
            <ul className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
              {items.map((item) => (
                <li
                  key={item.externalId}
                  className="flex min-w-0 flex-col rounded-lg border border-noir-700 bg-noir-850 p-4"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-pearl-400">
                    <span>{item.code}</span>
                    <time dateTime={item.date}>{item.date}</time>
                  </div>
                  <h2 className="mt-3 break-words text-base font-medium leading-6 text-pearl-100">
                    {item.title}
                  </h2>
                  <p className="mt-2 text-xs text-pearl-400">
                    {item.followIds
                      .map((id) => data.data?.follows.find((f) => f.id === id)?.name)
                      .filter(Boolean)
                      .join(', ')}
                  </p>
                  <div className="mt-auto flex flex-wrap items-center justify-between gap-2 pt-5">
                    <a
                      href={`https://javdb.com/v/${encodeURIComponent(item.externalId)}`}
                      target="_blank"
                      rel="noreferrer"
                      className="inline-flex min-h-[44px] items-center text-sm text-crimson-300 underline underline-offset-4"
                    >{t`View on JavDB`}</a>
                    {item.sceneId && (
                      <Link
                        to="/scene/$id"
                        params={{ id: item.sceneId }}
                        className={button}
                      >{t`In your library`}</Link>
                    )}
                    <label className="text-xs text-pearl-400">
                      <span className="sr-only">{t`Release choice for ${item.code}`}</span>
                      <select
                        aria-label={t`Release choice for ${item.code}`}
                        value={item.state}
                        disabled={change.isPending}
                        onChange={(event) =>
                          change.mutate({
                            operation: 'state',
                            externalId: item.externalId,
                            state: event.target.value as ReleaseInboxItem['state'],
                          })
                        }
                        className="min-h-[44px] rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-200 focus-visible:ring-2 focus-visible:ring-crimson-400"
                      >
                        <option value="new">{t`New`}</option>
                        <option value="wanted">{t`Wanted`}</option>
                        <option value="ignored">{t`Ignored`}</option>
                      </select>
                    </label>
                  </div>
                </li>
              ))}
            </ul>
          )}
          <details className="mt-8 border-t border-noir-700 pt-3">
            <summary className="cursor-pointer py-3 text-sm text-pearl-400">{t`Release data`}</summary>
            <p className="mb-3 text-sm text-pearl-400">
              {data.data.home === 'core' ? t`Saved on this server` : t`Saved in this browser`}
            </p>
            <div className="flex flex-wrap gap-3">
              <button
                type="button"
                className={button}
                onClick={() => void download()}
              >{t`Export release data`}</button>
              <button
                type="button"
                className={button}
                disabled={change.isPending}
                onClick={() => {
                  if (window.confirm(t`Clear all release follows and discoveries?`))
                    change.mutate({ operation: 'erase' });
                }}
              >{t`Clear release data`}</button>
            </div>
            {exportError && (
              <p role="alert" className="mt-3 text-sm text-crimson-300">
                {exportError}
              </p>
            )}
          </details>
        </>
      ) : null}
    </article>
  );
}
