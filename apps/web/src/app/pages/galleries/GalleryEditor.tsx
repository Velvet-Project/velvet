import { t } from '@lingui/core/macro';
import { useState, useEffect } from 'react';
import { useMutation, useQuery } from '@tanstack/react-query';
import { catalogGalleryQuery } from '../../../modules/browse/catalogCollection';
import {
  deleteCatalogGallery,
  updateCatalogGallery,
  type CatalogGallery,
} from '../../../platform/velvet/imageGallerySdk';

interface Props {
  galleryId: string;
  libraryId: string;
  refresh: () => Promise<unknown>;
  onDeleted: () => void;
}
/** Edits the whole gallery, with what the viewer blocked: a save replaces all its items. */
export default function GalleryEditor({ galleryId, ...props }: Props) {
  const gallery = useQuery(catalogGalleryQuery(props.libraryId, galleryId, {}));
  if (gallery.data) return <LoadedGalleryEditor gallery={gallery.data} {...props} />;
  return gallery.isError ? (
    <p role="alert">{gallery.error.message}</p>
  ) : (
    <p role="status">{t`Loading gallery…`}</p>
  );
}

function LoadedGalleryEditor({
  gallery,
  libraryId,
  refresh,
  onDeleted,
}: Omit<Props, 'galleryId'> & { gallery: CatalogGallery }) {
  const [editedName, setEditedName] = useState('');
  const [editedDescription, setEditedDescription] = useState('');
  const [editedCover, setEditedCover] = useState('');
  const [editedChapters, setEditedChapters] = useState('[]');
  const [editedItems, setEditedItems] = useState('[]');
  const [editedRelationships, setEditedRelationships] = useState('');
  useEffect(() => {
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
  }, [gallery]);
  const updateMutation = useMutation({
    mutationFn: () =>
      updateCatalogGallery(libraryId, gallery.id, {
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
    onSuccess: refresh,
  });

  const deleteMutation = useMutation({
    mutationFn: () => deleteCatalogGallery(libraryId, gallery.id),
    onSuccess: async () => {
      onDeleted();
      await refresh();
    },
  });

  return (
    <>
      {' '}
      <section
        id="gallery-editor"

        aria-label={t`Edit gallery`}
        className="mt-4 rounded-lg border border-noir-700 bg-noir-850 p-4"
      >
        <p className="mt-2 text-xs text-pearl-500">{t`Evidence records: ${gallery.relationshipEvidence.length}`}</p>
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
      {(updateMutation.isError || deleteMutation.isError) && (
        <p role="alert" className="my-3 text-sm text-crimson-300">
          {(updateMutation.error || deleteMutation.error)?.message}
        </p>
      )}
    </>
  );
}
