import React, { useMemo, useState } from 'react';
import { t } from '@lingui/core/macro';
import { useMutation, useQuery } from '@tanstack/react-query';

import {
  listSceneMarkers,
  type CanonicalScene,
  type SceneMarker,
} from '../platform/velvet/canonicalScenesSdk';
import {
  generateCatalogArtwork,
  startClipGeneration,
  startSeekAssetGeneration,
  startTranscodedRendition,
} from '../platform/velvet/generatedAssetsSdk';
import { queryKeys } from '../platform/query/keys';
import { randomUUID } from '../utils/randomUUID';

type SceneRendition =
  CanonicalScene['editions'][number]['presentations'][number]['renditions'][number];

const createIdempotencyKey = (): string => randomUUID();
const clampRoundedInteger = (value: number, minimum: number, maximum: number): number =>
  Math.max(minimum, Math.min(maximum, Math.round(value)));

export default function SceneAdvancedGeneration({
  scene,
  rendition,
  disabledReason,
}: {
  scene: CanonicalScene;
  rendition: SceneRendition;
  disabledReason?: string;
}): React.ReactElement {
  const [previewStartSeconds, setPreviewStartSeconds] = useState(0);
  const [previewDurationSeconds, setPreviewDurationSeconds] = useState(10);
  const [previewWidth, setPreviewWidth] = useState(640);
  const [previewHeight, setPreviewHeight] = useState(360);
  const [markerId, setMarkerId] = useState('');
  const [transcodeHeight, setTranscodeHeight] = useState(1080);
  const markers = useQuery({
    queryKey: queryKeys.sceneMarkers(scene.id),
    queryFn: ({ signal }) => listSceneMarkers(scene.id, signal),
    retry: false,
  });
  const selectedMarker = useMemo(
    () => markers.data?.items.find((marker) => marker.id === markerId),
    [markerId, markers.data?.items]
  );
  const preview = useMutation({
    mutationFn: () =>
      startSeekAssetGeneration(scene.library.id, {
        type: 'preview',
        blobId: rendition.blob.id,
        renditionId: rendition.id,
        idempotencyKey: createIdempotencyKey(),
        width: clampRoundedInteger(previewWidth, 16, 1920),
        height: clampRoundedInteger(previewHeight, 16, 1080),
        startMs: clampRoundedInteger(
          previewStartSeconds * 1000,
          0,
          Math.max(0, rendition.durationMs - 1000)
        ),
        durationMs: clampRoundedInteger(previewDurationSeconds * 1000, 1000, 30000),
      }),
  });
  const markerScreenshot = useMutation({
    mutationFn: (marker: SceneMarker) =>
      generateCatalogArtwork(
        {
          libraryId: scene.library.id,
          targetKind: 'marker',
          targetId: marker.id,
          role: 'marker',
        },
        createIdempotencyKey()
      ),
  });
  const markerClip = useMutation({
    mutationFn: (marker: SceneMarker) =>
      startClipGeneration(scene.library.id, {
        blobId: rendition.blob.id,
        idempotencyKey: createIdempotencyKey(),
        width: clampRoundedInteger(previewWidth, 2, 4096),
        height: clampRoundedInteger(previewHeight, 2, 4096),
        startMs: marker.startMs,
        durationMs: clampRoundedInteger(
          (marker.endMs ?? marker.startMs + 10000) - marker.startMs,
          250,
          30000
        ),
      }),
  });
  const transcode = useMutation({
    mutationFn: () =>
      startTranscodedRendition(scene.library.id, rendition.id, {
        idempotencyKey: createIdempotencyKey(),
        capabilities: {
          devicePresentationClass: 'theater_only',
          containers: ['mp4'],
          videoCodecs: ['h264'],
          audioCodecs: ['aac'],
          subtitleFormats: ['webvtt'],
          hdrFormats: [],
          maxWidth: Math.round((transcodeHeight * 16) / 9),
          maxHeight: transcodeHeight,
          maxBitrate: 20_000_000,
          projections: ['flat', 'equirectangular', 'fisheye_180', 'cubemap_360'],
          stereoLayouts: ['mono', 'side_by_side', 'top_bottom'],
          vrViewModes: ['viewport_2d'],
          preferredSourceIds: [],
          allowRemux: false,
          allowTranscode: true,
        },
      }),
  });
  const mutationError =
    preview.isError || markerScreenshot.isError || markerClip.isError || transcode.isError;
  const mutationSuccess =
    preview.isSuccess || markerScreenshot.isSuccess || markerClip.isSuccess || transcode.isSuccess;

  return (
    <details className="border-t border-noir-700 py-4">
      <summary className="min-h-[44px] cursor-pointer py-3 text-sm font-medium text-pearl-200">{t`Advanced generation`}</summary>
      <div className="space-y-6 pt-2">
        <fieldset disabled={Boolean(disabledReason) || preview.isPending} className="space-y-3">
          <legend className="text-sm font-medium text-pearl-200">{t`Custom preview`}</legend>
          <div className="grid gap-3 sm:grid-cols-4">
            <NumberField
              label={t`Start (seconds)`}
              value={previewStartSeconds}
              setValue={setPreviewStartSeconds}
              min={0}
            />
            <NumberField
              label={t`Duration (seconds)`}
              value={previewDurationSeconds}
              setValue={setPreviewDurationSeconds}
              min={1}
              max={30}
            />
            <NumberField
              label={t`Width`}
              value={previewWidth}
              setValue={setPreviewWidth}
              min={16}
              max={1920}
            />
            <NumberField
              label={t`Height`}
              value={previewHeight}
              setValue={setPreviewHeight}
              min={16}
              max={1080}
            />
          </div>
          <button
            type="button"
            onClick={() => preview.mutate()}
            className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
          >{t`Generate custom preview`}</button>
        </fieldset>

        <fieldset
          disabled={Boolean(disabledReason) || markers.isPending}
          className="space-y-3 border-t border-noir-700 pt-4"
        >
          <legend className="text-sm font-medium text-pearl-200">{t`Marker outputs`}</legend>
          <label className="block text-sm text-pearl-400">
            {t`Marker`}
            <select
              value={markerId}
              onChange={(event) => setMarkerId(event.target.value)}
              className="mt-2 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100"
            >
              <option value="">{t`Choose a marker`}</option>
              {markers.data?.items?.map((marker) => (
                <option key={marker.id} value={marker.id}>
                  {marker.title}
                </option>
              ))}
            </select>
          </label>
          <div className="flex flex-wrap gap-3">
            <button
              type="button"
              disabled={!selectedMarker || markerScreenshot.isPending}
              onClick={() => selectedMarker && markerScreenshot.mutate(selectedMarker)}
              className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 disabled:opacity-50"
            >{t`Generate marker screenshot`}</button>
            <button
              type="button"
              disabled={!selectedMarker || markerClip.isPending}
              onClick={() => selectedMarker && markerClip.mutate(selectedMarker)}
              className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 disabled:opacity-50"
            >{t`Generate marker clip`}</button>
          </div>
        </fieldset>

        <fieldset
          disabled={Boolean(disabledReason) || transcode.isPending}
          className="space-y-3 border-t border-noir-700 pt-4"
        >
          <legend className="text-sm font-medium text-pearl-200">{t`Compatibility transcode`}</legend>
          <label className="block text-sm text-pearl-400">
            {t`Maximum resolution`}
            <select
              value={transcodeHeight}
              onChange={(event) => setTranscodeHeight(Number(event.target.value))}
              className="mt-2 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100"
            >
              <option value={720}>720p</option>
              <option value={1080}>1080p</option>
              <option value={2160}>2160p</option>
            </select>
          </label>
          <button
            type="button"
            onClick={() => transcode.mutate()}
            className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 disabled:opacity-50"
          >{t`Queue compatibility transcode`}</button>
        </fieldset>
        {disabledReason && <p className="text-sm text-pearl-500">{disabledReason}</p>}
        {mutationSuccess && (
          <p
            role="status"
            className="text-sm text-pearl-300"
          >{t`Advanced generation job queued.`}</p>
        )}
        {mutationError && (
          <p
            role="alert"
            className="text-sm text-crimson-300"
          >{t`The advanced generation job could not be queued. Check Activity for details.`}</p>
        )}
      </div>
    </details>
  );
}

function NumberField({
  label,
  value,
  setValue,
  min,
  max,
}: {
  label: string;
  value: number;
  setValue: (value: number) => void;
  min: number;
  max?: number;
}): React.ReactElement {
  return (
    <label className="block text-sm text-pearl-400">
      {label}
      <input
        type="number"
        value={value}
        min={min}
        max={max}
        onChange={(event) => setValue(Number(event.target.value))}
        className="mt-2 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100"
      />
    </label>
  );
}
