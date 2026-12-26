import React, { useState } from 'react';
import { t } from '@lingui/core/macro';
import { useMutation } from '@tanstack/react-query';

import {
  createCatalogGallery,
  exportImageGalleryCatalog,
  importImageGalleryCatalog,
  type ImageGallerySnapshot,
} from '../../../platform/velvet/imageGallerySdk';
import { randomUUID } from '../../../utils/randomUUID';

interface GalleryAdministrationProps {
  libraryId: string;
  /** Reads the gallery list again after a change. */
  onChanged: () => Promise<unknown>;
}

/** An administrator's gallery tools: create a manual gallery, export or import a snapshot. */
const GalleryAdministration: React.FC<GalleryAdministrationProps> = ({ libraryId, onChanged }) => {
  const [newGalleryName, setNewGalleryName] = useState('');
  const [newGalleryImages, setNewGalleryImages] = useState('');
  const [portableJSON, setPortableJSON] = useState('');
  const createMutation = useMutation({
    mutationFn: () => {
      const key = randomUUID().replaceAll('-', '');
      const imageIds = newGalleryImages
        .split(',')
        .map((value) => value.trim())
        .filter(Boolean);
      return createCatalogGallery(libraryId, {
        identityNamespace: 'manual',
        identityKey: key,
        name: newGalleryName.trim(),
        kind: 'manual',
        originDigest: (key + key).slice(0, 64),
        coverImageId: imageIds[0],
        chapters: [],
        items: imageIds.map((imageId, position) => ({ imageId, position })),
      });
    },
    onSuccess: async () => {
      setNewGalleryName('');
      setNewGalleryImages('');
      await onChanged();
    },
  });
  const exportMutation = useMutation({
    mutationFn: () => exportImageGalleryCatalog(libraryId),
    onSuccess: (snapshot) => setPortableJSON(JSON.stringify(snapshot, null, 2)),
  });
  const importMutation = useMutation({
    mutationFn: () =>
      importImageGalleryCatalog(libraryId, JSON.parse(portableJSON) as ImageGallerySnapshot),
    onSuccess: onChanged,
  });

  return (
    <section
      id="gallery-administration"
      className="mt-4 rounded-lg border border-noir-700 bg-noir-850 p-4"
      aria-label={t`Gallery administration`}
    >
      <h2 className="text-sm font-medium text-pearl-100">{t`Create manual gallery`}</h2>
      <div className="mt-3 grid gap-3 sm:grid-cols-[1fr_2fr_auto]">
        <label className="text-sm text-pearl-400">
          {t`Name`}
          <input
            value={newGalleryName}
            maxLength={160}
            onChange={(event) => setNewGalleryName(event.target.value)}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100"
          />
        </label>
        <label className="text-sm text-pearl-400">
          {t`Ordered image IDs`}
          <input
            value={newGalleryImages}
            onChange={(event) => setNewGalleryImages(event.target.value)}
            placeholder={t`Comma-separated image IDs`}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100"
          />
        </label>
        <button
          type="button"
          onClick={() => createMutation.mutate()}
          disabled={!newGalleryName.trim() || !newGalleryImages.trim() || createMutation.isPending}
          className="min-h-[44px] self-end rounded-md bg-crimson-700 px-4 text-sm text-pearl-50 disabled:opacity-50"
        >
          {t`Create gallery`}
        </button>
      </div>
      <div className="mt-5 border-t border-noir-700 pt-4">
        <label className="block text-sm text-pearl-400">
          {t`Portable image and gallery snapshot`}
          <textarea
            value={portableJSON}
            onChange={(event) => setPortableJSON(event.target.value)}
            rows={5}
            spellCheck={false}
            className="mt-1 w-full rounded-md border border-noir-600 bg-noir-900 p-3 font-mono text-xs text-pearl-100"
          />
        </label>
        <div className="mt-3 flex flex-wrap gap-3">
          <button
            type="button"
            onClick={() => exportMutation.mutate()}
            disabled={exportMutation.isPending}
            className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200"
          >
            {t`Export snapshot`}
          </button>
          <button
            type="button"
            onClick={() => importMutation.mutate()}
            disabled={!portableJSON.trim() || importMutation.isPending}
            className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200"
          >
            {t`Import snapshot`}
          </button>
        </div>
      </div>
      {(createMutation.isError || exportMutation.isError || importMutation.isError) && (
        <p role="alert" className="mt-3 text-sm text-crimson-300">
          {(createMutation.error || exportMutation.error || importMutation.error)?.message}
        </p>
      )}
    </section>
  );
};

export default GalleryAdministration;
