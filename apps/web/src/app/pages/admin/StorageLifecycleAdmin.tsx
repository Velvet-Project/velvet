import React, { useEffect, useMemo, useState } from 'react';
import { t } from '@lingui/core/macro';
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';

import type { StorageAction } from '../../../platform/admin/storageOperationsApi';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  runStorageActionMutation,
  storageFilesQuery,
} from '../../../platform/admin/storageOperationsQueries';
import type { PhysicalFileOperation } from '../../../platform/velvet/generated';
import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';

const ACTION_LABELS: Record<StorageAction, string> = {
  move: t`Move or rename`,
  trash: t`Move to recoverable trash`,
  recover: t`Recover from trash`,
  remove_metadata: t`Remove catalog metadata only`,
  delete_physical: t`Permanently delete media`,
};

const StorageLifecycleAdmin: React.FC = () => {
  const [libraryId, setLibraryId] = useState('');
  const [locationId, setLocationId] = useState('');
  const [action, setAction] = useState<StorageAction>('move');
  const [targetRelativePath, setTargetRelativePath] = useState('');
  const [confirmed, setConfirmed] = useState(false);
  const [lastOperation, setLastOperation] = useState<PhysicalFileOperation | null>(null);

  const libraries = useQuery(librariesQueryOptions());
  useEffect(() => {
    if (!libraryId && libraries.data?.[0]) setLibraryId(libraries.data[0].id);
  }, [libraries.data, libraryId]);

  const files = useInfiniteQuery(storageFilesQuery(libraryId));
  const fileItems = useMemo(
    () => files.data?.pages.flatMap((page) => page.items) ?? [],
    [files.data]
  );
  useEffect(() => {
    if (locationId && !fileItems.some((item) => item.id === locationId)) {
      setLocationId('');
      setConfirmed(false);
    }
  }, [fileItems, locationId]);

  const mutate = useAdminMutation(runStorageActionMutation, {
    onSuccess: (operation) => {
      setLastOperation(operation);
      setConfirmed(false);
    },
  });

  const canRun =
    Boolean(locationId) &&
    confirmed &&
    !mutate.isPending &&
    (action !== 'move' || Boolean(targetRelativePath.trim()));

  return (
    <section id="storage-lifecycle" className="mt-10 border-t border-noir-700 pt-8">
      <h2 className="text-lg font-semibold text-pearl-50">{t`Storage lifecycle`}</h2>
      <p className="mt-1 max-w-3xl text-sm text-pearl-500">
        {t`Review inventoried files and run one explicit, audited operation at a time. Recoverable trash is preferred over permanent deletion.`}
      </p>

      {libraries.isPending ? (
        <p role="status" className="mt-5 text-sm text-pearl-500">{t`Loading libraries…`}</p>
      ) : null}
      {libraries.isError ? (
        <div role="alert" className="mt-5 text-sm text-crimson-300">
          {t`Libraries could not be loaded.`}{' '}
          <button type="button" className="underline" onClick={() => void libraries.refetch()}>
            {t`Try again`}
          </button>
        </div>
      ) : null}
      {libraries.isSuccess && libraries.data.length === 0 ? (
        <p className="mt-5 text-sm text-pearl-500">{t`Create a library before managing storage.`}</p>
      ) : null}

      <div className="mt-5 grid gap-3 sm:grid-cols-2">
        <label className="text-xs font-medium text-pearl-400">
          {t`Library`}
          <select
            value={libraryId}
            disabled={!libraries.data?.length}
            onChange={(event) => {
              setLibraryId(event.target.value);
              setLocationId('');
              setConfirmed(false);
              setLastOperation(null);
            }}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
          >
            {libraries.data?.map((library) => (
              <option key={library.id} value={library.id}>
                {library.name}
              </option>
            ))}
          </select>
        </label>
        <label className="text-xs font-medium text-pearl-400">
          {t`Operation`}
          <select
            value={action}
            onChange={(event) => {
              setAction(event.target.value as StorageAction);
              setConfirmed(false);
            }}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
          >
            {Object.entries(ACTION_LABELS).map(([value, label]) => (
              <option key={value} value={value}>
                {label}
              </option>
            ))}
          </select>
        </label>
      </div>

      {libraryId && files.isPending ? (
        <p role="status" className="mt-5 text-sm text-pearl-500">{t`Loading file inventory…`}</p>
      ) : null}
      {files.isError ? (
        <div role="alert" className="mt-5 text-sm text-crimson-300">
          {t`File inventory could not be loaded.`}{' '}
          <button
            type="button"
            className="underline"
            onClick={() => void files.refetch()}
          >{t`Try again`}</button>
        </div>
      ) : null}
      {fileItems.length === 0 && files.isSuccess ? (
        <p className="mt-5 text-sm text-pearl-500">{t`No inventoried files.`}</p>
      ) : null}
      {fileItems.length ? (
        <div className="mt-5 max-h-72 overflow-auto rounded-md border border-noir-700">
          {fileItems.map((file) => (
            <label
              key={file.id}
              className="flex min-h-[52px] items-center gap-3 border-b border-noir-700 px-3 last:border-0"
            >
              <input
                type="radio"
                name="storage-file"
                value={file.id}
                checked={locationId === file.id}
                onChange={() => {
                  setLocationId(file.id);
                  setConfirmed(false);
                  setLastOperation(null);
                }}
              />
              <span className="min-w-0 flex-1 truncate text-sm text-pearl-200">
                {file.relativePath}
              </span>
              <span className="text-xs text-pearl-500">
                {file.available ? t`Available` : t`Unavailable`}
              </span>
            </label>
          ))}
        </div>
      ) : null}
      {files.hasNextPage ? (
        <button
          type="button"
          disabled={files.isFetchingNextPage}
          onClick={() => void files.fetchNextPage()}
          className="mt-3 min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 disabled:opacity-45"
        >
          {files.isFetchingNextPage ? t`Loading more…` : t`Load more files`}
        </button>
      ) : null}

      {action === 'move' ? (
        <label className="mt-4 block text-xs font-medium text-pearl-400">
          {t`New source-relative path`}
          <input
            value={targetRelativePath}
            onChange={(event) => {
              setTargetRelativePath(event.target.value);
              setConfirmed(false);
            }}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
          />
        </label>
      ) : null}
      <label className="mt-4 flex min-h-[44px] items-center gap-3 text-sm text-pearl-300">
        <input
          type="checkbox"
          checked={confirmed}
          onChange={(event) => setConfirmed(event.target.checked)}
        />
        {t`I reviewed the selected file and operation.`}
      </label>
      <button
        type="button"
        disabled={!canRun}
        onClick={() =>
          mutate.mutate({
            libraryId,
            locationId,
            action,
            targetRelativePath: action === 'move' ? targetRelativePath.trim() : undefined,
          })
        }
        className="mt-3 min-h-[44px] rounded-md bg-crimson-700 px-4 text-sm font-medium text-white disabled:opacity-45"
      >
        {mutate.isPending ? t`Applying…` : t`Apply operation`}
      </button>
      {mutate.isError ? (
        <p
          role="alert"
          className="mt-3 text-sm text-crimson-300"
        >{t`The storage operation failed without changing the selection.`}</p>
      ) : null}
      {lastOperation ? (
        <div
          role="status"
          className="mt-4 rounded-md border border-noir-700 bg-noir-850 p-3 text-sm text-pearl-300"
        >
          {t`Audit result`}: <span className="font-mono text-xs">{lastOperation.id}</span> ·{' '}
          {lastOperation.action} · {lastOperation.status}
        </div>
      ) : null}
    </section>
  );
};

export default StorageLifecycleAdmin;
