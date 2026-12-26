import { tmdbFilmArt } from '../platform/velvet/sceneCoverDisplay';
import React, { useState } from 'react';
import { t } from '@lingui/core/macro';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  getCatalogArtwork,
  resetCatalogArtwork,
  selectCatalogArtwork,
  uploadCatalogArtwork,
  type ArtworkUploadRequest,
} from '../platform/velvet/generatedAssetsSdk';
import PolicyImage from './PolicyImage';
import ArtworkFramingEditor from './ArtworkFramingEditor';
import { queryKeys } from '../platform/query/keys';
import { refreshSceneArtwork, sceneCoverTarget } from '../platform/velvet/catalogArtworkQueries';

export default function SceneArtworkPicker({
  libraryId,
  sceneId,
  imagesAllowed,
  isFilm = false,
}: {
  libraryId: string;
  sceneId: string;
  imagesAllowed: boolean;
  isFilm?: boolean;
}): React.ReactElement {
  const client = useQueryClient();
  const [remoteUrl, setRemoteUrl] = useState('');
  const target = sceneCoverTarget(libraryId, sceneId);
  const cover = useQuery({
    queryKey: queryKeys.catalogArtwork(target),
    queryFn: ({ signal }) => getCatalogArtwork(target, signal),
    retry: false,
    refetchInterval: 5000,
  });
  const selection = useMutation({
    mutationFn: async (assetId: string | null) => {
      if (assetId) await selectCatalogArtwork(target, assetId);
      else await resetCatalogArtwork(target);
    },
    onSuccess: () => refreshSceneArtwork(client, libraryId, sceneId),
  });
  const invalidateArtwork = () => refreshSceneArtwork(client, libraryId, sceneId);
  const upload = useMutation({
    mutationFn: (body: ArtworkUploadRequest) => uploadCatalogArtwork(target, body),
    onSuccess: invalidateArtwork,
  });
  const uploadFile = async (file: Blob, filename: string) => {
    if (file.size > 12 * 1024 * 1024) throw new Error('image_too_large');
    const dataBase64 = await blobToBase64(file);
    await upload.mutateAsync({ filename, dataBase64 });
  };
  const candidates = cover.data?.candidates ?? [];
  return (
    <section aria-label={t`Cover artwork`} className="my-5 border-t border-noir-700 pt-4">
      <h3 className="text-sm font-medium text-pearl-200">{t`Cover artwork`}</h3>
      <ArtworkFramingEditor
        target={target}
        startWithOriginal={isFilm}
        imagesAllowed={imagesAllowed}
        onChanged={invalidateArtwork}
      />
      {cover.isPending ? (
        <p role="status" className="mt-3 text-sm text-pearl-500">{t`Loading artwork…`}</p>
      ) : cover.isError ? (
        <p role="alert" className="mt-3 text-sm text-pearl-400">
          {t`Artwork could not be loaded.`}{' '}
          <button
            type="button"
            className="min-h-[44px] underline"
            onClick={() => cover.refetch()}
          >{t`Try again`}</button>
        </p>
      ) : candidates.length === 0 ? (
        <p className="mt-3 text-sm text-pearl-500">{t`No provider artwork has been imported yet.`}</p>
      ) : (
        <ul className="mt-3 grid grid-cols-2 gap-3 sm:grid-cols-3">
          {candidates.map((candidate, index) => {
            const role = isFilm ? tmdbFilmArt(candidate) : undefined;
            const source =
              role === 'poster'
                ? t`TMDB poster`
                : role === 'backdrop'
                  ? t`TMDB backdrop`
                  : candidate.source;
            const number = index + 1;
            return (
              <li key={`${source}-${candidate.assetId}`}>
                <button
                  type="button"
                  aria-label={t`Select ${source} artwork ${number}`}
                  aria-pressed={candidate.selected}
                  disabled={selection.isPending || candidate.status !== 'ready' || !candidate.url}
                  onClick={() => selection.mutate(candidate.assetId)}
                  className={`w-full overflow-hidden rounded-md border text-start focus-visible:outline focus-visible:outline-2 focus-visible:outline-crimson-400 disabled:cursor-default ${candidate.selected ? 'border-crimson-400' : 'border-noir-700 hover:border-pearl-500'}`}
                >
                  {candidate.status === 'ready' && candidate.url ? (
                    <PolicyImage
                      allowed={imagesAllowed}
                      src={candidate.url}
                      alt=""
                      loading="lazy"
                      className={
                        isFilm
                          ? 'h-40 w-full bg-noir-900 object-contain sm:h-48'
                          : 'aspect-video w-full bg-noir-900 object-contain'
                      }
                    />
                  ) : (
                    <div className="flex aspect-video items-center justify-center bg-noir-900 text-sm text-pearl-500">
                      {candidate.status === 'failed'
                        ? t`Generation failed`
                        : candidate.status === 'stale'
                          ? t`Needs regeneration`
                          : t`Processing…`}
                    </div>
                  )}
                  <span className="block truncate px-2 pt-2 text-sm text-pearl-200">
                    {source}
                    {candidate.selected ? t` · Selected` : ''}
                  </span>
                  <span className="block px-2 pb-2 text-xs text-pearl-500">
                    {candidate.width > 0 && candidate.height > 0
                      ? `${candidate.width} × ${candidate.height}`
                      : t`Dimensions pending`}
                  </span>
                </button>
              </li>
            );
          })}
        </ul>
      )}
      {candidates.length > 0 && (
        <button
          type="button"
          disabled={selection.isPending}
          onClick={() => selection.mutate(null)}
          className="mt-3 min-h-[44px] text-sm text-pearl-300 underline disabled:opacity-50"
        >{t`Use automatic cover`}</button>
      )}
      {selection.isError && (
        <p
          role="alert"
          className="mt-2 text-sm text-pearl-400"
        >{t`The cover could not be changed. Your previous selection is unchanged.`}</p>
      )}
      <div className="mt-5 border-t border-noir-700 pt-4">
        <h4 className="text-sm font-medium text-pearl-200">{t`Use your own cover`}</h4>
        <div className="mt-3 flex flex-wrap items-center gap-3">
          <label className="inline-flex min-h-[44px] cursor-pointer items-center rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800">
            {t`Choose image`}
            <input
              type="file"
              className="sr-only"
              aria-label={t`Choose cover image file`}
              accept="image/jpeg,image/png,image/gif"
              disabled={upload.isPending}
              onChange={(event) => {
                const file = event.currentTarget.files?.[0];
                if (file) void uploadFile(file, file.name).catch(() => undefined);
                event.currentTarget.value = '';
              }}
            />
          </label>
          {/* Browsers read the clipboard only over HTTPS or on this machine. */}
          {typeof navigator.clipboard?.read === 'function' && (
            <button
              type="button"
              disabled={upload.isPending}
              onClick={() => {
                void (async () => {
                  const items = await navigator.clipboard.read();
                  const item = items.find((candidate) =>
                    candidate.types.some((type) => type.startsWith('image/'))
                  );
                  const type = item?.types.find((candidate) => candidate.startsWith('image/'));
                  if (!item || !type) throw new Error('clipboard_image_missing');
                  const blob = await item.getType(type);
                  const extension = type === 'image/jpeg' ? 'jpg' : type.split('/')[1] || 'png';
                  await uploadFile(blob, `clipboard.${extension}`);
                })().catch(() => undefined);
              }}
              className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 disabled:cursor-not-allowed disabled:opacity-50"
            >{t`Paste image`}</button>
          )}
        </div>
        <div className="mt-3 flex flex-col gap-2 sm:flex-row">
          <input
            type="url"
            aria-label={t`Cover image URL`}
            value={remoteUrl}
            onChange={(event) => setRemoteUrl(event.target.value)}
            placeholder="https://…"
            className="min-h-[44px] min-w-0 flex-1 rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
          />
          <button
            type="button"
            disabled={upload.isPending || !remoteUrl.trim()}
            onClick={() => upload.mutate({ url: remoteUrl.trim() })}
            className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 disabled:cursor-not-allowed disabled:opacity-50"
          >{t`Use image URL`}</button>
        </div>
        {upload.isPending && (
          <p role="status" className="mt-2 text-sm text-pearl-400">{t`Storing artwork…`}</p>
        )}
        {upload.isSuccess && (
          <p
            role="status"
            className="mt-2 text-sm text-pearl-300"
          >{t`Artwork queued. The selected cover will appear when processing finishes.`}</p>
        )}
        {upload.isError && (
          <p
            role="alert"
            className="mt-2 text-sm text-crimson-300"
          >{t`The artwork could not be uploaded. Use a JPEG, PNG, or GIF under 12 MB.`}</p>
        )}
      </div>
    </section>
  );
}

const blobToBase64 = (blob: Blob): Promise<string> =>
  new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onerror = () => reject(reader.error ?? new Error('file_read_failed'));
    reader.onload = () => {
      const value = String(reader.result ?? '');
      const comma = value.indexOf(',');
      if (comma < 0) reject(new Error('file_read_failed'));
      else resolve(value.slice(comma + 1));
    };
    reader.readAsDataURL(blob);
  });
