import React, { useState } from 'react';
import { t } from '@lingui/core/macro';
import { useQuery } from '@tanstack/react-query';
import { ArrowPathIcon, PhotoIcon, TrashIcon } from '@heroicons/react/24/outline';

import type {
  ArtworkRole,
  ArtworkTarget,
  ArtworkTargetKind,
  CatalogArtwork,
} from '../../../platform/velvet/generatedAssetsSdk';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  generateCatalogArtworkMutation,
  resetCatalogArtworkMutation,
  selectCatalogArtworkMutation,
} from '../../../platform/admin/generatedAssetsQueries';
import { catalogArtworkQuery } from '../../../platform/velvet/catalogArtworkQueries';

interface ArtworkLifecycleAdminProps {
  libraryId: string;
}

const ROLES: Record<ArtworkTargetKind, ArtworkRole> = {
  scene: 'cover',
  image: 'thumbnail',
  gallery: 'cover',
  marker: 'marker',
  performer: 'portrait',
  studio: 'logo',
};

const ACTIVE_STATUSES = new Set(['pending', 'running']);

const artworkStatusLabel = (status: CatalogArtwork['status']): string => {
  const labels: Record<CatalogArtwork['status'], string> = {
    missing: t`Missing`,
    pending: t`Pending`,
    running: t`Running`,
    ready: t`Ready`,
    failed: t`Failed`,
    stale: t`Stale`,
  };
  return labels[status];
};

const artworkRoleLabel = (role: ArtworkRole): string => {
  const labels: Record<ArtworkRole, string> = {
    cover: t`cover`,
    thumbnail: t`thumbnail`,
    marker: t`marker frame`,
    portrait: t`portrait`,
    logo: t`logo`,
    mark: t`mark`,
  };
  return labels[role];
};

const ArtworkLifecycleAdmin: React.FC<ArtworkLifecycleAdminProps> = ({ libraryId }) => {
  const [targetKind, setTargetKind] = useState<ArtworkTargetKind>('scene');
  const [targetId, setTargetId] = useState('');
  const [assetId, setAssetId] = useState('');
  const [inspectedTarget, setInspectedTarget] = useState<ArtworkTarget | null>(null);
  const role = ROLES[targetKind];
  const artwork = useQuery(catalogArtworkQuery(inspectedTarget));
  const generate = useAdminMutation(generateCatalogArtworkMutation);
  const select = useAdminMutation(selectCatalogArtworkMutation, {
    onSuccess: () => setAssetId(''),
  });
  const reset = useAdminMutation(resetCatalogArtworkMutation);
  const error = artwork.error || generate.error || select.error || reset.error;
  const current = artwork.data;
  const roleLabel = artworkRoleLabel(role);
  const targetMatchesDraft =
    inspectedTarget?.libraryId === libraryId &&
    inspectedTarget.targetKind === targetKind &&
    inspectedTarget.targetId === targetId.trim();

  return (
    <section className="mt-5 rounded-lg border border-noir-700 bg-noir-900 p-4">
      <div>
        <h3 className="text-sm font-semibold text-pearl-100">{t`Catalog artwork`}</h3>
        <p className="mt-1 max-w-3xl text-xs text-pearl-500">
          {t`Generate deterministic covers and thumbnails from the selected catalog target, or select an existing ready asset.`}
        </p>
      </div>

      <div className="mt-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <label className="text-xs font-medium text-pearl-400">
          {t`Target type`}
          <select
            value={targetKind}
            onChange={(event) => {
              setTargetKind(event.target.value as ArtworkTargetKind);
              setInspectedTarget(null);
            }}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
          >
            <option value="scene">{t`Scene cover`}</option>
            <option value="image">{t`Image thumbnail`}</option>
            <option value="gallery">{t`Gallery cover`}</option>
            <option value="marker">{t`Marker frame`}</option>
            <option value="performer">{t`Performer portrait`}</option>
            <option value="studio">{t`Studio logo`}</option>
          </select>
        </label>
        <label className="text-xs font-medium text-pearl-400 sm:col-span-1 lg:col-span-2">
          {t`Target ID`}
          <input
            value={targetId}
            onChange={(event) => setTargetId(event.target.value)}
            placeholder={t`Catalog UUID`}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 font-mono text-sm text-pearl-100 placeholder:font-sans placeholder:text-pearl-500"
          />
        </label>
        <div className="flex items-end">
          <button
            type="button"
            disabled={!libraryId || !targetId.trim()}
            onClick={() =>
              setInspectedTarget({
                libraryId,
                targetKind,
                targetId: targetId.trim(),
                role,
              })
            }
            className="min-h-[44px] w-full rounded-md border border-noir-600 px-3 text-sm font-medium text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
          >
            {t`Inspect artwork`}
          </button>
        </div>
      </div>

      {inspectedTarget && targetMatchesDraft && (
        <div className="mt-4 border-t border-noir-700 pt-4">
          {artwork.isPending ? (
            <p role="status" className="text-sm text-pearl-500">
              {t`Loading artwork…`}
            </p>
          ) : current ? (
            <div className="grid gap-4 lg:grid-cols-[minmax(0,1fr)_16rem]">
              <div>
                <p className="text-xs uppercase tracking-wide text-pearl-500">{t`Status`}</p>
                <p aria-live="polite" className="mt-1 text-sm font-medium text-pearl-100">
                  {artworkStatusLabel(current.status)}
                </p>
                <dl className="mt-3 grid gap-2 text-xs text-pearl-400 sm:grid-cols-2">
                  <div>
                    <dt className="text-pearl-500">{t`Recipe`}</dt>
                    <dd>{current.recipeVersion || '—'}</dd>
                  </div>
                  <div>
                    <dt className="text-pearl-500">{t`Asset ID`}</dt>
                    <dd className="break-all font-mono">{current.assetId || '—'}</dd>
                  </div>
                </dl>
                <div className="mt-4 flex flex-wrap gap-2">
                  <button
                    type="button"
                    disabled={
                      generate.isPending ||
                      ACTIVE_STATUSES.has(current.status) ||
                      targetKind === 'performer' ||
                      targetKind === 'studio'
                    }
                    onClick={() =>
                      inspectedTarget && generate.mutate({ target: inspectedTarget, current })
                    }
                    className="inline-flex min-h-[44px] items-center gap-2 rounded-md bg-crimson-700 px-4 text-sm font-medium text-white hover:bg-crimson-600 disabled:opacity-50"
                  >
                    <PhotoIcon className="h-4 w-4" />
                    {generate.isPending
                      ? t`Queueing…`
                      : current.assetId
                        ? t`Regenerate ${roleLabel}`
                        : t`Generate ${roleLabel}`}
                  </button>
                  <button
                    type="button"
                    disabled={reset.isPending || current.status === 'missing'}
                    onClick={() => inspectedTarget && reset.mutate(inspectedTarget)}
                    className="inline-flex min-h-[44px] items-center gap-2 rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
                  >
                    <TrashIcon className="h-4 w-4" /> {t`Reset selection`}
                  </button>
                </div>
                <div className="mt-4 flex flex-col gap-2 sm:flex-row">
                  <label className="min-w-0 flex-1 text-xs font-medium text-pearl-400">
                    {t`Existing asset ID`}
                    <input
                      value={assetId}
                      onChange={(event) => setAssetId(event.target.value)}
                      className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 font-mono text-sm text-pearl-100"
                    />
                  </label>
                  <button
                    type="button"
                    disabled={!assetId.trim() || select.isPending}
                    onClick={() =>
                      inspectedTarget &&
                      select.mutate({ target: inspectedTarget, assetId: assetId.trim() })
                    }
                    className="mt-auto min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
                  >
                    {t`Select existing asset`}
                  </button>
                </div>
              </div>
              <div className="aspect-video overflow-hidden rounded-md border border-noir-700 bg-noir-950">
                {current.status === 'ready' && current.url ? (
                  <img
                    src={current.url}
                    alt={t`Selected ${roleLabel} artwork`}
                    className="h-full w-full object-contain"
                  />
                ) : (
                  <div className="flex h-full items-center justify-center px-4 text-center text-xs text-pearl-500">
                    <ArrowPathIcon className="me-2 h-4 w-4" />
                    {current.status === 'missing'
                      ? t`No artwork selected.`
                      : t`Artwork preview is available when generation completes.`}
                  </div>
                )}
              </div>
            </div>
          ) : null}
        </div>
      )}

      {error && (
        <p
          role="alert"
          className="mt-4 rounded-md border border-crimson-800 bg-crimson-950/30 px-3 py-2 text-sm text-crimson-200"
        >
          {t`The artwork operation could not be completed. Try again or check the server logs.`}
        </p>
      )}
    </section>
  );
};

export default ArtworkLifecycleAdmin;
