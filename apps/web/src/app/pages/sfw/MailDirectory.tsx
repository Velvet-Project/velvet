import { canonicalVideoFilter } from '../../../utils/canonicalVideoFilter';
import { useSettings } from '../../context/SettingsProvider';
import { getProxyPath } from '../../../utils/media';
import PolicyImage from '../../../components/PolicyImage';
import { useCallback } from 'react';
import { useInfiniteQuery, useQueryClient } from '@tanstack/react-query';
import { useBlockedEntities } from '../../../hooks/useBlockedEntities';
import { useDebouncedValue } from '../../../hooks/useDebouncedValue';
import { listEntityViews } from '../../../platform/velvet/catalogViewModels';
import {
  isDirectoryCursorExpired,
  useDirectoryCursorRestart,
} from '../../../platform/velvet/directoryCursor';
import { queryKeys } from '../../../platform/query/keys';

import { useSFWSearch } from '../../../components/sfw/SFWContext';
import { t } from '@lingui/core/macro';
type Entry = Awaited<ReturnType<typeof listEntityViews>>['entities'][number];
function MailDirectory({
  kind,
  title,
  video,
  children,
}: {
  kind: 'performer' | 'studio' | 'tag';
  title: string;
  video?: 'vr' | 'flat';
  children: (item: Entry) => React.ReactNode;
}) {
  const { searchQuery: search } = useSFWSearch();
  const query = useDebouncedValue(search.trim(), 250);
  const blocked = useBlockedEntities(kind);
  const queryClient = useQueryClient();
  const queryKey = queryKeys.mailDirectory(kind, query, video, blocked);
  const scope = JSON.stringify(queryKey);
  const directory = useInfiniteQuery({
    queryKey,
    initialPageParam: null as string | null,
    queryFn: ({ signal, pageParam }) =>
      listEntityViews(kind, pageParam, signal, 50, query, 'name', { video, ...blocked }),
    getNextPageParam: (page) => page.nextCursor || undefined,
  });

  // A list left open longer than Core keeps its order cannot go on from there: it starts again.
  const restart = useCallback(
    () => queryClient.resetQueries({ queryKey: JSON.parse(scope) as unknown[], exact: true }),
    [queryClient, scope]
  );
  const walk = useDirectoryCursorRestart(directory, restart, scope);
  const expired = isDirectoryCursorExpired(directory.error);
  const failed = directory.isError && (!expired || walk.exhausted);

  const first = directory.data?.pages[0];
  return (
    <div className="flex flex-col h-full">
      <h2 className="px-6 py-3 bg-gray-50 border-b text-sm font-medium text-gray-700">
        {title}
        {first?.total ? ' (' + first.total.toLocaleString() + ')' : null}
      </h2>
      <div className="flex-1 overflow-y-auto" aria-busy={directory.isFetching}>
        {directory.data?.pages.map((page) =>
          page.entities.map((item) => (
            <div
              key={item.id}
              className="flex items-center gap-4 px-6 py-3 border-b border-gray-100 hover:bg-gray-50"
            >
              {children(item)}
              {item.sceneCount ? (
                <span className="text-xs text-gray-500 tabular-nums">{item.sceneCount}</span>
              ) : null}
            </div>
          ))
        )}
        {directory.isLoading ? (
          <p className="p-6">{t`Loading...`}</p>
        ) : first?.entities.length === 0 ? (
          <p className="p-6">{t`No results`}</p>
        ) : null}
        {failed && <p role="alert" className="px-6">{t`Could not load results.`}</p>}
        {(directory.hasNextPage || failed) && (
          <button
            disabled={directory.isFetching || walk.restarting}
            className="min-h-11 w-full text-blue-700"
            onClick={() =>
              void (expired
                ? walk.retry()
                : directory.isError && !directory.isFetchNextPageError
                  ? directory.refetch()
                  : directory.fetchNextPage())
            }
          >
            {failed ? t`Try again` : t`Load more`}
          </button>
        )}
      </div>
    </div>
  );
}

export function SFWContacts() {
  return (
    <MailDirectory kind="performer" title={t`Contacts`}>
      {(performer) => {
        const avatarUrl = performer.image_path ? getProxyPath(performer.image_path) : null;
        const contactName = performer.name?.trim() || 'Unknown contact';
        const initials = contactName
          .split(' ')
          .slice(0, 2)
          .map((n) => n[0])
          .join('')
          .toUpperCase();
        const emailAddress =
          contactName === 'Unknown contact'
            ? 'unknown@contacts.com'
            : contactName.toLowerCase().replace(/\s+/g, '.') + '@contacts.com';

        return (
          <>
            {' '}
            {/* Avatar */}
            <div className="h-10 w-10 rounded-full flex-shrink-0 overflow-hidden bg-gray-200 flex items-center justify-center">
              {avatarUrl ? (
                <PolicyImage
                  src={avatarUrl}
                  alt={contactName}
                  className="h-full w-full object-cover"
                />
              ) : (
                <span className="text-gray-600 text-sm font-medium">{initials}</span>
              )}
            </div>
            {/* Name and email */}
            <div className="flex-1 min-w-0">
              <div className="text-sm font-medium text-gray-900 truncate">{contactName}</div>
              <div className="text-xs text-gray-500 truncate">{emailAddress}</div>
            </div>
          </>
        );
      }}
    </MailDirectory>
  );
}

export function SFWSenders() {
  return (
    <MailDirectory
      kind="studio"
      title={t`Senders`}
      video={canonicalVideoFilter(useSettings().vrFilter)}
    >
      {(studio) => {
        const avatarUrl = studio.image_path ? getProxyPath(studio.image_path) : null;
        const senderName = studio.name?.trim() || 'Unknown sender';
        const initials = senderName.slice(0, 2).toUpperCase();
        const emailDomain =
          senderName === 'Unknown sender'
            ? 'unknown.com'
            : senderName.toLowerCase().replace(/[^a-z0-9]/g, '') + '.com';

        return (
          <>
            {' '}
            {/* Logo / Avatar */}
            <div className="h-10 w-10 rounded-lg flex-shrink-0 overflow-hidden bg-gray-100 border border-gray-200 flex items-center justify-center">
              {avatarUrl ? (
                <PolicyImage
                  src={avatarUrl}
                  alt={senderName}
                  className="h-full w-full object-cover"
                />
              ) : (
                <span className="text-gray-600 text-xs font-semibold">{initials}</span>
              )}
            </div>
            {/* Name and domain */}
            <div className="flex-1 min-w-0">
              <div className="text-sm font-medium text-gray-900 truncate">{senderName}</div>
              <div className="text-xs text-gray-500 truncate">
                {t`noreply@`}
                {emailDomain}
              </div>
            </div>
          </>
        );
      }}
    </MailDirectory>
  );
}

export function SFWLabels() {
  return (
    <MailDirectory kind="tag" title={t`Labels`}>
      {(tag) => (
        <>
          <span className="rounded-full bg-blue-100 text-blue-700 px-3 py-1 truncate text-sm">
            {tag.name}
          </span>
          <span className="flex-1 text-xs text-gray-500 truncate">{tag.description}</span>
        </>
      )}
    </MailDirectory>
  );
}
