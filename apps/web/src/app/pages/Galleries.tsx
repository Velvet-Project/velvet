import React, { Suspense, lazy, useEffect, useRef, useState } from 'react';
import { t } from '@lingui/core/macro';
import { Link } from '@tanstack/react-router';
import { useMutation, useQuery } from '@tanstack/react-query';
import { ArrowLeftIcon, ChevronDownIcon, PhotoIcon } from '@heroicons/react/24/outline';

import GalleryCardActions from '../../components/GalleryCardActions';
import GalleryCover from '../../components/GalleryCover';
import HomeRedirect from '../../components/HomeRedirect';
import { useScopedClientPolicy } from '../context/ClientPolicyProvider';
import { useSessionAuth } from '../context/SessionAuthProvider';
import { hasAdminAccess } from '../../platform/admin/access';
import { isClientPolicyFresh } from '../../platform/policy/clientPolicy';
import { deleteCatalogGallery, updateCatalogGallery } from '../../platform/velvet/imageGallerySdk';
import {
  parseGalleriesRouteSearch,
  useCatalogBrowseRoute,
} from '../../modules/browse/catalogBrowseRouteState';
import {
  MAX_BULK_SELECTION,
  catalogGalleriesSource,
  catalogGalleryQuery,
  useCatalogCollection,
} from '../../modules/browse/catalogCollection';

// Auto-load is an enhancement of the Load more button; it arrives after the page.
const AutoLoadSentinel = lazy(() => import('../../components/AutoLoadSentinel'));
// Only administrators manage galleries, so their tools load when first opened.
const CatalogImageGrid = lazy(() => import('../../components/CatalogImageGrid'));
const GalleryAdministration = lazy(() => import('./galleries/GalleryAdministration'));

const Galleries: React.FC = () => {
  const route = useCatalogBrowseRoute(parseGalleriesRouteSearch);
  const { libraryId } = route;
  const requestedEntityId = route.search.entityId || route.search.performer;
  const selectedGalleryId = route.search.gallery || null;
  const lastOpenedGalleryRef = useRef<string | null>(null);
  const [isSelecting, setIsSelecting] = useState(false);
  const [square, setSquare] = useState(true);
  const [showManage, setShowManage] = useState(false);
  // Opened once, the tools stay mounted (hidden when closed) so a draft survives closing them.
  const [manageOpened, setManageOpened] = useState(false);
  const isEditing = !!selectedGalleryId && selectedGalleryId === route.search.edit;
  const openGallery = (galleryId: string | null, edit = false) => {
    if (galleryId) lastOpenedGalleryRef.current = galleryId;
    route.setSearch({
      gallery: galleryId ?? undefined,
      edit: edit && galleryId ? galleryId : undefined,
    });
  };
  const detailHeadingRef = useRef<HTMLHeadingElement>(null);
  const focusedGalleryRef = useRef<string | null>(null);
  const { user } = useSessionAuth();
  const isAdmin = hasAdminAccess(user);
  const [editedName, setEditedName] = useState('');
  const [editedDescription, setEditedDescription] = useState('');
  const [editedCover, setEditedCover] = useState('');
  const [editedChapters, setEditedChapters] = useState('[]');
  const [editedItems, setEditedItems] = useState('[]');
  const [editedRelationships, setEditedRelationships] = useState('');
  const clientPolicy = useScopedClientPolicy(libraryId);
  const galleriesAllowed = clientPolicy.isReady && clientPolicy.galleriesAllowed;
  const collection = useCatalogCollection(catalogGalleriesSource, {
    libraryId,
    scope: requestedEntityId,
    enabled: galleriesAllowed,
  });
  const { query: galleriesQuery, items: galleries, selection } = collection;
  const clearSelection = selection.clear;
  useEffect(() => {
    clearSelection();
    setIsSelecting(false);
  }, [libraryId, requestedEntityId, clearSelection]);
  const galleryQuery = useQuery({
    ...catalogGalleryQuery(libraryId, selectedGalleryId),
    enabled: Boolean(libraryId && selectedGalleryId && galleriesAllowed),
  });
  useEffect(() => {
    if (!selectedGalleryId) {
      focusedGalleryRef.current = null;
      if (lastOpenedGalleryRef.current) {
        document.getElementById(`gallery-${lastOpenedGalleryRef.current}`)?.focus();
        lastOpenedGalleryRef.current = null;
      }
      return;
    }
    if (!detailHeadingRef.current || focusedGalleryRef.current === selectedGalleryId) return;
    focusedGalleryRef.current = selectedGalleryId;
    detailHeadingRef.current?.focus({ preventScroll: true });
    detailHeadingRef.current?.scrollIntoView?.({ block: 'start' });
  }, [selectedGalleryId, galleriesAllowed, route.isLoading]);
  useEffect(() => {
    const gallery = galleryQuery.data;
    if (!gallery) return;
    setEditedName(gallery.name);
    setEditedDescription(gallery.description);
    setEditedCover(gallery.coverImageId);
    setEditedChapters(JSON.stringify(gallery.chapters, null, 2));
    setEditedItems(
      JSON.stringify(
        gallery.items.map((item) => ({
          imageId: item.image.id,
          position: item.position,
          chapterIndex: item.chapterIndex,
        })),
        null,
        2
      )
    );
    setEditedRelationships(gallery.relationships.map((item) => item.id).join(', '));
  }, [galleryQuery.data]);
  const updateMutation = useMutation({
    mutationFn: () =>
      updateCatalogGallery(libraryId, selectedGalleryId || '', {
        name: editedName,
        description: editedDescription,
        coverImageId: editedCover,
        chapters: JSON.parse(editedChapters),
        items: JSON.parse(editedItems),
        relationshipIds: editedRelationships
          .split(',')
          .map((value) => value.trim())
          .filter(Boolean),
      }),
    onSuccess: collection.refresh,
  });
  const bulkMutation = collection.saveSelection;
  const deleteMutation = useMutation({
    mutationFn: () => deleteCatalogGallery(libraryId, selectedGalleryId || ''),
    onSuccess: async () => {
      openGallery(null);
      await collection.refresh();
    },
  });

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
  if (
    libraryId &&
    (!clientPolicy.isReady ||
      (!clientPolicy.galleriesAllowed && !isClientPolicyFresh(clientPolicy.policy)))
  ) {
    return (
      <div role="status" className="py-12 text-center text-sm text-pearl-500">
        {t`Checking server policy…`}
      </div>
    );
  }
  if (libraryId && !clientPolicy.galleriesAllowed) {
    return <HomeRedirect />;
  }

  return (
    <div className="mx-auto min-h-full max-w-7xl px-4 py-6 sm:px-6 lg:px-8">
      <header
        className={`flex flex-wrap items-center justify-between gap-x-4 gap-y-3 ${selectedGalleryId ? '' : 'border-b border-noir-700 pb-4'}`}
      >
        <div className={selectedGalleryId ? 'min-w-0 flex-1' : 'min-w-0'}>
          {selectedGalleryId ? (
            <div className="flex items-start gap-2">
              {route.search.performer ? (
                <Link
                  to="/performer/$id"
                  params={{ id: route.search.performer }}
                  hash="performer-galleries-heading"
                  search={{ tab: 'galleries', source: route.search.source || undefined }}
                  aria-label={t`Back to performer`}
                  title={t`Back to performer`}
                  className="inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-md text-pearl-300 hover:bg-noir-800 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                >
                  <ArrowLeftIcon className="rtl:-scale-x-100 h-5 w-5" aria-hidden="true" />
                </Link>
              ) : (
                <button
                  type="button"
                  onClick={() => openGallery(null)}
                  aria-label={t`Back to galleries`}
                  title={t`Back to galleries`}
                  className="inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-md text-pearl-300 hover:bg-noir-800 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                >
                  <ArrowLeftIcon className="rtl:-scale-x-100 h-5 w-5" aria-hidden="true" />
                </button>
              )}
              <h1
                ref={detailHeadingRef}
                tabIndex={-1}
                id="gallery-detail-title"
                title={galleryQuery.data?.name}
                className="line-clamp-2 min-w-0 scroll-mt-24 break-words text-lg font-semibold leading-6 text-pearl-50 focus:outline-none sm:text-xl"
              >
                {galleryQuery.data?.name || t`Gallery`}
              </h1>
            </div>
          ) : (
            <>
              <h1 className="text-2xl font-semibold tracking-tight text-pearl-50">{t`Galleries`}</h1>
              {requestedEntityId && (
                <Link
                  to="/galleries"
                  search={{ library: libraryId }}
                  className="inline-flex min-h-11 items-center text-sm text-pearl-300 underline-offset-4 hover:underline"
                >
                  {t`Show every gallery`}
                </Link>
              )}
            </>
          )}
        </div>
        <div className="flex max-w-full flex-wrap items-center gap-2 sm:gap-3">
          {isAdmin && !selectedGalleryId && (
            <>
              <button
                type="button"
                aria-pressed={isSelecting}
                onClick={() => {
                  selection.clear();
                  setIsSelecting(!isSelecting);
                }}
                className="min-h-11 rounded-md px-3 text-sm text-pearl-300 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
              >
                {isSelecting ? t`Cancel selection` : t`Select galleries`}
              </button>
              <button
                type="button"
                aria-expanded={showManage}
                aria-controls="gallery-administration"
                onClick={() => {
                  setShowManage(!showManage);
                  setManageOpened(true);
                }}
                className="inline-flex min-h-11 items-center gap-2 rounded-md px-3 text-sm text-pearl-300 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
              >
                {t`Manage galleries`}
                <ChevronDownIcon className="h-4 w-4" aria-hidden="true" />
              </button>
            </>
          )}
        </div>
      </header>

      <div hidden={Boolean(selectedGalleryId)}>
        {isAdmin && manageOpened && (
          <div hidden={!showManage}>
            <Suspense fallback={null}>
              <GalleryAdministration libraryId={libraryId} onChanged={collection.refresh} />
            </Suspense>
          </div>
        )}

        {isAdmin && isSelecting && selection.size > 0 && (
          <section
            className="mt-5 rounded-lg border border-noir-700 bg-noir-850 p-4"
            aria-label={t`Bulk gallery edit`}
          >
            <p className="text-sm font-medium text-pearl-100">{t`${selection.size} selected`}</p>
            {selection.size >= MAX_BULK_SELECTION && (
              <p role="status" className="mt-1 text-xs text-amber-200">
                {t`The server accepts at most 100 galleries in one bulk edit.`}
              </p>
            )}
            <div className="mt-3 flex flex-col gap-3 sm:flex-row">
              <label className="flex-1 text-sm text-pearl-400">
                {t`Description`}
                <input
                  value={collection.description}
                  onChange={(event) => collection.setDescription(event.target.value)}
                  maxLength={4000}
                  className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100"
                />
              </label>
              <button
                type="button"
                onClick={() => bulkMutation.mutate()}
                disabled={bulkMutation.isPending}
                className="min-h-[44px] self-end rounded-md bg-crimson-700 px-4 text-sm text-pearl-50 hover:bg-crimson-600 disabled:opacity-50"
              >
                {t`Save selected`}
              </button>
            </div>
            {bulkMutation.isError && (
              <p role="alert" className="mt-3 text-sm text-crimson-300">
                {bulkMutation.error.message}
              </p>
            )}
          </section>
        )}

        {galleriesQuery.isLoading && (
          <div role="status" className="py-12 text-center text-sm text-pearl-500">
            {t`Loading galleries…`}
          </div>
        )}
        {galleriesQuery.isError && (
          <div role="alert" className="py-12 text-center text-sm text-crimson-300">
            <p>{galleriesQuery.error.message}</p>
            <button
              type="button"
              onClick={() => galleriesQuery.refetch()}
              className="mt-3 min-h-[44px] rounded-md border border-noir-600 px-4 text-pearl-200"
            >
              {t`Try again`}
            </button>
          </div>
        )}
        {!galleriesQuery.isLoading && !galleriesQuery.isError && galleries.length === 0 && (
          <div className="mt-12 py-10 text-center">
            <PhotoIcon className="mx-auto h-6 w-6 text-pearl-600" aria-hidden="true" />
            <p className="mt-3 text-sm font-medium text-pearl-300">{t`No galleries yet`}</p>
          </div>
        )}
        <ul
          aria-label={t`Galleries`}
          className="mt-5 grid grid-cols-2 gap-x-3 gap-y-5 sm:grid-cols-3 sm:gap-x-4 lg:grid-cols-4 xl:grid-cols-5 2xl:grid-cols-6"
        >
          {galleries.map((gallery) => {
            return (
              <li key={gallery.id} className="group relative">
                {isAdmin && isSelecting && (
                  <label className="absolute start-2 top-2 z-10 flex min-h-[44px] min-w-[44px] items-center justify-center rounded-md bg-noir-950/85">
                    <input
                      type="checkbox"
                      checked={selection.has(gallery.id)}
                      onChange={(event) => selection.toggle(gallery.id, event.target.checked)}
                      aria-label={t`Select ${gallery.name}`}
                      disabled={!selection.canSelect(gallery.id)}
                      className="h-5 w-5 accent-crimson-600"
                    />
                  </label>
                )}
                <button
                  id={`gallery-${gallery.id}`}
                  type="button"
                  onClick={() =>
                    isSelecting
                      ? selection.toggle(gallery.id, !selection.has(gallery.id))
                      : openGallery(gallery.id)
                  }
                  className="group block w-full min-w-0 rounded-lg text-start focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                  aria-pressed={isSelecting ? selection.has(gallery.id) : undefined}
                  aria-label={
                    isSelecting ? t`Toggle selection for ${gallery.name}` : t`Open ${gallery.name}`
                  }
                >
                  <div className="flex aspect-square items-center justify-center overflow-hidden rounded-lg border border-noir-700 bg-noir-850 transition-colors group-hover:border-noir-500">
                    <GalleryCover gallery={gallery} imagesAllowed={clientPolicy.imagesAllowed} />
                  </div>
                  <div className="pt-3">
                    <h2
                      className="line-clamp-2 break-words text-sm font-medium leading-5 text-pearl-200 group-hover:text-pearl-50"
                      title={gallery.name}
                    >
                      {gallery.name}
                    </h2>
                    <p className="mt-1 text-xs text-pearl-500">
                      {t`${gallery.itemCount} images`}
                      {gallery.chapterCount > 0 && (
                        <span>
                          {' · '}
                          {t`${gallery.chapterCount} chapters`}
                        </span>
                      )}
                    </p>
                  </div>
                </button>
                {isAdmin && !isSelecting && (
                  <GalleryCardActions
                    title={gallery.name}
                    search={{ gallery: gallery.id, library: libraryId }}
                    onOpen={(edit) => openGallery(gallery.id, edit)}
                    onSelect={() => {
                      setIsSelecting(true);
                      selection.toggle(gallery.id, true);
                    }}
                  />
                )}
              </li>
            );
          })}
        </ul>

        {galleriesQuery.hasNextPage && (
          <div className="mt-6 flex flex-col items-center gap-2">
            <Suspense fallback={null}>
              <AutoLoadSentinel
                hasNextPage
                isFetchingNextPage={galleriesQuery.isFetchingNextPage}
                paused={galleriesQuery.isFetchNextPageError}
                onLoadMore={galleriesQuery.fetchNextPage}
              />
            </Suspense>
            <p className="text-xs text-pearl-500">{t`Showing ${galleries.length} of ${collection.total} galleries`}</p>
            <button
              type="button"
              onClick={() => galleriesQuery.fetchNextPage()}
              disabled={galleriesQuery.isFetchingNextPage}
              className="min-h-[44px] rounded-md border border-noir-600 px-5 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
            >
              {galleriesQuery.isFetchingNextPage ? t`Loading…` : t`Load more`}
            </button>
          </div>
        )}
      </div>
      {selectedGalleryId && (
        <section className="mt-2" aria-labelledby="gallery-detail-title">
          <div className="flex items-center gap-4 border-b border-noir-700 py-3">
            {galleryQuery.data && (
              <GalleryCover
                key={galleryQuery.data.id}
                gallery={galleryQuery.data}
                imagesAllowed={clientPolicy.imagesAllowed}
                hero
              />
            )}
            <div className="min-w-0">
              <div className="min-w-0">
                {galleryQuery.data && (
                  <p className="mt-2 text-sm text-pearl-400">
                    {t`${galleryQuery.data.itemCount} images`}
                    {galleryQuery.data.chapterCount > 0 && (
                      <span>
                        {' · '}
                        {t`${galleryQuery.data.chapterCount} chapters`}
                      </span>
                    )}
                  </p>
                )}
                {galleryQuery.data &&
                  (galleryQuery.data.relationships.length > 0 ||
                    galleryQuery.data.scenes.length > 0) && (
                    <div className="mt-2 flex flex-wrap items-center gap-x-4 text-sm">
                      {galleryQuery.data.relationships.map((entity) => {
                        const href =
                          entity.kind === 'performer' || entity.kind === 'studio'
                            ? `/${entity.kind}/${encodeURIComponent(entity.id)}`
                            : entity.kind === 'tag'
                              ? `/scenes?tags=${encodeURIComponent(entity.id)}&library=${encodeURIComponent(libraryId)}`
                              : null;
                        return href ? (
                          <Link
                            key={entity.id}
                            to={href}
                            className="inline-flex min-h-11 max-w-full items-center break-words text-crimson-300 underline-offset-4 hover:underline"
                          >
                            {entity.name}
                          </Link>
                        ) : (
                          <span key={entity.id} className="break-words text-pearl-400">
                            {entity.name}
                          </span>
                        );
                      })}
                      {galleryQuery.data.scenes.map((scene) => (
                        <Link
                          key={scene.id}
                          to="/scene/$id"
                          params={{ id: scene.id }}
                          className="inline-flex min-h-11 max-w-full items-center break-words text-crimson-300 underline-offset-4 hover:underline"
                        >
                          {scene.title}
                        </Link>
                      ))}
                    </div>
                  )}
              </div>
            </div>
          </div>
          {galleryQuery.data && (
            <div className="mt-2 flex items-center justify-between gap-2">
              <div className="flex gap-1 text-sm">
                {[true, false].map((grid) => (
                  <button
                    type="button"
                    key={String(grid)}
                    aria-pressed={square === grid}
                    onClick={() => setSquare(grid)}
                    className="min-h-11 rounded-md px-3 text-pearl-400 hover:bg-noir-800 aria-pressed:bg-noir-800 aria-pressed:text-pearl-50"
                  >
                    {grid ? t`Grid` : t`Original sizes`}
                  </button>
                ))}
              </div>
              {isAdmin && (
                <button
                  type="button"
                  onClick={() => openGallery(selectedGalleryId, !isEditing)}
                  aria-expanded={isEditing}
                  aria-controls="gallery-editor"
                  className="min-h-11 rounded-md px-3 text-sm text-pearl-300 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                >{t`Edit gallery`}</button>
              )}
            </div>
          )}
          {isAdmin && galleryQuery.data && (
            <section
              id="gallery-editor"
              hidden={!isEditing}
              aria-label={t`Edit gallery`}
              className="mt-4 rounded-lg border border-noir-700 bg-noir-850 p-4"
            >
              <p className="mt-2 text-xs text-pearl-500">{t`Evidence records: ${galleryQuery.data.relationshipEvidence.length}`}</p>
              <div className="mt-3 grid gap-3 sm:grid-cols-2">
                <label className="text-sm text-pearl-400">
                  {t`Gallery name`}
                  <input
                    value={editedName}
                    onChange={(event) => setEditedName(event.target.value)}
                    maxLength={160}
                    className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-pearl-100"
                  />
                </label>
                <label className="text-sm text-pearl-400">
                  {t`Description`}
                  <input
                    value={editedDescription}
                    onChange={(event) => setEditedDescription(event.target.value)}
                    maxLength={4000}
                    className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-pearl-100"
                  />
                </label>
                <label className="text-sm text-pearl-400">
                  {t`Cover image ID`}
                  <input
                    value={editedCover}
                    onChange={(event) => setEditedCover(event.target.value)}
                    className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-pearl-100"
                  />
                </label>
                <label className="text-sm text-pearl-400">
                  {t`Relationship IDs`}
                  <input
                    value={editedRelationships}
                    onChange={(event) => setEditedRelationships(event.target.value)}
                    placeholder={t`Comma-separated entity IDs`}
                    className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-pearl-100"
                  />
                </label>
                <label className="text-sm text-pearl-400">
                  {t`Chapters (JSON)`}
                  <textarea
                    value={editedChapters}
                    onChange={(event) => setEditedChapters(event.target.value)}
                    rows={5}
                    spellCheck={false}
                    className="mt-1 w-full rounded-md border border-noir-600 bg-noir-850 p-3 font-mono text-xs text-pearl-100"
                  />
                </label>
                <label className="text-sm text-pearl-400">
                  {t`Ordered items (JSON)`}
                  <textarea
                    value={editedItems}
                    onChange={(event) => setEditedItems(event.target.value)}
                    rows={5}
                    spellCheck={false}
                    className="mt-1 w-full rounded-md border border-noir-600 bg-noir-850 p-3 font-mono text-xs text-pearl-100"
                  />
                </label>
                <div className="flex flex-wrap items-end gap-3 sm:col-span-2">
                  <button
                    type="button"
                    onClick={() => updateMutation.mutate()}
                    disabled={!editedName.trim() || updateMutation.isPending}
                    className="min-h-[44px] rounded-md bg-crimson-700 px-4 text-sm text-pearl-50 hover:bg-crimson-600 disabled:opacity-50"
                  >
                    {t`Save gallery`}
                  </button>
                  <button
                    type="button"
                    onClick={() => {
                      if (
                        window.confirm(
                          t`Delete this gallery? Its image records and physical files are preserved.`
                        )
                      )
                        deleteMutation.mutate();
                    }}
                    disabled={deleteMutation.isPending}
                    className="min-h-[44px] rounded-md border border-crimson-800 px-4 text-sm text-crimson-200 hover:bg-crimson-950/40 disabled:opacity-50"
                  >
                    {t`Delete gallery`}
                  </button>
                </div>
              </div>
            </section>
          )}
          {(updateMutation.isError || deleteMutation.isError) && (
            <p role="alert" className="my-3 text-sm text-crimson-300">
              {(updateMutation.error || deleteMutation.error)?.message}
            </p>
          )}
          {galleryQuery.isLoading && (
            <div role="status" className="py-10 text-center text-sm text-pearl-500">
              {t`Loading gallery…`}
            </div>
          )}
          {galleryQuery.isError && (
            <div role="alert" className="py-10 text-center text-sm text-crimson-300">
              <p>{galleryQuery.error.message}</p>
              <button
                type="button"
                onClick={() => galleryQuery.refetch()}
                className="mt-3 min-h-[44px] rounded-md border border-noir-600 px-4 text-pearl-200"
              >
                {t`Try again`}
              </button>
            </div>
          )}
          {galleryQuery.data && (
            <Suspense fallback={<div role="status">{t`Loading gallery…`}</div>}>
              <div className="mt-2 space-y-6">
                {galleryQuery.data.chapters.map((chapter) => (
                  <section key={chapter.index}>
                    <h3 className="mb-3 text-sm font-medium text-pearl-300">{chapter.title}</h3>
                    <CatalogImageGrid
                      showCaptions={false}
                      layout={square ? 'square' : 'original'}
                      images={galleryQuery.data.items
                        .filter((item) => item.chapterIndex === chapter.index)
                        .sort((left, right) => left.position - right.position)
                        .map((item) => item.image)}
                      libraryId={libraryId}
                      imagesAllowed={clientPolicy.imagesAllowed}
                    />
                  </section>
                ))}
                {(galleryQuery.data.chapters.length === 0 ||
                  galleryQuery.data.items.some((item) => item.chapterIndex === null)) && (
                  <CatalogImageGrid
                    showCaptions={false}
                    layout={square ? 'square' : 'original'}
                    images={galleryQuery.data.items
                      .filter((item) => item.chapterIndex === null)
                      .sort((left, right) => left.position - right.position)
                      .map((item) => item.image)}
                    libraryId={libraryId}
                    imagesAllowed={clientPolicy.imagesAllowed}
                  />
                )}
              </div>
            </Suspense>
          )}
        </section>
      )}
    </div>
  );
};

export default Galleries;
