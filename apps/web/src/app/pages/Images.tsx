import React, { Suspense, lazy } from 'react';
import { plural, t } from '@lingui/core/macro';
import { useMutation, useQuery } from '@tanstack/react-query';

import BrowsePageHeader from '../../components/BrowsePageHeader';
import { useSessionAuth } from '../context/SessionAuthProvider';
import { useScopedClientPolicy } from '../context/ClientPolicyProvider';
import { hasAdminAccess } from '../../platform/admin/access';
import {
  createCatalogImage,
  deleteCatalogImage,
  updateCatalogImage,
} from '../../platform/velvet/imageGallerySdk';
import {
  parseImagesRouteSearch,
  useCatalogBrowseRoute,
} from '../../modules/browse/catalogBrowseRouteState';
import {
  MAX_BULK_SELECTION,
  catalogImageQuery,
  catalogImagesSource,
  useCatalogCollection,
} from '../../modules/browse/catalogCollection';
import { randomUUID } from '../../utils/randomUUID';

// Auto-load is an enhancement of the Load more button; it arrives after the page.
const CatalogImageGrid = lazy(() => import('../../components/CatalogImageGrid'));
const AutoLoadSentinel = lazy(() => import('../../components/AutoLoadSentinel'));

const Images: React.FC = () => {
  const route = useCatalogBrowseRoute(parseImagesRouteSearch);
  const requestedImageId = route.search.image;
  const { libraryId, libraries } = route;
  const { user } = useSessionAuth();
  const isAdmin = hasAdminAccess(user);
  const [title, setTitle] = React.useState('');
  const [capturedAt, setCapturedAt] = React.useState('');
  const [relationshipIds, setRelationshipIds] = React.useState('');
  const [newBlobId, setNewBlobId] = React.useState('');
  const [newTitle, setNewTitle] = React.useState('');
  const clientPolicy = useScopedClientPolicy(libraryId);
  const collection = useCatalogCollection(catalogImagesSource, { libraryId });
  const { query: imagesQuery, items: images, total, selection } = collection;
  const { description, setDescription } = collection;
  const imageCountLabel = plural(total, { one: '# image', other: '# images' });
  const requestedImageQuery = useQuery(
    catalogImageQuery(libraryId, requestedImageId, collection.blocks)
  );
  // Only an image that was read is selected: Save would empty the description of one that is hidden. A changed block
  // list clears the selection first.
  const foundImageId = requestedImageQuery.data?.id;
  const { replace: replaceSelection } = selection;
  React.useEffect(() => {
    if (foundImageId) replaceSelection([foundImageId]);
  }, [collection.blocks, foundImageId, replaceSelection]);
  React.useEffect(() => {
    const image = requestedImageQuery.data;
    if (!image || !isAdmin) return;
    setTitle(image.title);
    setDescription(image.description);
    setCapturedAt(image.capturedAt?.slice(0, 16) || '');
    setRelationshipIds(image.relationships.map((item) => item.id).join(', '));
  }, [isAdmin, requestedImageQuery.data, setDescription]);
  const selectedImage =
    selection.size === 1
      ? (images.find((image) => selection.has(image.id)) ?? requestedImageQuery.data)
      : undefined;
  const bulkMutation = collection.saveSelection;
  const saveSelected = () =>
    bulkMutation.mutate(
      selectedImage
        ? () =>
            updateCatalogImage(libraryId, selectedImage.id, {
              title,
              description,
              capturedAt: capturedAt ? new Date(capturedAt).toISOString() : null,
              relationshipIds: relationshipIds
                .split(',')
                .map((value) => value.trim())
                .filter(Boolean),
            })
        : undefined
    );
  const createMutation = useMutation({
    mutationFn: () =>
      createCatalogImage(libraryId, {
        blobId: newBlobId.trim(),
        identityNamespace: 'manual',
        identityKey: randomUUID(),
        title: newTitle.trim(),
      }),
    onSuccess: async () => {
      setNewBlobId('');
      setNewTitle('');
      await collection.refresh();
    },
  });
  const derivativeMutation = useMutation({
    mutationFn: async (kind: 'thumbnail' | 'clip') => {
      if (!selectedImage) throw new Error(t`Select one image first.`);
      const common = {
        blobId: selectedImage.blobId,
        idempotencyKey: randomUUID(),
        width: 1280,
        height: 720,
      };
      // Only administrators generate, so the generation calls load on the first one.
      // Destructured, so the bundler keeps only these two of the module's exports.
      const { startClipGeneration, startThumbnailGeneration } =
        await import('../../platform/velvet/generatedAssetsSdk');
      return kind === 'thumbnail'
        ? startThumbnailGeneration(libraryId, { ...common, timestampMs: 0 })
        : startClipGeneration(libraryId, { ...common, startMs: 0, durationMs: 3000 });
    },
    onSuccess: collection.refresh,
  });
  const deleteMutation = useMutation<void, Error, boolean>({
    mutationFn: (force) => deleteCatalogImage(libraryId, [...selection.ids][0] || '', force),
    onSuccess: async () => {
      selection.clear();
      await collection.refresh();
    },
  });

  const toggleSelection = (imageId: string, selected: boolean) => {
    selection.toggle(imageId, selected);
    if (selected) {
      const image = images.find((item) => item.id === imageId);
      if (image) {
        setTitle(image.title);
        setDescription(image.description);
        setCapturedAt(image.capturedAt?.slice(0, 16) || '');
        setRelationshipIds(image.relationships.map((item) => item.id).join(', '));
      }
    }
  };

  if (route.isLoading) {
    return (
      <div role="status" className="py-12 text-center text-sm text-pearl-500">
        {t`Loading library…`}
      </div>
    );
  }
  if (route.isError) {
    return (
      <div role="alert" className="py-12 text-center text-sm text-crimson-300">
        {route.error?.message}
      </div>
    );
  }

  return (
    <div className="mx-auto min-h-full max-w-7xl px-4 py-8 pb-32 sm:px-6 lg:px-8">
      <BrowsePageHeader
        title={t`Images`}
        countLabel={imageCountLabel}
        actions={
          libraries.length > 1 ? (
            <select
              value={libraryId}
              aria-label={t`Library`}
              onChange={(event) => {
                route.selectLibrary(event.target.value, { image: undefined });
                selection.clear();
              }}
              className="min-h-[44px] rounded-lg border border-noir-700 bg-noir-850 px-3 text-sm text-pearl-100"
            >
              {libraries.map((library) => (
                <option key={library.id} value={library.id}>
                  {library.name}
                </option>
              ))}
            </select>
          ) : null
        }
      />

      {isAdmin && (
        <details className="mt-5 border-b border-noir-700 pb-4">
          <summary className="flex min-h-[44px] cursor-pointer items-center text-sm text-pearl-400 hover:text-pearl-200">
            {t`Manage images`}
          </summary>
          <section className="mt-3 rounded-lg bg-noir-850 p-4" aria-label={t`Create image record`}>
            <h2 className="text-sm font-medium text-pearl-100">{t`Create image record`}</h2>
            <p className="mt-1 text-xs text-pearl-500">
              {t`Attach a manual image identity to bytes already inventoried by Velvet.`}
            </p>
            <div className="mt-3 grid gap-3 sm:grid-cols-[1fr_1fr_auto]">
              <label className="text-sm text-pearl-400">
                {t`Blob ID`}
                <input
                  value={newBlobId}
                  onChange={(event) => setNewBlobId(event.target.value)}
                  className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100"
                />
              </label>
              <label className="text-sm text-pearl-400">
                {t`Title`}
                <input
                  value={newTitle}
                  maxLength={160}
                  onChange={(event) => setNewTitle(event.target.value)}
                  className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100"
                />
              </label>
              <button
                type="button"
                onClick={() => createMutation.mutate()}
                disabled={!newBlobId.trim() || !newTitle.trim() || createMutation.isPending}
                className="min-h-[44px] self-end rounded-md bg-crimson-700 px-4 text-sm text-white disabled:opacity-50"
              >
                {t`Create image`}
              </button>
            </div>
            {createMutation.isError && (
              <p role="alert" className="mt-3 text-sm text-crimson-300">
                {createMutation.error.message}
              </p>
            )}
          </section>
        </details>
      )}

      {isAdmin && selection.size > 0 && (
        <section
          className="mt-5 rounded-lg border border-noir-700 bg-noir-850 p-4"
          aria-label={t`Bulk image edit`}
        >
          <p className="text-sm font-medium text-pearl-100">{t`${selection.size} selected`}</p>
          {selection.size >= MAX_BULK_SELECTION && (
            <p role="status" className="mt-1 text-xs text-amber-200">
              {t`The server accepts at most 100 images in one bulk edit.`}
            </p>
          )}
          <div className="mt-3 flex flex-col gap-3 sm:flex-row">
            {selectedImage && (
              <>
                <label className="flex-1 text-sm text-pearl-400">
                  {t`Title`}
                  <input
                    value={title}
                    onChange={(event) => setTitle(event.target.value)}
                    maxLength={160}
                    className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100"
                  />
                </label>
                <label className="text-sm text-pearl-400">
                  {t`Captured at`}
                  <input
                    type="datetime-local"
                    value={capturedAt}
                    onChange={(event) => setCapturedAt(event.target.value)}
                    className="mt-1 min-h-[44px] rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100"
                  />
                </label>
              </>
            )}
            <label className="flex-1 text-sm text-pearl-400">
              {t`Description`}
              <input
                value={description}
                onChange={(event) => setDescription(event.target.value)}
                maxLength={4000}
                className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100"
              />
            </label>
            <button
              type="button"
              onClick={saveSelected}
              disabled={bulkMutation.isPending}
              className="min-h-[44px] self-end rounded-md bg-crimson-700 px-4 text-sm text-white hover:bg-crimson-600 disabled:opacity-50"
            >
              {t`Save selected`}
            </button>
            <button
              type="button"
              onClick={() => {
                if (selection.size !== 1) return;
                if (
                  window.confirm(
                    t`Delete the selected catalog record? Physical files are never deleted.`
                  )
                ) {
                  deleteMutation.mutate(false);
                }
              }}
              disabled={deleteMutation.isPending || selection.size !== 1}
              className="min-h-[44px] self-end rounded-md border border-crimson-800 px-4 text-sm text-crimson-200 hover:bg-crimson-950/40 disabled:opacity-50"
            >
              {t`Delete record`}
            </button>
          </div>
          {selectedImage && (
            <div className="mt-3 grid gap-3 sm:grid-cols-[1fr_auto_auto]">
              <label className="text-sm text-pearl-400">
                {t`Relationship IDs`}
                <input
                  value={relationshipIds}
                  onChange={(event) => setRelationshipIds(event.target.value)}
                  placeholder={t`Comma-separated entity IDs`}
                  className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100"
                />
              </label>
              <button
                type="button"
                onClick={() => derivativeMutation.mutate('thumbnail')}
                disabled={derivativeMutation.isPending}
                className="min-h-[44px] self-end rounded-md border border-noir-600 px-4 text-sm text-pearl-200"
              >
                {t`Generate thumbnail`}
              </button>
              <button
                type="button"
                onClick={() => derivativeMutation.mutate('clip')}
                disabled={derivativeMutation.isPending}
                className="min-h-[44px] self-end rounded-md border border-noir-600 px-4 text-sm text-pearl-200"
              >
                {t`Generate clip`}
              </button>
            </div>
          )}
          {(bulkMutation.isError || deleteMutation.isError || derivativeMutation.isError) && (
            <div role="alert" className="mt-3 text-sm text-crimson-300">
              <p>
                {(bulkMutation.error || deleteMutation.error || derivativeMutation.error)?.message}
              </p>
              {deleteMutation.isError && selection.size === 1 && (
                <button
                  type="button"
                  onClick={() => {
                    if (
                      window.confirm(
                        t`Remove this image from its galleries and delete only its catalog record? The physical file is preserved.`
                      )
                    )
                      deleteMutation.mutate(true);
                  }}
                  className="mt-3 min-h-[44px] rounded-md border border-crimson-700 px-4 text-crimson-100"
                >
                  {t`Force remove catalog record`}
                </button>
              )}
            </div>
          )}
        </section>
      )}

      {imagesQuery.isLoading && (
        <div role="status" className="py-12 text-center text-sm text-pearl-500">
          {t`Loading images…`}
        </div>
      )}
      {requestedImageId && requestedImageQuery.isLoading && (
        <div role="status" className="mt-6 text-sm text-pearl-500">
          {t`Loading selected image…`}
        </div>
      )}
      {requestedImageId && requestedImageQuery.isError && (
        <div role="alert" className="mt-6 text-sm text-crimson-300">
          {t`The selected image is unavailable.`}
        </div>
      )}
      {requestedImageQuery.data && (
        <section className="mt-6 border-y border-noir-700 py-4" aria-label={t`Selected image`}>
          <Suspense fallback={<div role="status">{t`Loading images…`}</div>}>
            <CatalogImageGrid
              images={[requestedImageQuery.data]}
              libraryId={libraryId}
              imagesAllowed={clientPolicy.imagesAllowed}
            />
          </Suspense>
        </section>
      )}
      {imagesQuery.isError && (
        <div role="alert" className="py-12 text-center text-sm text-crimson-300">
          <p>{imagesQuery.error.message}</p>
          <button
            type="button"
            onClick={() => imagesQuery.refetch()}
            className="mt-3 min-h-[44px] rounded-md border border-noir-600 px-4 text-pearl-200"
          >
            {t`Try again`}
          </button>
        </div>
      )}
      {!imagesQuery.isLoading && !imagesQuery.isError && (
        <div className="mt-6">
          <Suspense fallback={<div role="status">{t`Loading images…`}</div>}>
            <CatalogImageGrid
              images={
                requestedImageQuery.data
                  ? images.filter((image) => image.id !== requestedImageId)
                  : images
              }
              libraryId={libraryId}
              imagesAllowed={clientPolicy.imagesAllowed}
              selectable={isAdmin}
              selectedIds={selection.ids}
              onSelectionChange={toggleSelection}
            />
          </Suspense>
        </div>
      )}
      {imagesQuery.hasNextPage && (
        <div className="mt-6 flex justify-center">
          <Suspense fallback={null}>
            <AutoLoadSentinel
              hasNextPage
              isFetchingNextPage={imagesQuery.isFetchingNextPage}
              paused={imagesQuery.isFetchNextPageError}
              onLoadMore={imagesQuery.fetchNextPage}
            />
          </Suspense>
          <button
            type="button"
            onClick={() => imagesQuery.fetchNextPage()}
            disabled={imagesQuery.isFetchingNextPage}
            className="min-h-[44px] rounded-md border border-noir-600 px-5 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
          >
            {imagesQuery.isFetchingNextPage ? t`Loading…` : t`Load more`}
          </button>
        </div>
      )}
    </div>
  );
};

export default Images;
