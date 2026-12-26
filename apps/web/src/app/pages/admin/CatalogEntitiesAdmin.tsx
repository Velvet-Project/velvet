import React, { useEffect, useState } from 'react';
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { PlusIcon, TrashIcon } from '@heroicons/react/24/outline';
import { plural, t } from '@lingui/core/macro';

import AdminErrorNotice from './AdminErrorNotice';

import type { CatalogEntityKind } from '../../../platform/admin/catalogEntitiesApi';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  catalogEntitiesQuery,
  catalogEntityQuery,
  createCatalogEntityMutation,
  deleteCatalogEntityMutation,
  renameCatalogEntityMutation,
} from '../../../platform/admin/catalogEntitiesQueries';
import MetadataClaimsPanel from './MetadataClaimsPanel';
import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';

// Built at render time so labels follow the active locale; each phrase is whole for translators.
const kindLabels = (): Record<CatalogEntityKind, string> => ({
  performer: t`Performers`,
  studio: t`Studios`,
  tag: t`Tags`,
  group: t`Groups`,
});
const emptyKindLabels = (): Record<CatalogEntityKind, string> => ({
  performer: t`No performers yet.`,
  studio: t`No studios yet.`,
  tag: t`No tags yet.`,
  group: t`No groups yet.`,
});
const addKindLabels = (): Record<CatalogEntityKind, string> => ({
  performer: t`Add performer`,
  studio: t`Add studio`,
  tag: t`Add tag`,
  group: t`Add group`,
});

const parentLabel = (parentName: string): string => t`Parent: ${parentName}`;

const CatalogEntitiesAdmin: React.FC = () => {
  const [libraryId, setLibraryId] = useState('');
  const [kind, setKind] = useState<CatalogEntityKind>('performer');
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [name, setName] = useState('');
  const [description, setDescription] = useState('');
  const [parentId, setParentId] = useState('');
  const [editingName, setEditingName] = useState('');
  const [confirmDelete, setConfirmDelete] = useState(false);

  const libraries = useQuery(librariesQueryOptions());
  useEffect(() => {
    if (!libraryId && libraries.data?.[0]) setLibraryId(libraries.data[0].id);
  }, [libraries.data, libraryId]);

  const entities = useInfiniteQuery(catalogEntitiesQuery(libraryId, kind));
  const allEntities = entities.data?.pages.flatMap((page) => page.items) ?? [];

  const detail = useQuery(catalogEntityQuery(libraryId, selectedId));
  useEffect(() => setEditingName(detail.data?.entity.name ?? ''), [detail.data?.entity.name]);

  const createMutation = useAdminMutation(createCatalogEntityMutation, {
    onSuccess: (created) => {
      setSelectedId(created.id);
      setName('');
      setDescription('');
      setParentId('');
    },
  });
  const updateMutation = useAdminMutation(renameCatalogEntityMutation);
  const deleteMutation = useAdminMutation(deleteCatalogEntityMutation, {
    onSuccess: () => {
      setSelectedId(null);
      setConfirmDelete(false);
    },
  });

  const error =
    libraries.error ||
    entities.error ||
    detail.error ||
    createMutation.error ||
    updateMutation.error ||
    deleteMutation.error;
  const supportsParent = kind === 'studio' || kind === 'tag';

  return (
    <details id="catalog-entities" className="group mt-10 border-t border-noir-700 pt-6">
      <summary className="flex min-h-[52px] cursor-pointer list-none items-center justify-between gap-4 rounded-md px-1 text-start focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400">
        <span>
          <span className="block text-base font-semibold text-pearl-100">
            {t`Manual catalog corrections`}
          </span>
          <span className="mt-1 block text-sm text-pearl-500">
            {t`Scanning inventories media; metadata matches and assisted suggestions appear for review.`}
          </span>
        </span>
        <PlusIcon
          className="h-5 w-5 shrink-0 text-pearl-500 transition-transform group-open:rotate-45"
          aria-hidden="true"
        />
      </summary>
      <section className="mt-5" aria-labelledby="catalog-relationships-heading">
        <div className="flex flex-col gap-4 sm:flex-row sm:items-end sm:justify-between">
          <div>
            <h2 id="catalog-relationships-heading" className="text-lg font-semibold text-pearl-50">
              {t`Catalog entries`}
            </h2>
            <p className="mt-1 text-sm text-pearl-500">
              {t`Use this to add something missing or correct catalog data after review.`}
            </p>
          </div>
          <div className="grid gap-3 sm:grid-cols-2">
            <label className="text-xs font-medium text-pearl-400">
              {t`Library`}
              <select
                value={libraryId}
                onChange={(event) => {
                  setLibraryId(event.target.value);
                  setSelectedId(null);
                  setParentId('');
                }}
                className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
              >
                {(libraries.data ?? []).map((library) => (
                  <option key={library.id} value={library.id}>
                    {library.name}
                  </option>
                ))}
              </select>
            </label>
            <label className="text-xs font-medium text-pearl-400">
              {t`Entity type`}
              <select
                value={kind}
                onChange={(event) => {
                  setKind(event.target.value as CatalogEntityKind);
                  setSelectedId(null);
                  setParentId('');
                }}
                className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
              >
                {(Object.keys(kindLabels()) as CatalogEntityKind[]).map((value) => (
                  <option key={value} value={value}>
                    {kindLabels()[value]}
                  </option>
                ))}
              </select>
            </label>
          </div>
        </div>

        {error && (
          <div className="mt-4">
            <AdminErrorNotice
              summary={t`Catalog entries could not be loaded. Try again.`}
              detail={error.message}
            />
          </div>
        )}

        <div className="mt-6 grid gap-6 xl:grid-cols-[minmax(260px,0.8fr)_minmax(320px,1.2fr)]">
          <div className="rounded-lg border border-noir-700 bg-noir-900">
            <div className="border-b border-noir-700 px-4 py-3 text-sm font-medium text-pearl-200">
              {kindLabels()[kind]}
            </div>
            {entities.isPending ? (
              <p role="status" className="p-4 text-sm text-pearl-500">
                {t`Loading catalog…`}
              </p>
            ) : allEntities.length ? (
              <>
                <ul className="divide-y divide-noir-700">
                  {allEntities.map((entity) => (
                    <li key={entity.id}>
                      <button
                        type="button"
                        onClick={() => {
                          setSelectedId(entity.id);
                          setConfirmDelete(false);
                        }}
                        className={`min-h-[44px] w-full px-4 py-3 text-start text-sm ${selectedId === entity.id ? 'bg-noir-800 text-pearl-50' : 'text-pearl-300 hover:bg-noir-850'}`}
                      >
                        {entity.name}
                      </button>
                    </li>
                  ))}
                </ul>
                {entities.hasNextPage && (
                  <button
                    type="button"
                    onClick={() => void entities.fetchNextPage()}
                    disabled={entities.isFetchingNextPage}
                    className="min-h-[44px] w-full border-t border-noir-700 px-4 text-sm text-pearl-300 hover:bg-noir-850 disabled:opacity-50"
                  >
                    {entities.isFetchingNextPage ? t`Loading…` : t`Load more`}
                  </button>
                )}
              </>
            ) : (
              <p className="p-4 text-sm text-pearl-500">{emptyKindLabels()[kind]}</p>
            )}
          </div>

          <div className="space-y-6">
            <form
              onSubmit={(event) => {
                event.preventDefault();
                if (name.trim())
                  createMutation.mutate({
                    libraryId,
                    input: {
                      kind,
                      name: name.trim(),
                      description: description.trim(),
                      ...(parentId ? { parentId } : {}),
                    },
                  });
              }}
              className="rounded-lg border border-noir-700 bg-noir-900 p-4"
            >
              <h3 className="text-sm font-medium text-pearl-100">{addKindLabels()[kind]}</h3>
              <div className="mt-4 grid gap-3">
                <input
                  aria-label={t`Name`}
                  value={name}
                  onChange={(event) => setName(event.target.value)}
                  placeholder={t`Name`}
                  maxLength={240}
                  className="min-h-[44px] rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100 placeholder:text-pearl-500"
                />
                <textarea
                  aria-label={t`Description`}
                  value={description}
                  onChange={(event) => setDescription(event.target.value)}
                  placeholder={t`Description (optional)`}
                  rows={3}
                  className="rounded-md border border-noir-600 bg-noir-850 px-3 py-2 text-sm text-pearl-100 placeholder:text-pearl-500"
                />
                {supportsParent && (
                  <select
                    aria-label={t`Parent`}
                    value={parentId}
                    onChange={(event) => setParentId(event.target.value)}
                    className="min-h-[44px] rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
                  >
                    <option value="">{t`No parent`}</option>
                    {allEntities.map((entity) => (
                      <option key={entity.id} value={entity.id}>
                        {entity.name}
                      </option>
                    ))}
                  </select>
                )}
                <button
                  type="submit"
                  disabled={!name.trim() || createMutation.isPending}
                  className="inline-flex min-h-[44px] items-center justify-center gap-2 rounded-md bg-crimson-700 px-4 text-sm font-medium text-white hover:bg-crimson-600 disabled:opacity-50"
                >
                  <PlusIcon className="h-4 w-4" />
                  {t`Add`}
                </button>
              </div>
            </form>

            {detail.data && (
              <div className="rounded-lg border border-noir-700 bg-noir-900 p-4">
                <h3 className="text-sm font-medium text-pearl-100">{t`Selected identity`}</h3>
                <p className="mt-1 text-xs text-pearl-500">
                  {[
                    plural(detail.data.sceneCount, {
                      one: '# related scene',
                      other: '# related scenes',
                    }),
                    plural(detail.data.markerCount, { one: '# marker', other: '# markers' }),
                    plural(detail.data.childCount, { one: '# child', other: '# children' }),
                    plural(detail.data.metadataClaimCount, {
                      one: '# metadata claim',
                      other: '# metadata claims',
                    }),
                  ].join(' · ')}
                </p>
                {(detail.data.parent ||
                  detail.data.children.length > 0 ||
                  detail.data.scenes.length > 0) && (
                  <div className="mt-4 grid gap-4 border-t border-noir-700 pt-4 sm:grid-cols-2">
                    <div>
                      <h4 className="text-xs font-medium text-pearl-500">{t`Hierarchy`}</h4>
                      <div className="mt-2 flex flex-wrap gap-2">
                        {detail.data.parent && (
                          <button
                            type="button"
                            onClick={() => setSelectedId(detail.data!.parent!.id)}
                            className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800"
                          >
                            {parentLabel(detail.data.parent.name)}
                          </button>
                        )}
                        {detail.data.children.map((child) => (
                          <button
                            key={child.id}
                            type="button"
                            onClick={() => setSelectedId(child.id)}
                            className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800"
                          >
                            {child.name}
                          </button>
                        ))}
                      </div>
                    </div>
                    <div>
                      <h4 className="text-xs font-medium text-pearl-500">{t`Related scenes`}</h4>
                      <div className="mt-2 flex flex-col">
                        {detail.data.scenes.map((scene) => (
                          <a
                            key={scene.id}
                            href={`/api/v1/scenes/${encodeURIComponent(scene.id)}`}
                            target="_blank"
                            rel="noreferrer"
                            className="flex min-h-[44px] items-center text-sm text-pearl-200 underline-offset-4 hover:underline"
                          >
                            {scene.title}
                          </a>
                        ))}
                      </div>
                    </div>
                  </div>
                )}
                {detail.data.markers.length > 0 && (
                  <div className="mt-4 border-t border-noir-700 pt-4">
                    <h4 className="text-xs font-medium text-pearl-500">{t`Related markers`}</h4>
                    <div className="mt-2 flex flex-col">
                      {detail.data.markers.map((marker) => (
                        <a
                          key={marker.id}
                          href={`/api/v1/scenes/${encodeURIComponent(marker.sceneId)}`}
                          target="_blank"
                          rel="noreferrer"
                          className="flex min-h-[44px] items-center gap-3 text-sm text-pearl-200 underline-offset-4 hover:underline"
                        >
                          {marker.artwork.status === 'ready' && marker.artwork.url && (
                            <img
                              src={marker.artwork.url}
                              alt=""
                              loading="lazy"
                              className="h-10 w-16 rounded object-cover"
                            />
                          )}
                          {marker.title} · {Math.floor(marker.startMs / 1000)}s
                        </a>
                      ))}
                    </div>
                  </div>
                )}
                <form
                  onSubmit={(event) => {
                    event.preventDefault();
                    if (editingName.trim() && selectedId)
                      updateMutation.mutate({
                        libraryId,
                        kind,
                        entityId: selectedId,
                        name: editingName.trim(),
                      });
                  }}
                  className="mt-4 flex flex-col gap-3 sm:flex-row"
                >
                  <input
                    aria-label={t`Edit name`}
                    value={editingName}
                    onChange={(event) => setEditingName(event.target.value)}
                    className="min-h-[44px] min-w-0 flex-1 rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
                  />
                  <button
                    type="submit"
                    disabled={!editingName.trim() || updateMutation.isPending}
                    className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
                  >
                    {t`Save`}
                  </button>
                </form>
                <MetadataClaimsPanel libraryId={libraryId} entityId={detail.data.entity.id} />
                <div className="mt-4 border-t border-noir-700 pt-4">
                  {confirmDelete ? (
                    <div className="flex flex-wrap items-center gap-3">
                      <span className="text-sm text-pearl-400">
                        {t`Delete this unreferenced identity?`}
                      </span>
                      <button
                        type="button"
                        onClick={() =>
                          selectedId &&
                          deleteMutation.mutate({ libraryId, kind, entityId: selectedId })
                        }
                        className="min-h-[44px] rounded-md bg-crimson-700 px-4 text-sm text-white"
                      >
                        {t`Confirm delete`}
                      </button>
                      <button
                        type="button"
                        onClick={() => setConfirmDelete(false)}
                        className="min-h-[44px] px-3 text-sm text-pearl-400"
                      >
                        {t`Cancel`}
                      </button>
                    </div>
                  ) : (
                    <button
                      type="button"
                      onClick={() => setConfirmDelete(true)}
                      className="inline-flex min-h-[44px] items-center gap-2 text-sm text-crimson-300 hover:text-crimson-200"
                    >
                      <TrashIcon className="h-4 w-4" />
                      {t`Delete identity`}
                    </button>
                  )}
                </div>
              </div>
            )}
          </div>
        </div>
      </section>
    </details>
  );
};

export default CatalogEntitiesAdmin;
