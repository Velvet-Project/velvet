import { queryOptions, type QueryClient } from '@tanstack/react-query';

import { queryKeys } from '../query/keys';
import { defineAdminMutation } from './adminMutation';
import {
  cancelLibraryScan,
  isActiveLibraryScan,
  listLibraryScans,
  startLibraryScan,
  type ScanJob,
} from './libraryScansApi';
import { ACTIVE_SCAN_POLL_INTERVAL_MS } from './polling';

/** Newest scan first; polls while the newest scan is still running. */
export const libraryScansQuery = (libraryId: string | null | undefined) =>
  queryOptions({
    queryKey: queryKeys.libraryScans(libraryId ?? 'none'),
    queryFn: ({ signal }) => listLibraryScans(libraryId!, signal),
    enabled: Boolean(libraryId),
    refetchInterval: (query) =>
      query.state.data?.[0] && isActiveLibraryScan(query.state.data[0])
        ? ACTIVE_SCAN_POLL_INTERVAL_MS
        : false,
  });

const putScan = (client: QueryClient, job: ScanJob, position: 'front' | 'in-place'): void => {
  client.setQueryData<ScanJob[]>(queryKeys.libraryScans(job.libraryId), (current = []) =>
    position === 'front'
      ? [job, ...current.filter((item) => item.id !== job.id)]
      : current.map((item) => (item.id === job.id ? job : item))
  );
};

export interface StartLibraryScanVariables {
  libraryId: string;
  /** Omit to scan every enabled location. */
  sourceId?: string;
}

export const startLibraryScanMutation = defineAdminMutation({
  mutationFn: ({ libraryId, sourceId }: StartLibraryScanVariables) =>
    startLibraryScan(libraryId, sourceId),
  onSuccess: (client, job) => {
    putScan(client, job, 'front');
    void client.invalidateQueries({ queryKey: queryKeys.catalogVisibilityRoot(job.libraryId) });
  },
  // A rejected start usually means another scan already runs; show it.
  onError: (client, _error, { libraryId }) => {
    void client.invalidateQueries({ queryKey: queryKeys.libraryScans(libraryId) });
  },
});

export const cancelLibraryScanMutation = defineAdminMutation({
  mutationFn: ({ libraryId, scanId }: { libraryId: string; scanId: string }) =>
    cancelLibraryScan(libraryId, scanId),
  onSuccess: (client, job) => putScan(client, job, 'in-place'),
});
