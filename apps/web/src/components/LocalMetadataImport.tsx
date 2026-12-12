import React, { useState } from 'react';
import { t } from '@lingui/core/macro';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { importLocalMetadata, type LocalMetadataResult } from '../platform/admin/localMetadataApi';
import { refreshSceneArtwork } from '../platform/velvet/catalogArtworkQueries';
import { VelvetSdkError } from '../platform/velvet/sdkTransport';

export default function LocalMetadataImport({
  libraryId,
  sceneId,
  isFilm = false,
}: {
  libraryId: string;
  sceneId: string;
  isFilm?: boolean;
}): React.ReactElement {
  const client = useQueryClient();
  const [preview, setPreview] = useState<LocalMetadataResult | null>(null);
  const action = useMutation({
    mutationFn: (apply: boolean) =>
      importLocalMetadata(
        libraryId,
        sceneId,
        apply && preview
          ? { apply: true, locationId: preview.locationId, expectedDigest: preview.digest }
          : {}
      ),
    onSuccess: (result) => {
      setPreview(result);
      if (result.applied) refreshSceneArtwork(client, libraryId, sceneId);
    },
    onError: (error) => {
      if (error instanceof VelvetSdkError && error.code === 'local_metadata_changed')
        setPreview(null);
    },
  });
  const labels = {
    title: t`Title`,
    description: t`Description`,
    release_date: t`Release date`,
    studio: t`Studio`,
    performers: t`Performers`,
    tags: t`Tags`,
  };
  const error = action.error instanceof VelvetSdkError ? action.error.code : '';
  const button =
    'min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50';
  return (
    <section aria-label={t`Local NFO metadata`} className="mt-6 border-t border-noir-700 pt-5">
      <h3 className="text-sm font-medium text-pearl-200">{t`Local NFO metadata`}</h3>
      <p className="mt-2 max-w-prose text-sm text-pearl-400">
        {isFilm
          ? t`Preview metadata and a poster beside the film file. Requires the optional Local NFO Metadata plugin.`
          : t`Preview metadata and a poster beside the scene file. Requires the optional Local NFO Metadata plugin.`}
      </p>
      <div className="mt-3 flex flex-wrap gap-3">
        <button
          type="button"
          className={button}
          disabled={action.isPending}
          onClick={() => {
            setPreview(null);
            action.mutate(false);
          }}
        >{t`Preview local NFO`}</button>
        {preview && !preview.applied && (
          <button
            type="button"
            className={button}
            disabled={action.isPending}
            onClick={() => action.mutate(true)}
          >{t`Import local metadata`}</button>
        )}
      </div>
      {action.isPending && (
        <p role="status" className="mt-3 text-sm text-pearl-400">{t`Reading local metadata…`}</p>
      )}
      {action.isError && (
        <p role="alert" className="mt-3 max-w-prose text-sm text-crimson-300">
          {error === 'local_metadata_unavailable'
            ? t`Install and enable Local NFO Metadata in Plugins, then try again.`
            : error === 'local_metadata_not_found'
              ? isFilm
                ? t`No NFO was found beside an available film file.`
                : t`No NFO was found beside an available scene file.`
              : error === 'local_metadata_changed'
                ? t`The local files changed. Preview them again before importing.`
                : t`Local metadata could not be imported. Check the NFO and poster files, then try again.`}
        </p>
      )}
      {preview && !preview.applied && (
        <div className="mt-4 max-w-prose text-sm">
          <p className="text-pearl-400">{preview.nfoFile}</p>
          <dl className="mt-3 space-y-3">
            {preview.claims.map((claim) => (
              <div key={claim.field}>
                <dt className="text-pearl-400">{labels[claim.field]}</dt>
                <dd className="mt-1 whitespace-pre-wrap break-words text-pearl-100">
                  {displayValue(claim.value)}
                </dd>
              </div>
            ))}
          </dl>
          {preview.posterAvailable && (
            <p className="mt-3 text-pearl-300">{t`Local poster available.`}</p>
          )}
          <p className="mt-3 text-pearl-400">{t`Import keeps manual edits and the original files.`}</p>
        </div>
      )}
      {preview?.applied && (
        <p role="status" className="mt-3 text-sm text-pearl-300">
          {t`Local metadata imported. Manual edits are preserved.`}
          {preview.posterQueued ? ` ${t`Poster queued as an artwork candidate.`}` : ''}
        </p>
      )}
      {preview?.warning === 'poster_import_failed' && (
        <p
          role="alert"
          className="mt-2 text-sm text-amber-300"
        >{t`Metadata was imported, but the poster could not be stored. Preview and import again to retry.`}</p>
      )}
    </section>
  );
}
function displayValue(value: unknown): string {
  if (typeof value === 'string') return value;
  if (Array.isArray(value)) return value.map(displayValue).filter(Boolean).join(', ');
  if (value && typeof value === 'object') {
    if ('performer' in value) return displayValue(value.performer);
    if ('name' in value && typeof value.name === 'string') return value.name;
  }
  return '';
}
