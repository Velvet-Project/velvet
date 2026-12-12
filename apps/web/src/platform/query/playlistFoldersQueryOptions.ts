import { queryOptions, useQuery } from '@tanstack/react-query';

import { currentAccountKey, readAccountQuery } from './accountQueries';
import { queryKeys } from './keys';

export const playlistFoldersQueryOptions = (account = currentAccountKey()) =>
  queryOptions({
    queryKey: queryKeys.playlistFolders(account),
    queryFn: () =>
      readAccountQuery(account, async (token) => {
        const { listPlaylistFolders } = await import('./playlistQueryOptions');
        return listPlaylistFolders(token);
      }),
    staleTime: 30_000,
  });

export const useQueryPlaylistFolders = (account: ReturnType<typeof currentAccountKey>) =>
  useQuery({ ...playlistFoldersQueryOptions(account), enabled: account.settled });
