import { useState } from 'react';
import { ClockIcon, EyeSlashIcon, ListBulletIcon, PlusIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';
import { useQuery, useQueryClient } from '@tanstack/react-query';

import { useSettings } from '../app/context/SettingsProvider';
import { useSessionHistory } from '../hooks/useSessionHistory';
import { getFormattingLocale } from '../i18n/formattingLocale';
import { useAppLocale } from '../i18n/LinguiAppProvider';
import { SESSION_MODES } from '../modules/user-data/sessionMode';
import { accountBoundRequest } from '../modules/user-data/clearGenerations';
import { markUnwatched } from '../modules/user-data/viewingHistory';
import { readAccountQuery, readingFor, useAccountKey } from '../platform/query/accountQueries';
import { queryKeys } from '../platform/query/keys';
import { useQueryPlaylistFolders } from '../platform/query/playlistFoldersQueryOptions';
import { isSceneWatched } from '../platform/velvet/accountCollectionsSdk';
import { userDataStatusQueryOptions } from '../platform/velvet/userDataCapability';
import type { CanonicalSceneListItem } from '../platform/velvet/canonicalScenesSdk';
import { CardAction } from './CardAction';
import { isWatchlistName } from './watchlistNames';

type Props = { scene: Pick<CanonicalSceneListItem, 'id' | 'libraryId'>; close: () => void };
const keepOpen = () => {};

function PlayHistory({ id }: { id: string }) {
  const { locale } = useAppLocale();
  const { history } = useSessionHistory();
  const entry = history.find((item) => item.id === id && !item.unavailable);
  const date = entry && new Date(entry.viewedAt);
  return (
    <div role="status" className="px-4 pb-2 text-sm text-pearl-300">
      {entry && date && Number.isFinite(date.getTime()) ? (
        <>
          <p>
            {t`Last played`}{' '}
            <time dateTime={date.toISOString()}>
              {date.toLocaleString(getFormattingLocale(locale), {
                dateStyle: 'medium',
                timeStyle: 'short',
              })}
            </time>
          </p>
          {entry.playCount != null && <p>{t`Plays: ${entry.playCount}`}</p>}
        </>
      ) : (
        t`No viewing history yet`
      )}
    </div>
  );
}

export function ListChoices({ scene, close }: Props) {
  const account = useAccountKey();
  const client = useQueryClient();
  const lists = useQueryPlaylistFolders(account);
  if (lists.isError)
    return (
      <CardAction
        icon={ListBulletIcon}
        label={t`Retry loading lists`}
        run={() => lists.refetch()}
        close={keepOpen}
      />
    );
  if (lists.isPending) return <p role="status" className="px-4 text-sm">{t`Loading…`}</p>;
  const watchlist = t`Watchlist`;
  const add = async (listId?: string) => {
    const { addPlaylistItem, createPlaylistWithItem, invalidatePlaylistCaches } =
      await import('../platform/query/playlistQueryOptions');
    const id = await readAccountQuery(account, async () => {
      if (!listId) return createPlaylistWithItem(watchlist, scene.id);
      await addPlaylistItem(listId, scene.id);
      return listId;
    });
    await invalidatePlaylistCaches(client, id);
  };
  return (
    <div className="ps-3">
      {!lists.data.some(({ name }) => isWatchlistName(name)) && (
        <CardAction
          label={t`Create Watchlist and add`}
          icon={PlusIcon}
          success={t`Saved to list`}
          run={() => add()}
          close={close}
        />
      )}
      {lists.data.map(({ id, name }) => (
        <CardAction
          key={id}
          label={name}
          success={t`Saved to list`}
          icon={PlusIcon}
          run={() => add(id)}
          close={close}
        />
      ))}
    </div>
  );
}

/** Offered once the plugin keeps watched marks (home-rails.v13), for every scene that has one. */
function MarkUnwatched({ id, close }: { id: string; close: () => void }) {
  const account = useAccountKey();
  const { sessionMode } = useSettings();
  const { history } = useSessionHistory();
  const status = useQuery(userDataStatusQueryOptions(5 * 60_000));
  const offered = status.data?.watchedFilterAvailable && sessionMode !== SESSION_MODES.GHOST;
  const recent = history.some((entry) => entry.id === id);
  // Only the server knows about a scene that has left the history.
  const older = useQuery({
    queryKey: queryKeys.sceneWatched(id, account),
    queryFn: readingFor(account, (token) => isSceneWatched(id, accountBoundRequest(token))),
    enabled: Boolean(offered && !recent && account.settled && account.subject),
    staleTime: 0,
    gcTime: 0,
    retry: false,
  });
  if (!offered || !(recent || older.data)) return null;
  return (
    <CardAction
      label={t`Mark as unwatched`}
      icon={EyeSlashIcon}
      close={close}
      run={async () => {
        await markUnwatched(id);
        await older.refetch();
      }}
    />
  );
}

/** The scene's own history: what is known about it, and the way to take it out. Mounted in an open menu. */
export function HistoryActions({ id, close }: { id: string; close: () => void }) {
  const { sessionMode } = useSettings();
  const [open, setOpen] = useState(false);
  if (sessionMode === SESSION_MODES.GHOST) return null;
  return (
    <>
      <CardAction
        label={t`View play history`}
        expanded={open}
        icon={ClockIcon}
        close={keepOpen}
        run={() => setOpen(!open)}
      />
      {open && <PlayHistory id={id} />}
      <MarkUnwatched id={id} close={close} />
    </>
  );
}

export default function PersonalCardActions({ scene, close }: Props) {
  const account = useAccountKey();
  const [listsOpen, setListsOpen] = useState(false);
  const [openedFor] = useState(account.epoch);
  if (!account.settled || openedFor !== account.epoch || !scene.id || !scene.libraryId) return null;
  return (
    <>
      {account.subject && (
        <>
          <CardAction
            label={t`Add to list`}
            expanded={listsOpen}
            icon={ListBulletIcon}
            close={keepOpen}
            run={() => setListsOpen(!listsOpen)}
          />
          {listsOpen && <ListChoices scene={scene} close={close} />}
        </>
      )}
      <HistoryActions id={scene.id} close={close} />
    </>
  );
}
