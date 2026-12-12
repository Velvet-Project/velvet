import React, { useCallback, useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  ArrowPathIcon,
  ChevronDownIcon,
  CircleStackIcon,
  ExclamationTriangleIcon,
  FolderOpenIcon,
  FolderPlusIcon,
  PencilSquareIcon,
  PlusIcon,
  TrashIcon,
} from '@heroicons/react/24/outline';
import { plural, t } from '@lingui/core/macro';

import LocationConflictReview from './LocationConflictReview';
import LocationOrganization from './LocationOrganization';
import LocationTypeReview, { LocationTypeSelect, LocationTypeLabel } from './LocationTypeReview';
import AdminErrorNotice from './AdminErrorNotice';
import ModalDialogShell from '../../../components/ModalDialogShell';
import {
  LibraryNotEmptyError,
  type CreateLibrarySourceInput,
  type SourceOrganization,
  type Library,
  type LibraryContents,
  type LibrarySourceKind,
  type LibrarySourceContentType,
} from '../../../platform/admin/librarySourcesApi';
import { locationDefaults } from '../../../platform/admin/locationDefaults';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  createLibraryMutation as createLibraryWrite,
  createLibrarySourceMutation,
  deleteLibraryMutation as deleteLibraryWrite,
  deleteLibrarySourceMutation,
  librarySourcesQuery,
  updateLibrarySourceMutation,
} from '../../../platform/admin/librarySourcesQueries';
import LibraryScanAdmin from './LibraryScanAdmin';
import SourceDirectoryPicker from './SourceDirectoryPicker';
import { isActiveLibraryScan } from '../../../platform/admin/libraryScansApi';
import {
  libraryScansQuery,
  startLibraryScanMutation,
} from '../../../platform/admin/libraryScansQueries';
import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';

// Built at render time so labels follow the active locale.
const sourceKindLabels = (): Record<LibrarySourceKind, string> => ({
  filesystem: t`Filesystem`,
  network: t`Network share`,
  object_store: t`Object storage`,
});

const INITIAL_SOURCE_FORM: CreateLibrarySourceInput = {
  name: '',
  kind: 'filesystem',
  locator: '',
  enabled: true,
};

const DEFAULT_LIBRARY_ID = '00000000-0000-4000-8000-000000000001';

const locationCountLabel = (count: number): string =>
  plural(count, { one: '# location', other: '# locations' });

const sceneCountLabel = (count: number): string =>
  plural(count, { one: '# scene', other: '# scenes' });

const deleteLibraryLabel = (libraryName: string): string => t`Delete ${libraryName}`;

const deleteCatalogTitle = (libraryName: string): string =>
  t`Delete ${libraryName} and its catalog?`;

const cascadeContentsLabel = (locations: string, scenes: string): string =>
  t`This library still has ${locations} and ${scenes}. Deleting it removes those locations and its entire catalog from Velvet. Files on disk stay in place.`;

// The typed confirmation compares against the library name itself, never translated text.
const typeToConfirmLabel = (libraryName: string): string => t`Type ${libraryName} to confirm`;

const locationsInLabel = (libraryName: string): string => t`Locations in ${libraryName}`;

const locatorPlaceholder = (): string => {
  const pathExample = '/media/library';
  const shareExample = 'smb://server/share';
  return t`${pathExample} or ${shareExample}`;
};

interface LibrarySourcesAdminProps {
  view?: 'all' | 'library' | 'scan';
  selectedLibraryId?: string | null;
  onSelectedLibraryChange?: (libraryId: string) => void;
}

const LibrarySourcesAdmin: React.FC<LibrarySourcesAdminProps> = ({
  view = 'all',
  selectedLibraryId: controlledLibraryId,
  onSelectedLibraryChange,
}) => {
  const [localSelectedLibraryId, setLocalSelectedLibraryId] = useState<string | null>(null);
  const [newLibraryName, setNewLibraryName] = useState('');
  const [sourceForm, setSourceForm] = useState<CreateLibrarySourceInput>(INITIAL_SOURCE_FORM);
  const defaults = locationDefaults(sourceForm.kind === 'filesystem' ? sourceForm.locator : '');
  const contentType = sourceForm.contentType ?? defaults.contentType;
  const vrLibrary = sourceForm.vrLibrary ?? (contentType !== 'gallery' && defaults.vrLibrary);
  const [editOrganization, setEditOrganization] = useState<SourceOrganization>();
  const [editVR, setEditVR] = useState(false);
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null);
  const [confirmDeleteLibraryId, setConfirmDeleteLibraryId] = useState<string | null>(null);
  const [cascadeTarget, setCascadeTarget] = useState<{
    library: Library;
    contents: LibraryContents;
  } | null>(null);
  const [cascadeConfirmName, setCascadeConfirmName] = useState('');
  const [renamingSourceId, setRenamingSourceId] = useState<string | null>(null);
  const [editType, setEditType] = useState<LibrarySourceContentType>('mixed');
  const [renamingSourceName, setRenamingSourceName] = useState('');
  const [showDirectoryPicker, setShowDirectoryPicker] = useState(false);

  const librariesQuery = useQuery(librariesQueryOptions());
  const activeLibrary =
    librariesQuery.data?.find((library) => library.id === DEFAULT_LIBRARY_ID) ??
    librariesQuery.data?.[0];
  const activeLibraryId = activeLibrary?.id ?? null;

  const selectLibrary = useCallback(
    (libraryId: string) => {
      if (controlledLibraryId === undefined) {
        setLocalSelectedLibraryId(libraryId);
      }
      onSelectedLibraryChange?.(libraryId);
    },
    [controlledLibraryId, onSelectedLibraryChange]
  );

  useEffect(() => {
    if (
      librariesQuery.data?.length &&
      activeLibraryId &&
      controlledLibraryId !== activeLibraryId &&
      localSelectedLibraryId !== activeLibraryId
    ) {
      selectLibrary(activeLibraryId);
    }
  }, [
    activeLibraryId,
    controlledLibraryId,
    librariesQuery.data,
    localSelectedLibraryId,
    selectLibrary,
  ]);

  const sourcesQuery = useQuery(librarySourcesQuery(activeLibraryId));
  const scansQuery = useQuery(libraryScansQuery(activeLibraryId));
  const hasActiveScan = scansQuery.data?.some(isActiveLibraryScan) ?? false;
  const startScanMutation = useAdminMutation(startLibraryScanMutation);

  const deleteLibraryMutation = useAdminMutation(deleteLibraryWrite, {
    onSuccess: () => {
      setConfirmDeleteLibraryId(null);
      setCascadeTarget(null);
      setCascadeConfirmName('');
    },
    onError: (error, { libraryId }) => {
      // A library with locations or scenes needs a typed confirmation before its catalog goes.
      const library = librariesQuery.data?.find((item) => item.id === libraryId);
      if (error instanceof LibraryNotEmptyError && library) {
        setCascadeTarget({ library, contents: error.contents });
        setCascadeConfirmName('');
      }
    },
  });
  const deleteLibraryError =
    deleteLibraryMutation.error instanceof LibraryNotEmptyError
      ? null
      : deleteLibraryMutation.error;
  const closeCascadeDialog = () => {
    setCascadeTarget(null);
    setCascadeConfirmName('');
    setConfirmDeleteLibraryId(null);
    deleteLibraryMutation.reset();
  };

  const createLibraryMutation = useAdminMutation(createLibraryWrite, {
    onSuccess: (created) => {
      selectLibrary(created.id);
      setNewLibraryName('');
    },
  });

  const createSourceMutation = useAdminMutation(createLibrarySourceMutation, {
    onSuccess: () => setSourceForm(INITIAL_SOURCE_FORM),
  });

  const updateMutation = useAdminMutation(updateLibrarySourceMutation, {
    onSuccess: (updated) => {
      if (renamingSourceId === updated.id) {
        setRenamingSourceId(null);
        setRenamingSourceName('');
      }
    },
  });

  const deleteMutation = useAdminMutation(deleteLibrarySourceMutation, {
    onSuccess: () => setConfirmDeleteId(null),
  });

  const mutationError =
    createLibraryMutation.error ||
    deleteLibraryError ||
    updateMutation.error ||
    deleteMutation.error;
  const otherLibraries = (librariesQuery.data ?? []).filter(
    (library) => library.id !== DEFAULT_LIBRARY_ID && library.id !== activeLibraryId
  );
  const canCreateLibrary = newLibraryName.trim().length > 0;
  const needsFirstLibrary = librariesQuery.data?.length === 0;
  const canCreateSource =
    activeLibraryId !== null &&
    sourceForm.name.trim().length > 0 &&
    sourceForm.locator.trim().length > 0;

  if (librariesQuery.isPending) {
    return (
      <div className="flex min-h-40 items-center justify-center rounded-lg border border-noir-700 bg-noir-850 text-sm text-pearl-500">
        {t`Loading libraries…`}
      </div>
    );
  }

  if (librariesQuery.isError) {
    return (
      <div
        role="alert"
        className="flex min-h-40 flex-col items-center justify-center gap-3 rounded-lg border border-noir-700 bg-noir-850 p-6 text-center"
      >
        <ExclamationTriangleIcon className="h-6 w-6 text-crimson-400" />
        <div>
          <p className="text-sm font-medium text-pearl-200">
            {t`Library sources could not be loaded.`}
          </p>
          <p className="mt-1 text-xs text-pearl-500">
            {t`Check the Velvet Server connection and try again.`}
          </p>
        </div>
        <button
          type="button"
          onClick={() => void librariesQuery.refetch()}
          className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800"
        >
          {t`Try again`}
        </button>
      </div>
    );
  }

  return (
    <div className="space-y-6">
      {needsFirstLibrary || otherLibraries.length > 0 || deleteLibraryError || cascadeTarget ? (
        <section hidden={view === 'scan'} aria-labelledby="libraries-heading" className="space-y-3">
          <h2 id="libraries-heading" className="text-base font-semibold text-pearl-50">
            {t`Library`}
          </h2>
          {!needsFirstLibrary ? (
            <p className="max-w-2xl text-sm text-pearl-500">
              {t`Velvet keeps one catalog. Add each storage path or network share as a location below.`}
            </p>
          ) : null}

          {otherLibraries.length > 0 ? (
            <ul className="divide-y divide-noir-700 overflow-hidden rounded-lg border border-noir-700 bg-noir-850">
              {otherLibraries.map((library) => {
                const isConfirming = confirmDeleteLibraryId === library.id;
                const isDeleting =
                  deleteLibraryMutation.isPending &&
                  deleteLibraryMutation.variables?.libraryId === library.id;
                return (
                  <li
                    key={library.id}
                    className="flex flex-col gap-3 p-4 sm:flex-row sm:items-center sm:justify-between"
                  >
                    <div className="min-w-0">
                      <h3 className="font-medium text-pearl-100">{library.name}</h3>
                      <p className="mt-1 text-sm text-pearl-500">
                        {t`Deleting this catalog leaves Main Library and the files on disk in place.`}
                      </p>
                    </div>
                    {isConfirming ? (
                      <div className="flex flex-wrap items-center gap-2">
                        <button
                          type="button"
                          disabled={isDeleting}
                          onClick={() => deleteLibraryMutation.mutate({ libraryId: library.id })}
                          className="min-h-[44px] rounded-md border border-crimson-800 px-3 text-sm text-crimson-300 hover:bg-crimson-950/40 disabled:opacity-45"
                        >
                          {isDeleting ? t`Deleting…` : deleteLibraryLabel(library.name)}
                        </button>
                        <button
                          type="button"
                          disabled={isDeleting}
                          onClick={() => setConfirmDeleteLibraryId(null)}
                          className="min-h-[44px] rounded-md px-3 text-sm text-pearl-400 hover:bg-noir-800 hover:text-pearl-200"
                        >
                          {t`Cancel`}
                        </button>
                      </div>
                    ) : (
                      <button
                        type="button"
                        onClick={() => setConfirmDeleteLibraryId(library.id)}
                        className="flex min-h-[44px] items-center gap-2 self-start rounded-md px-3 text-sm text-pearl-400 hover:bg-noir-800 hover:text-crimson-300"
                      >
                        <TrashIcon className="h-4 w-4" aria-hidden="true" />
                        {t`Delete library`}
                      </button>
                    )}
                  </li>
                );
              })}
            </ul>
          ) : null}
          {deleteLibraryError && !cascadeTarget ? (
            <AdminErrorNotice
              summary={t`The library could not be deleted.`}
              detail={deleteLibraryError.message}
            />
          ) : null}
          <ModalDialogShell
            isOpen={cascadeTarget !== null}
            title={cascadeTarget ? deleteCatalogTitle(cascadeTarget.library.name) : ''}
            closeLabel={t`Cancel library deletion`}
            closeDisabled={deleteLibraryMutation.isPending}
            maxWidthClass="max-w-lg"
            onClose={closeCascadeDialog}
          >
            {cascadeTarget ? (
              <form
                className="px-4 py-5 sm:px-6"
                onSubmit={(event) => {
                  event.preventDefault();
                  if (cascadeConfirmName !== cascadeTarget.library.name) return;
                  deleteLibraryMutation.mutate({
                    libraryId: cascadeTarget.library.id,
                    confirm: true,
                  });
                }}
              >
                <p className="text-sm text-pearl-300">
                  {cascadeContentsLabel(
                    locationCountLabel(cascadeTarget.contents.sourceCount),
                    sceneCountLabel(cascadeTarget.contents.sceneCount)
                  )}
                </p>
                <label
                  htmlFor="confirm-library-name"
                  className="mt-4 block text-sm font-medium text-pearl-200"
                >
                  {typeToConfirmLabel(cascadeTarget.library.name)}
                </label>
                <input
                  id="confirm-library-name"
                  value={cascadeConfirmName}
                  autoComplete="off"
                  autoFocus
                  onChange={(event) => setCascadeConfirmName(event.target.value)}
                  className="mt-2 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100 focus:border-crimson-500 focus:outline-none"
                />
                {deleteLibraryError ? (
                  <p role="alert" className="mt-3 text-sm text-crimson-300">
                    {deleteLibraryError.message}
                  </p>
                ) : null}
                <div className="mt-6 flex flex-wrap justify-end gap-3">
                  <button
                    type="button"
                    disabled={deleteLibraryMutation.isPending}
                    onClick={closeCascadeDialog}
                    className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-700 disabled:opacity-45"
                  >
                    {t`Cancel`}
                  </button>
                  <button
                    type="submit"
                    disabled={
                      deleteLibraryMutation.isPending ||
                      cascadeConfirmName !== cascadeTarget.library.name
                    }
                    className="min-h-[44px] rounded-md border border-crimson-800 px-4 text-sm text-crimson-300 hover:bg-crimson-950/40 disabled:opacity-45"
                  >
                    {deleteLibraryMutation.isPending ? t`Deleting…` : t`Delete library and catalog`}
                  </button>
                </div>
              </form>
            ) : null}
          </ModalDialogShell>

          {needsFirstLibrary ? (
            <form
              className="flex flex-col gap-2 rounded-lg border border-noir-700 bg-noir-850 p-3 sm:flex-row"
              onSubmit={(event) => {
                event.preventDefault();
                if (!canCreateLibrary || createLibraryMutation.isPending) return;
                createLibraryMutation.mutate({ name: newLibraryName.trim() });
              }}
            >
              <label className="sr-only" htmlFor="new-library-name">
                {t`New library name`}
              </label>
              <input
                id="new-library-name"
                value={newLibraryName}
                onChange={(event) => setNewLibraryName(event.target.value)}
                maxLength={120}
                autoComplete="off"
                placeholder={t`New library name`}
                className="min-h-[44px] flex-1 rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100 placeholder:text-pearl-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
              />
              <button
                type="submit"
                disabled={!canCreateLibrary || createLibraryMutation.isPending}
                className="flex min-h-[44px] items-center justify-center gap-2 rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800 disabled:cursor-not-allowed disabled:opacity-45"
              >
                <PlusIcon className="h-4 w-4" />
                {createLibraryMutation.isPending ? t`Creating…` : t`Create library`}
              </button>
            </form>
          ) : null}
        </section>
      ) : null}

      {activeLibrary ? (
        <>
          <section hidden={view === 'scan'} aria-labelledby="sources-heading" className="space-y-4">
            <div className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
              <h2 id="sources-heading" className="text-base font-semibold text-pearl-50">
                {locationsInLabel(activeLibrary.name)}
              </h2>
              {sourcesQuery.data ? (
                <span className="shrink-0 text-xs tabular-nums text-pearl-500">
                  {locationCountLabel(sourcesQuery.data.length)}
                </span>
              ) : null}
            </div>

            <details className="text-sm text-pearl-400">
              <summary className="min-h-[44px] w-fit cursor-pointer rounded-sm py-3 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400">
                {t`How location scanning works`}
              </summary>
              <p className="mt-2 max-w-prose leading-relaxed">
                {t`Scan checks one enabled filesystem location at a time. Disabling a location keeps its identity and metadata without scanning it.`}
              </p>
            </details>

            <LocationTypeReview
              key={activeLibrary.id}
              libraryId={activeLibrary.id}
              eligible={
                !!sourcesQuery.data?.some(
                  (source) =>
                    source.enabled && source.kind === 'filesystem' && source.contentType === 'mixed'
                )
              }
            />
            {sourcesQuery.data && sourcesQuery.data.length > 0 && (
              <LocationConflictReview
                key={`conflicts-${activeLibrary.id}`}
                libraryId={activeLibrary.id}
                sources={sourcesQuery.data}
              />
            )}
            {startScanMutation.error ? (
              <AdminErrorNotice
                summary={t`The location scan could not be started.`}
                detail={startScanMutation.error.message}
              />
            ) : startScanMutation.data ? (
              <p role="status" className="text-sm text-pearl-300">
                {t`Location scan requested.`}{' '}
                <a href="#library-scan" className="underline underline-offset-4">
                  {t`View scan`}
                </a>
              </p>
            ) : null}

            <div className="overflow-hidden rounded-lg border border-noir-700">
              {mutationError ? (
                <AdminErrorNotice
                  summary={t`The library location could not be changed. Try again.`}
                  detail={mutationError.message}
                />
              ) : null}

              {sourcesQuery.isPending ? (
                <div className="flex min-h-36 items-center justify-center rounded-lg border border-noir-700 bg-noir-850 text-sm text-pearl-500">
                  {t`Loading locations…`}
                </div>
              ) : sourcesQuery.isError ? (
                <div
                  role="alert"
                  className="flex min-h-40 flex-col items-center justify-center gap-3 rounded-lg border border-noir-700 bg-noir-850 p-6 text-center"
                >
                  <ExclamationTriangleIcon className="h-6 w-6 text-crimson-400" />
                  <p className="text-sm font-medium text-pearl-200">
                    {t`Locations in this library could not be loaded.`}
                  </p>
                  <button
                    type="button"
                    onClick={() => void sourcesQuery.refetch()}
                    className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800"
                  >
                    {t`Try again`}
                  </button>
                </div>
              ) : sourcesQuery.data.length === 0 ? (
                <div className="flex min-h-40 flex-col items-center justify-center rounded-lg border border-dashed border-noir-600 bg-noir-850/60 p-6 text-center">
                  <CircleStackIcon className="h-7 w-7 text-pearl-600" />
                  <p className="mt-3 text-sm font-medium text-pearl-300">
                    {t`No locations in this library yet.`}
                  </p>
                  <p className="mt-1 text-xs text-pearl-500">
                    {t`Add every folder or share that belongs to this collection.`}
                  </p>
                </div>
              ) : (
                <div>
                  <ul className="divide-y divide-noir-700">
                    {sourcesQuery.data.map((source) => {
                      const isUpdating =
                        updateMutation.isPending && updateMutation.variables?.id === source.id;
                      const isDeleting =
                        deleteMutation.isPending && deleteMutation.variables?.id === source.id;
                      const isConfirmingDelete = confirmDeleteId === source.id;
                      const isRenaming = renamingSourceId === source.id;
                      const canSaveName = renamingSourceName.trim().length > 0;
                      const sourceName = source.name;
                      const renameLabel = t`Rename ${sourceName}`;
                      const removeLabel = t`Remove ${sourceName}`;

                      return (
                        <li
                          key={source.id}
                          className={`grid gap-2 px-3 py-3 sm:gap-4 sm:px-4 ${isRenaming || isConfirmingDelete ? '' : 'sm:grid-cols-[minmax(0,1fr)_auto] sm:items-center'}`}
                        >
                          <div className="min-w-0">
                            {isRenaming ? (
                              <form
                                className="flex flex-col gap-2 sm:flex-row sm:flex-wrap sm:items-center"
                                onSubmit={(event) => {
                                  event.preventDefault();
                                  if (!canSaveName || isUpdating) return;
                                  updateMutation.mutate({
                                    libraryId: activeLibrary.id,
                                    id: source.id,
                                    input: {
                                      name: renamingSourceName.trim(),
                                      ...(editOrganization
                                        ? { organization: editOrganization }
                                        : {}),
                                      ...(editVR !== !!source.vrLibrary
                                        ? { vrLibrary: editVR }
                                        : {}),
                                      ...(editType !== (source.contentType ?? 'mixed')
                                        ? { contentType: editType }
                                        : {}),
                                    },
                                  });
                                }}
                              >
                                <label className="min-w-0 flex-1">
                                  <span className="sr-only">{t`Location name`}</span>
                                  <input
                                    autoFocus
                                    value={renamingSourceName}
                                    onChange={(event) => setRenamingSourceName(event.target.value)}
                                    maxLength={120}
                                    autoComplete="off"
                                    className="min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                                  />
                                </label>
                                <LocationTypeSelect
                                  label={t`Content type`}
                                  value={editType}
                                  onChange={setEditType}
                                />
                                <label className="flex min-h-[44px] items-center gap-2 text-sm text-pearl-300">
                                  <input
                                    type="checkbox"
                                    checked={editVR}
                                    onChange={(event) => setEditVR(event.target.checked)}
                                  />
                                  {t`VR detection`}
                                </label>
                                <LocationOrganization
                                  key={source.id}
                                  libraryId={activeLibrary.id}
                                  value={editOrganization ?? source.organization}
                                  onChange={setEditOrganization}
                                />
                                <div className="flex items-center gap-2">
                                  <button
                                    type="submit"
                                    disabled={!canSaveName || isUpdating}
                                    className="min-h-[44px] rounded-md bg-crimson-600 px-3 text-sm font-medium text-pearl-50 hover:bg-crimson-500 disabled:cursor-not-allowed disabled:opacity-45"
                                  >
                                    {isUpdating
                                      ? t`Saving…`
                                      : editOrganization ||
                                          editVR !== !!source.vrLibrary ||
                                          editType !== (source.contentType ?? 'mixed')
                                        ? t`Save changes`
                                        : t`Save name`}
                                  </button>
                                  <button
                                    type="button"
                                    disabled={isUpdating}
                                    onClick={() => {
                                      setRenamingSourceId(null);
                                      setRenamingSourceName('');
                                    }}
                                    className="min-h-[44px] rounded-md px-3 text-sm text-pearl-400 hover:bg-noir-800 hover:text-pearl-100 disabled:opacity-45"
                                  >
                                    {t`Cancel`}
                                  </button>
                                </div>
                              </form>
                            ) : (
                              <div className="flex flex-wrap items-center gap-2">
                                <h3 className="min-w-0 max-w-full break-words text-sm font-medium text-pearl-100">
                                  {source.name}
                                </h3>
                                <span className="text-xs text-pearl-400">
                                  {source.contentType && (
                                    <>
                                      <LocationTypeLabel value={source.contentType} /> ·{' '}
                                    </>
                                  )}
                                  {source.vrLibrary && <>VR · </>}
                                  {sourceKindLabels()[source.kind]}
                                </span>
                              </div>
                            )}
                            <p
                              className="mt-1 break-all font-mono text-xs text-pearl-400"
                              title={source.locator}
                            >
                              {source.locator}
                            </p>
                          </div>

                          <div className="flex flex-wrap items-center gap-1">
                            <button
                              type="button"
                              aria-label={t`Scan ${sourceName}`}
                              disabled={
                                !source.enabled ||
                                source.kind !== 'filesystem' ||
                                hasActiveScan ||
                                scansQuery.isPending ||
                                scansQuery.isError ||
                                startScanMutation.isPending ||
                                isUpdating ||
                                isDeleting
                              }
                              title={
                                !source.enabled
                                  ? t`Enable this location to scan it.`
                                  : source.kind !== 'filesystem'
                                    ? t`Only filesystem locations can be scanned.`
                                    : hasActiveScan
                                      ? t`Wait for the active scan to finish, or cancel it first.`
                                      : t`Scan this location only`
                              }
                              onClick={() =>
                                startScanMutation.mutate({
                                  libraryId: activeLibrary.id,
                                  sourceId: source.id,
                                })
                              }
                              className="flex min-h-[44px] items-center gap-2 rounded-md px-3 text-sm text-pearl-300 hover:bg-noir-800 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-45"
                            >
                              <ArrowPathIcon className="h-4 w-4" aria-hidden="true" />
                              {startScanMutation.isPending &&
                              startScanMutation.variables?.sourceId === source.id
                                ? t`Starting…`
                                : t`Scan`}
                            </button>
                            {!isRenaming && !isConfirmingDelete ? (
                              <button
                                type="button"
                                disabled={isUpdating || isDeleting}
                                onClick={() => {
                                  setConfirmDeleteId(null);
                                  setRenamingSourceId(source.id);
                                  setRenamingSourceName(source.name);
                                  setEditType(source.contentType ?? 'mixed');
                                  setEditVR(source.vrLibrary ?? false);
                                  setEditOrganization(undefined);
                                }}
                                className="flex min-h-[44px] min-w-[44px] items-center justify-center rounded-md text-pearl-400 hover:bg-noir-800 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-45"
                                aria-label={renameLabel}
                                title={renameLabel}
                              >
                                <PencilSquareIcon className="h-4 w-4" aria-hidden="true" />
                              </button>
                            ) : null}
                            <button
                              type="button"
                              role="switch"
                              aria-checked={source.enabled}
                              aria-label={
                                source.enabled ? t`Disable ${sourceName}` : t`Enable ${sourceName}`
                              }
                              disabled={isUpdating || isDeleting}
                              onClick={() =>
                                updateMutation.mutate({
                                  libraryId: activeLibrary.id,
                                  id: source.id,
                                  input: { enabled: !source.enabled },
                                })
                              }
                              title={source.enabled ? t`Enabled` : t`Disabled`}
                              className="inline-flex min-h-[44px] min-w-[44px] flex-shrink-0 items-center justify-center rounded-md focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-45"
                            >
                              <span
                                aria-hidden="true"
                                className={`inline-flex h-6 w-10 items-center rounded-full transition-colors ${
                                  source.enabled ? 'bg-crimson-600' : 'bg-noir-600'
                                }`}
                              >
                                <span
                                  className={`h-4 w-4 rounded-full bg-pearl-50 transition-transform ${source.enabled ? 'translate-x-5 rtl:-translate-x-5' : 'translate-x-1 rtl:-translate-x-1'}`}
                                />
                              </span>
                            </button>

                            {isConfirmingDelete ? (
                              <>
                                <button
                                  type="button"
                                  disabled={isDeleting}
                                  onClick={() =>
                                    deleteMutation.mutate({
                                      libraryId: activeLibrary.id,
                                      id: source.id,
                                    })
                                  }
                                  className="min-h-[44px] rounded-md border border-crimson-800 px-3 text-sm text-crimson-300 hover:bg-crimson-950/40 disabled:opacity-45"
                                >
                                  {isDeleting ? t`Removing…` : t`Confirm remove ${sourceName}`}
                                </button>
                                <button
                                  type="button"
                                  disabled={isDeleting}
                                  onClick={() => setConfirmDeleteId(null)}
                                  className="min-h-[44px] rounded-md px-3 text-sm text-pearl-400 hover:bg-noir-800 hover:text-pearl-200"
                                >
                                  {t`Cancel`}
                                </button>
                              </>
                            ) : (
                              <button
                                type="button"
                                onClick={() => setConfirmDeleteId(source.id)}
                                className="flex min-h-[44px] min-w-[44px] items-center justify-center rounded-md text-pearl-500 hover:bg-noir-800 hover:text-crimson-300"
                                aria-label={removeLabel}
                                title={removeLabel}
                              >
                                <TrashIcon className="h-4 w-4" />
                              </button>
                            )}
                          </div>
                        </li>
                      );
                    })}
                  </ul>
                </div>
              )}
            </div>
          </section>
          <section
            hidden={view === 'scan'}
            aria-labelledby="add-location-heading"
            className="border-y border-noir-700"
          >
            <details className="group">
              <summary className="flex min-h-[52px] cursor-pointer list-none items-center gap-2 rounded-sm text-sm text-pearl-200 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 [&::-webkit-details-marker]:hidden">
                <FolderPlusIcon className="h-5 w-5" aria-hidden="true" />
                <h2 id="add-location-heading" className="font-medium">
                  {t`Add a location`}
                </h2>
                <ChevronDownIcon
                  className="ms-auto h-4 w-4 transition-transform group-open:rotate-180 motion-reduced:transition-none"
                  aria-hidden="true"
                />
              </summary>
              <div className="space-y-4 pb-4 pt-2">
                {createSourceMutation.error ? (
                  <AdminErrorNotice
                    summary={t`The library location could not be added. Try again.`}
                    detail={createSourceMutation.error.message}
                  />
                ) : null}
                <form
                  aria-label={t`Add a location`}
                  className="grid gap-4 sm:grid-cols-2"
                  onSubmit={(event) => {
                    event.preventDefault();
                    if (!canCreateSource || createSourceMutation.isPending) return;
                    createSourceMutation.mutate({
                      libraryId: activeLibrary.id,
                      input: {
                        ...sourceForm,
                        contentType,
                        vrLibrary,
                        name: sourceForm.name.trim(),
                        locator: sourceForm.locator.trim(),
                      },
                    });
                  }}
                >
                  <label className="min-w-0 space-y-1.5 text-sm text-pearl-300">
                    <span>{t`Source name`}</span>
                    <input
                      value={sourceForm.name}
                      onChange={(event) =>
                        setSourceForm((current) => ({ ...current, name: event.target.value }))
                      }
                      maxLength={120}
                      autoComplete="off"
                      placeholder="NAS 4K"
                      className="min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100 placeholder:text-pearl-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                    />
                  </label>

                  <label className="flex flex-col gap-1.5 text-sm text-pearl-300">
                    <span>{t`Content type`}</span>
                    <LocationTypeSelect
                      label={t`Content type`}
                      value={contentType}
                      onChange={(selected) =>
                        setSourceForm((current) => ({ ...current, contentType: selected }))
                      }
                    />
                  </label>

                  <label className="min-w-0 space-y-1.5 text-sm text-pearl-300">
                    <span>{t`Source type`}</span>
                    <select
                      value={sourceForm.kind}
                      onChange={(event) =>
                        setSourceForm((current) => ({
                          ...current,
                          kind: event.target.value as LibrarySourceKind,
                        }))
                      }
                      className="min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                    >
                      {Object.entries(sourceKindLabels()).map(([value, label]) => (
                        <option key={value} value={value}>
                          {label}
                        </option>
                      ))}
                    </select>
                  </label>

                  <div className="min-w-0 space-y-1.5 text-sm text-pearl-300 sm:col-span-2">
                    <span>{t`Location`}</span>
                    <div className="flex flex-col gap-2 sm:flex-row">
                      <label className="min-w-0 flex-1">
                        <span className="sr-only">{t`Location`}</span>
                        <input
                          value={sourceForm.locator}
                          onChange={(event) =>
                            setSourceForm((current) => ({
                              ...current,
                              locator: event.target.value,
                            }))
                          }
                          maxLength={4096}
                          autoComplete="off"
                          spellCheck={false}
                          placeholder={locatorPlaceholder()}
                          className="min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 font-mono text-sm text-pearl-100 placeholder:font-sans placeholder:text-pearl-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                        />
                      </label>
                      {sourceForm.kind === 'filesystem' ? (
                        <button
                          type="button"
                          onClick={() => setShowDirectoryPicker(true)}
                          className="flex min-h-[44px] shrink-0 items-center gap-2 rounded-md border border-noir-600 px-3 text-sm text-pearl-300 hover:bg-noir-800 hover:text-pearl-100"
                        >
                          <FolderOpenIcon className="h-4 w-4" aria-hidden="true" />
                          {t`Browse server`}
                        </button>
                      ) : null}
                    </div>
                  </div>

                  <div className="flex flex-wrap items-center justify-between gap-2 text-sm text-pearl-300 sm:col-span-2">
                    <label className="flex min-h-[44px] items-center gap-2">
                      <input
                        type="checkbox"
                        checked={vrLibrary}
                        onChange={(event) =>
                          setSourceForm((current) => ({
                            ...current,
                            vrLibrary: event.target.checked,
                          }))
                        }
                      />
                      {t`VR detection`}
                    </label>
                    {sourceForm.kind === 'filesystem' &&
                      (sourceForm.contentType !== undefined ||
                      sourceForm.vrLibrary !== undefined ? (
                        <button
                          type="button"
                          className="min-h-[44px] underline underline-offset-4"
                          onClick={() =>
                            setSourceForm((current) => ({
                              ...current,
                              contentType: undefined,
                              vrLibrary: undefined,
                            }))
                          }
                        >
                          {t`Use folder defaults`}
                        </button>
                      ) : (
                        <span
                          className="text-xs text-pearl-400"
                          role="status"
                        >{t`Content type and VR detection follow the folder path. You can change either.`}</span>
                      ))}
                  </div>

                  <LocationOrganization
                    key={activeLibrary.id}
                    libraryId={activeLibrary.id}
                    value={sourceForm.organization}
                    onChange={(organization) =>
                      setSourceForm((current) => ({ ...current, organization }))
                    }
                  />
                  <button
                    type="submit"
                    disabled={!canCreateSource || createSourceMutation.isPending}
                    className="flex min-h-[44px] items-center justify-center gap-2 rounded-md bg-crimson-600 px-4 text-sm font-medium text-pearl-50 hover:bg-crimson-500 disabled:cursor-not-allowed disabled:opacity-45 sm:col-start-2 sm:justify-self-end 2xl:col-start-auto"
                  >
                    <FolderPlusIcon className="h-4 w-4" />
                    {createSourceMutation.isPending ? t`Adding…` : t`Add source`}
                  </button>
                </form>
              </div>
            </details>
          </section>

          <div hidden={view === 'library'}>
            <LibraryScanAdmin library={activeLibrary} sources={sourcesQuery.data ?? []} />
          </div>
        </>
      ) : (
        <div className="rounded-lg border border-dashed border-noir-600 bg-noir-850/60 p-6 text-sm text-pearl-400">
          {t`Create a library before adding media locations.`}
        </div>
      )}
      <SourceDirectoryPicker
        isOpen={showDirectoryPicker}
        onClose={() => setShowDirectoryPicker(false)}
        onSelect={(locator) =>
          setSourceForm((current) => ({
            ...current,
            locator,
            name: current.name || locator.split('/').filter(Boolean).at(-1) || 'Media',
          }))
        }
      />
    </div>
  );
};

export default LibrarySourcesAdmin;
