import React, { useEffect, useState } from 'react';
import { useNavigate } from '@tanstack/react-router';
import { keepPreviousData, useMutation, useQuery } from '@tanstack/react-query';
import { PlayIcon } from '@heroicons/react/24/solid';
import { t } from '@lingui/core/macro';
import {
  getProvisionalPlayback,
  listProvisionalTitles,
  prioritizeProvisionalPlayback,
  type ProvisionalPlayback,
  type ProvisionalTitle,
} from '../../platform/velvet/generated';
import { callVelvetSdk, compatibleVelvetSignal } from '../../platform/velvet/sdkTransport';
import { queryKeys } from '../../platform/query/keys';
import { useAccountKey } from '../../platform/query/accountQueries';
import { useDebouncedValue } from '../../hooks/useDebouncedValue';
import { getFormattingLocale } from '../../i18n/formattingLocale';

interface Props {
  libraryId: string;
  kind: 'scene' | 'film';
  scanning: boolean;
  onWaiting: (waiting: boolean) => void;
}

const waiting = (state?: ProvisionalPlayback) =>
  state && ['queued', 'verifying', 'inspecting'].includes(state.status);

const statusText = (state?: ProvisionalPlayback) => {
  switch (state?.status) {
    case 'queued':
      return t`Waiting for a verification slot…`;
    case 'verifying':
      return t`Verifying this video…`;
    case 'inspecting':
      return t`Checking video format…`;
    case 'busy':
      return t`The verification queue is full. Try again shortly.`;
    case 'unavailable':
      return t`This video is unavailable.`;
    default:
      return t`Preparing playback…`;
  }
};

const TitleInfo = ({ item }: { item: ProvisionalTitle }) => {
  const locale = getFormattingLocale();
  const release = item.releaseDate
    ? new Date(item.releaseDate).toLocaleDateString(locale, {
        dateStyle: 'medium',
        timeZone: 'UTC',
      })
    : item.releaseYear;
  const size =
    (item.sizeBytes / 1e9).toLocaleString(locale, { maximumSignificantDigits: 3 }) + ' GB';
  const details = [item.studioName, release, item.resolution, size].filter(Boolean).join(' · ');
  const performers = item.performerNames?.join(', ');
  return (
    <div className="min-w-0">
      <p className="truncate text-sm font-medium" title={item.title}>
        {item.title}
      </p>
      <p className="truncate text-xs text-pearl-400" title={details}>
        {details}
      </p>
      {performers && (
        <p className="truncate text-xs text-pearl-400" title={performers}>
          {performers}
        </p>
      )}
    </div>
  );
};

const ProvisionalTitles = (props: Props) => {
  const { epoch } = useAccountKey();
  return <TitleShelf {...props} key={epoch} epoch={epoch} />;
};

const TitleShelf = ({ libraryId, kind, scanning, onWaiting, epoch }: Props & { epoch: number }) => {
  const navigate = useNavigate();
  const [pages, setPages] = useState<string[]>([]);
  const [term, setTerm] = useState('');
  const search = useDebouncedValue(term.trim(), 250);
  const editing = term.trim() !== search;
  const cursor = pages.at(-1);
  const list = useQuery({
    queryKey: queryKeys.provisionalTitles(libraryId, epoch, kind, search, cursor),
    queryFn: ({ signal }) =>
      callVelvetSdk(() =>
        listProvisionalTitles({
          path: { libraryId },
          query: { contentType: kind, limit: 6, cursor, q: search || undefined },
          signal: compatibleVelvetSignal(signal),
          throwOnError: true,
        })
      ),
    enabled: scanning && !editing,
    // Keep the search field mounted when a clear or page change refetches.
    placeholderData: keepPreviousData,
    retry: false,
    gcTime: 0,
    refetchInterval: 30_000,
  });
  const play = useMutation({
    mutationFn: (title: ProvisionalTitle) =>
      callVelvetSdk(() =>
        prioritizeProvisionalPlayback({
          path: { libraryId, titleId: title.id },
          throwOnError: true,
        })
      ),
  });
  const [selected, setSelected] = useState<ProvisionalTitle>();
  const check = useQuery({
    queryKey: queryKeys.provisionalPlayback(libraryId, epoch, selected?.id, play.submittedAt),
    queryFn: ({ signal }) =>
      callVelvetSdk(() =>
        getProvisionalPlayback({
          path: { libraryId, titleId: selected!.id },
          signal: compatibleVelvetSignal(signal),
          throwOnError: true,
        })
      ),
    enabled: !!selected && !!waiting(play.data),
    gcTime: 0,
    retry: 1,
    refetchInterval: ({ state }) => (waiting(state.data) && !state.error ? 2500 : false),
  });
  const state = check.data ?? play.data;
  const failed = play.isError || check.isError;
  useEffect(() => {
    if (selected && state?.status === 'ready' && state.sceneId && !failed)
      void navigate({ to: '/scene/$id', params: { id: state.sceneId } });
  }, [state, navigate, failed, selected]);
  useEffect(() => () => onWaiting(false), [onWaiting]);

  const items = list.data?.items ?? [];
  const next = list.data?.nextCursor;
  if (
    !selected &&
    !items.length &&
    !cursor &&
    !term &&
    !search &&
    !list.isError &&
    !list.isPlaceholderData
  )
    return null;
  const action =
    'min-h-11 rounded-md px-3 text-sm font-medium text-crimson-300 hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400';
  return (
    <section
      aria-label={t`Newly found`}
      className="mt-4 rounded-lg border border-noir-700 bg-noir-900 px-4 py-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="font-semibold text-pearl-100">{t`Newly found`}</h2>
        {!selected && (
          <input
            type="search"
            maxLength={200}
            className="min-h-11 w-full rounded-md border border-noir-700 bg-noir-950 px-3 text-sm focus-visible:ring-2 focus-visible:ring-crimson-400 ms-auto sm:w-72"
            placeholder={t`Search…`}
            aria-label={t`Search`}
            value={term}
            onChange={(event) => {
              setTerm(event.currentTarget.value);
              setPages([]);
            }}
          />
        )}
        {!selected && !editing && !list.isPlaceholderData && (cursor || next) && (
          <div className="flex">
            {cursor && (
              <button
                type="button"
                className={action}
                onClick={() => setPages(pages.slice(0, -1))}
              >{t`Previous`}</button>
            )}
            {next && (
              <button
                type="button"
                className={action}
                onClick={() => setPages([...pages, next])}
              >{t`Next`}</button>
            )}
          </div>
        )}
      </div>
      {selected ? (
        <div className="mt-2 flex items-center justify-between gap-3">
          <div className="min-w-0">
            <p className="truncate text-sm font-medium">{selected.title}</p>
            <p role="status" className="mt-1 text-sm text-pearl-400">
              {failed ? t`Could not prepare this video. Try again.` : statusText(state)}
            </p>
          </div>
          <button
            type="button"
            className={action + ' shrink-0'}
            onClick={() => {
              setSelected(undefined);
              play.reset();
              onWaiting(false);
            }}
          >
            {failed || state?.status === 'busy' || state?.status === 'unavailable'
              ? t`Close`
              : t`Stop waiting`}
          </button>
        </div>
      ) : (
        <>
          <p className="text-sm text-pearl-400">{t`Titles come from filenames. Play prioritizes verification and opens the video when ready.`}</p>
          {editing || list.isLoading || list.isPlaceholderData ? (
            <p role="status" className="py-3 text-sm text-pearl-400">{t`Loading…`}</p>
          ) : list.isError ? (
            <p role="alert" className="text-sm text-pearl-400">
              {t`Could not load results.`}
              <button
                type="button"
                className={action}
                onClick={() => void list.refetch()}
              >{t`Retry`}</button>
            </p>
          ) : !items.length ? (
            <p role="status" className="py-3 text-sm text-pearl-400">{t`No matches.`}</p>
          ) : (
            <ul className="mt-2 grid gap-x-4 sm:grid-cols-2 lg:grid-cols-3">
              {items.map((item) => (
                <li
                  key={item.id}
                  className="flex min-w-0 items-center justify-between gap-2 border-t border-noir-800 py-2"
                >
                  <TitleInfo item={item} />
                  <button
                    type="button"
                    aria-label={t`Play ${item.title}`}
                    className={action + ' flex shrink-0 items-center gap-1'}
                    onClick={() => {
                      onWaiting(true);
                      setSelected(item);
                      play.mutate(item);
                    }}
                  >
                    <PlayIcon aria-hidden="true" className="h-4 w-4" />
                    {t`Play`}
                  </button>
                </li>
              ))}
            </ul>
          )}
        </>
      )}
    </section>
  );
};

export default ProvisionalTitles;
