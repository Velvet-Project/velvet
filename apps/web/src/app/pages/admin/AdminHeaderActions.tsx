import React, { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { ArrowPathIcon, CircleStackIcon, PhotoIcon } from '@heroicons/react/24/outline';

import AdminErrorNotice from './AdminErrorNotice';

import { isActiveLibraryScan } from '../../../platform/admin/libraryScansApi';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  libraryScansQuery,
  startLibraryScanMutation,
} from '../../../platform/admin/libraryScansQueries';
import { queueMetadataRefreshMutation } from '../../../platform/admin/metadataQueries';
import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';

interface AdminHeaderActionsProps {
  selectedLibraryId: string | null;
}

const AdminHeaderActions: React.FC<AdminHeaderActionsProps> = ({ selectedLibraryId }) => {
  const [notice, setNotice] = useState('');

  const librariesQuery = useQuery(librariesQueryOptions());
  const library =
    librariesQuery.data?.find((item) => item.id === selectedLibraryId) ??
    librariesQuery.data?.[0] ??
    null;

  const scansQuery = useQuery(libraryScansQuery(library?.id));
  const latestScan = scansQuery.data?.find(isActiveLibraryScan) ?? scansQuery.data?.[0] ?? null;
  const scanIsActive = latestScan ? isActiveLibraryScan(latestScan) : false;

  const scanMutation = useAdminMutation(startLibraryScanMutation, {
    onSuccess: () => setNotice(''),
  });

  const refreshMutation = useAdminMutation(queueMetadataRefreshMutation, {
    onSuccess: ({ scope, providerCount }) => {
      setNotice(
        providerCount === 0
          ? scope === 'performer_galleries'
            ? 'No connected provider has performer galleries enabled.'
            : 'No connected provider can refresh metadata.'
          : scope === 'performer_galleries'
            ? `Performer gallery refresh queued for ${providerCount} provider${providerCount === 1 ? '' : 's'}.`
            : `Metadata refresh queued for ${providerCount} provider${providerCount === 1 ? '' : 's'}.`
      );
    },
  });

  const error = scanMutation.error || refreshMutation.error;
  const isLoading = librariesQuery.isPending || scansQuery.isPending;
  const isRefreshing = refreshMutation.isPending;

  return (
    <div className="min-w-0" role="group" aria-label="Server actions">
      <div className="grid grid-cols-2 gap-2 sm:flex sm:flex-wrap">
        <button
          type="button"
          disabled={!library || isLoading || scanIsActive || scanMutation.isPending}
          onClick={() => library && scanMutation.mutate({ libraryId: library.id })}
          className="inline-flex min-h-[44px] items-center justify-center gap-2 rounded-md bg-crimson-600 px-3 text-sm font-medium text-pearl-50 transition-colors hover:bg-crimson-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 focus-visible:ring-offset-2 focus-visible:ring-offset-noir-950 disabled:cursor-not-allowed disabled:opacity-45"
        >
          <CircleStackIcon className="h-4 w-4" />
          {scanMutation.isPending
            ? 'Starting…'
            : scanIsActive
              ? 'Scanning…'
              : latestScan
                ? 'Scan again'
                : 'Scan library'}
        </button>
        <button
          type="button"
          disabled={!library || isLoading || isRefreshing}
          onClick={() =>
            library && refreshMutation.mutate({ libraryId: library.id, scope: 'metadata' })
          }
          className="inline-flex min-h-[44px] items-center justify-center gap-2 rounded-md border border-noir-600 px-3 text-sm text-pearl-200 transition-colors hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-45"
        >
          <ArrowPathIcon
            className={`h-4 w-4 ${isRefreshing && refreshMutation.variables?.scope === 'metadata' ? 'animate-spin motion-reduced:animate-none' : ''}`}
          />
          Refresh metadata
        </button>
        <button
          type="button"
          disabled={!library || isLoading || isRefreshing}
          onClick={() =>
            library &&
            refreshMutation.mutate({ libraryId: library.id, scope: 'performer_galleries' })
          }
          className="col-span-2 inline-flex min-h-[44px] items-center justify-center gap-2 rounded-md border border-noir-600 px-3 text-sm text-pearl-200 transition-colors hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-45 sm:col-span-1"
        >
          <PhotoIcon
            className={`h-4 w-4 ${isRefreshing && refreshMutation.variables?.scope === 'performer_galleries' ? 'animate-pulse motion-reduced:animate-none' : ''}`}
          />
          {isRefreshing && refreshMutation.variables?.scope === 'performer_galleries'
            ? 'Refreshing galleries…'
            : 'Refresh performer galleries'}
        </button>
      </div>
      {error ? (
        <div className="mt-2 max-w-lg text-start">
          <AdminErrorNotice
            compact
            summary="The server action could not be completed. Try again."
            detail={error.message}
          />
        </div>
      ) : notice ? (
        <p aria-live="polite" className="mt-2 text-sm text-pearl-400">
          {notice}
        </p>
      ) : null}
    </div>
  );
};

export default AdminHeaderActions;
