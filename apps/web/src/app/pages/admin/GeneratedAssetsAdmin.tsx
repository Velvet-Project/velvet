import React, { useEffect, useMemo, useState } from 'react';
import { t } from '@lingui/core/macro';
import { useQuery } from '@tanstack/react-query';
import { ArrowPathIcon, PhotoIcon } from '@heroicons/react/24/outline';

import { getFormattingLocale } from '../../../i18n/formattingLocale';
import type {
  GeneratedAsset,
  GeneratedAssetStatus,
  SeekAssetType,
} from '../../../platform/velvet/generatedAssetsSdk';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  generatedAssetQuery,
  generatedAssetsQuery,
  makeIdempotencyKey,
  mediaCapabilitiesQuery,
  regenerateGeneratedAssetMutation,
  startGeneratedAssetMutation,
  type GeneratedAssetRequest,
} from '../../../platform/admin/generatedAssetsQueries';
import ArtworkLifecycleAdmin from './ArtworkLifecycleAdmin';
import LibraryFingerprintsAdmin from './LibraryFingerprintsAdmin';
import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';

const ACTIVE = new Set<GeneratedAssetStatus>(['pending', 'running']);
const STATUS_LABELS: Record<GeneratedAssetStatus, string> = {
  pending: 'Pending',
  running: 'Running',
  ready: 'Ready',
  failed: 'Failed',
  stale: 'Stale',
};
// A seek video is requested through its own route (POST .../seek-video), not this form.
type RequestedAssetType = 'thumbnail' | Exclude<SeekAssetType, 'seek_video'>;
type DisplayAssetType = RequestedAssetType | 'clip' | 'seek_video';

const assetTypeLabel = (type: DisplayAssetType): string => {
  switch (type) {
    case 'thumbnail':
      return t`Thumbnail`;
    case 'preview':
      return t`Preview video`;
    case 'clip':
      return t`Clip`;
    case 'sprite':
      return t`Seek sprite`;
    case 'vtt':
      return t`WebVTT manifest`;
    case 'perceptual_fingerprint':
      return t`Perceptual fingerprint`;
    case 'heatmap':
      return t`Seek heatmap`;
    case 'seek_video':
      return t`Seek video`;
  }
};

const formatTime = (value: string | null): string =>
  value
    ? new Intl.DateTimeFormat(getFormattingLocale(), { dateStyle: 'medium', timeStyle: 'short' }).format(
        new Date(value)
      )
    : '—';

const GeneratedAssetsAdmin: React.FC = () => {
  const [libraryId, setLibraryId] = useState('');
  const [status, setStatus] = useState<GeneratedAssetStatus | ''>('');
  const [blobId, setBlobId] = useState('');
  const [requestedType, setRequestedType] = useState<RequestedAssetType>('thumbnail');
  const [renditionId, setRenditionId] = useState('');
  const [spriteAssetId, setSpriteAssetId] = useState('');
  const [width, setWidth] = useState(640);
  const [height, setHeight] = useState(360);
  const [timestampMs, setTimestampMs] = useState(0);
  const [durationMs, setDurationMs] = useState(5_000);
  const [intervalMs, setIntervalMs] = useState(10_000);
  const [columns, setColumns] = useState(5);
  const [rows, setRows] = useState(5);
  const [selectedAsset, setSelectedAsset] = useState<GeneratedAsset | null>(null);

  const libraries = useQuery(librariesQueryOptions());
  useEffect(() => {
    if (!libraryId && libraries.data?.[0]) setLibraryId(libraries.data[0].id);
  }, [libraries.data, libraryId]);

  const assets = useQuery(generatedAssetsQuery(libraryId, status));
  const capabilities = useQuery(mediaCapabilitiesQuery());

  const generationRequest = (): GeneratedAssetRequest => {
    const common = { blobId: blobId.trim(), idempotencyKey: makeIdempotencyKey() };
    if (requestedType === 'thumbnail') {
      return { kind: 'thumbnail', body: { ...common, width, height, timestampMs } };
    }
    const rendition = { ...common, renditionId: renditionId.trim() };
    switch (requestedType) {
      case 'preview':
        return {
          kind: 'seek',
          body: {
            ...rendition,
            type: 'preview',
            width,
            height,
            startMs: timestampMs,
            durationMs,
          },
        };
      case 'sprite':
        return {
          kind: 'seek',
          body: {
            ...rendition,
            type: 'sprite',
            width,
            height,
            intervalMs,
            columns,
            rows,
          },
        };
      case 'vtt':
        return {
          kind: 'seek',
          body: {
            ...rendition,
            type: 'vtt',
            spriteAssetId: spriteAssetId.trim(),
          },
        };
      case 'perceptual_fingerprint':
        return {
          kind: 'seek',
          body: {
            ...rendition,
            type: 'perceptual_fingerprint',
            intervalMs,
          },
        };
      case 'heatmap':
        return { kind: 'seek', body: { ...rendition, type: 'heatmap' } };
    }
  };
  const generate = useAdminMutation(startGeneratedAssetMutation, {
    onSuccess: () => setBlobId(''),
  });
  const regenerate = useAdminMutation(regenerateGeneratedAssetMutation);

  const detail = useQuery(generatedAssetQuery(selectedAsset));

  const error =
    libraries.error || assets.error || capabilities.error || generate.error || regenerate.error;
  const hasGeometry = width >= 16 && width <= 1920 && height >= 16 && height <= 1080;
  const hasSeekIdentity = Boolean(renditionId.trim());
  const canGenerate =
    Boolean(libraryId && blobId.trim()) &&
    (requestedType === 'thumbnail'
      ? width >= 1 && width <= 4096 && height >= 1 && height <= 4096 && timestampMs >= 0
      : hasSeekIdentity &&
        (requestedType === 'preview'
          ? hasGeometry && timestampMs >= 0 && durationMs >= 1_000 && durationMs <= 30_000
          : requestedType === 'sprite'
            ? hasGeometry && intervalMs >= 1_000 && columns >= 1 && rows >= 1
            : requestedType === 'vtt'
              ? Boolean(spriteAssetId.trim())
              : requestedType === 'perceptual_fingerprint'
                ? intervalMs >= 1_000
                : true));
  const counts = useMemo(() => {
    const result = { pending: 0, running: 0, ready: 0, failed: 0, stale: 0 };
    assets.data?.items.forEach((asset) => {
      result[asset.status] += 1;
    });
    return result;
  }, [assets.data]);

  return (
    <section id="generated-assets" className="mt-10 border-t border-noir-700 pt-8">
      <div>
        <h2 className="text-lg font-semibold text-pearl-50">{t`Generated assets`}</h2>
        <p className="mt-1 max-w-3xl text-sm text-pearl-500">
          {t`Generate and retry path-free browse, preview, and seek assets. Source bytes, rendition timeline, recipe parameters, and generator version form an immutable identity.`}
        </p>
      </div>

      <div className="mt-5 grid gap-3 md:grid-cols-2">
        <label className="text-xs font-medium text-pearl-400">
          Library
          <select
            value={libraryId}
            onChange={(event) => setLibraryId(event.target.value)}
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
          Status
          <select
            value={status}
            onChange={(event) => setStatus(event.target.value as GeneratedAssetStatus | '')}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
          >
            <option value="">All statuses</option>
            {(Object.keys(STATUS_LABELS) as GeneratedAssetStatus[]).map((value) => (
              <option key={value} value={value}>
                {STATUS_LABELS[value]}
              </option>
            ))}
          </select>
        </label>
      </div>

      <div className="mt-5 overflow-x-auto rounded-lg border border-noir-700 bg-noir-900">
        <div className="border-b border-noir-700 px-4 py-3">
          <h3 className="text-sm font-semibold text-pearl-100">Media executor capabilities</h3>
          <p className="mt-1 text-xs text-pearl-500">
            Hardware is used only after the packaged, visible, usable, healthy, and policy-eligible
            checks pass. Software remains the fallback.
          </p>
        </div>
        {capabilities.isPending ? (
          <p role="status" className="p-4 text-sm text-pearl-500">
            Inspecting media capabilities…
          </p>
        ) : (
          <table className="min-w-full divide-y divide-noir-700 text-start text-xs">
            <thead className="uppercase tracking-wide text-pearl-500">
              <tr>
                <th className="px-4 py-3 font-medium">Executor</th>
                <th className="px-4 py-3 font-medium">Device / tuple</th>
                <th className="px-4 py-3 font-medium">Packaged</th>
                <th className="px-4 py-3 font-medium">Visible</th>
                <th className="px-4 py-3 font-medium">Usable</th>
                <th className="px-4 py-3 font-medium">Healthy</th>
                <th className="px-4 py-3 font-medium">Eligible</th>
                <th className="px-4 py-3 font-medium">Reason</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-noir-800">
              {capabilities.data?.items.map((capability) => (
                <tr key={capability.key}>
                  <td className="px-4 py-3 font-medium text-pearl-200">{capability.backend}</td>
                  <td className="px-4 py-3 text-pearl-500">
                    <span>{capability.deviceId}</span>
                    {capability.tupleDigest && (
                      <span className="ms-2 font-mono" title={capability.tupleDigest}>
                        {capability.tupleDigest.slice(0, 8)}…
                      </span>
                    )}
                  </td>
                  {(['packaged', 'visible', 'usable', 'healthy', 'eligible'] as const).map(
                    (stage) => (
                      <td key={stage} className="px-4 py-3 text-pearl-400">
                        {capability[stage] ? 'Yes' : 'No'}
                      </td>
                    )
                  )}
                  <td className="px-4 py-3 text-pearl-500">
                    {capability.reasonCodes.join(', ') || '—'}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      {libraryId ? <LibraryFingerprintsAdmin libraryId={libraryId} /> : null}

      <ArtworkLifecycleAdmin libraryId={libraryId} />

      <form
        className="mt-5 rounded-lg border border-noir-700 bg-noir-900 p-4"
        onSubmit={(event) => {
          event.preventDefault();
          if (canGenerate) generate.mutate({ libraryId, request: generationRequest() });
        }}
      >
        <h3 className="text-sm font-semibold text-pearl-100">{t`Request generated asset`}</h3>
        <div className="mt-3 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
          <label className="text-xs font-medium text-pearl-400">
            {t`Asset type`}
            <select
              value={requestedType}
              onChange={(event) => setRequestedType(event.target.value as RequestedAssetType)}
              className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
            >
              {(
                [
                  'thumbnail',
                  'preview',
                  'sprite',
                  'vtt',
                  'perceptual_fingerprint',
                  'heatmap',
                ] as RequestedAssetType[]
              ).map((value) => (
                <option key={value} value={value}>
                  {assetTypeLabel(value)}
                </option>
              ))}
            </select>
          </label>
          <label className="text-xs font-medium text-pearl-400 sm:col-span-2 lg:col-span-1">
            {t`Source blob ID`}
            <input
              value={blobId}
              onChange={(event) => setBlobId(event.target.value)}
              placeholder={t`UUID from file inventory`}
              className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100 placeholder:text-pearl-500"
            />
          </label>
          {requestedType !== 'thumbnail' && (
            <label className="text-xs font-medium text-pearl-400 sm:col-span-2 lg:col-span-1">
              {t`Rendition ID`}
              <input
                value={renditionId}
                onChange={(event) => setRenditionId(event.target.value)}
                placeholder={t`UUID from canonical scene detail`}
                className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100 placeholder:text-pearl-500"
              />
            </label>
          )}
          {requestedType === 'vtt' && (
            <label className="text-xs font-medium text-pearl-400 sm:col-span-2 lg:col-span-1">
              {t`Ready sprite asset ID`}
              <input
                value={spriteAssetId}
                onChange={(event) => setSpriteAssetId(event.target.value)}
                placeholder={t`UUID from this asset list`}
                className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100 placeholder:text-pearl-500"
              />
            </label>
          )}
          {(requestedType === 'thumbnail' ||
            requestedType === 'preview' ||
            requestedType === 'sprite') &&
            [
              { label: t`Width`, value: width, setter: setWidth, max: 1920 },
              { label: t`Height`, value: height, setter: setHeight, max: 1080 },
            ].map(({ label, value, setter, max }) => (
              <label key={label} className="text-xs font-medium text-pearl-400">
                {label}
                <input
                  type="number"
                  min={requestedType === 'thumbnail' ? 1 : 16}
                  max={requestedType === 'thumbnail' ? 4096 : max}
                  value={value}
                  onChange={(event) => setter(Number(event.target.value))}
                  className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
                />
              </label>
            ))}
          {(requestedType === 'thumbnail' || requestedType === 'preview') && (
            <label className="text-xs font-medium text-pearl-400">
              {requestedType === 'thumbnail' ? t`Timestamp (ms)` : t`Start (ms)`}
              <input
                type="number"
                min={0}
                value={timestampMs}
                onChange={(event) => setTimestampMs(Number(event.target.value))}
                className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
              />
            </label>
          )}
          {requestedType === 'preview' && (
            <label className="text-xs font-medium text-pearl-400">
              {t`Duration (ms)`}
              <input
                type="number"
                min={1000}
                max={30000}
                value={durationMs}
                onChange={(event) => setDurationMs(Number(event.target.value))}
                className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
              />
            </label>
          )}
          {(requestedType === 'sprite' || requestedType === 'perceptual_fingerprint') && (
            <label className="text-xs font-medium text-pearl-400">
              {t`Sample interval (ms)`}
              <input
                type="number"
                min={1000}
                max={requestedType === 'sprite' ? 86400000 : 120000}
                value={intervalMs}
                onChange={(event) => setIntervalMs(Number(event.target.value))}
                className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
              />
            </label>
          )}
          {requestedType === 'sprite' &&
            [
              { label: t`Columns`, value: columns, setter: setColumns },
              { label: t`Rows`, value: rows, setter: setRows },
            ].map(({ label, value, setter }) => (
              <label key={label} className="text-xs font-medium text-pearl-400">
                {label}
                <input
                  type="number"
                  min={1}
                  max={20}
                  value={value}
                  onChange={(event) => setter(Number(event.target.value))}
                  className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
                />
              </label>
            ))}
        </div>
        <button
          type="submit"
          disabled={!canGenerate || generate.isPending}
          className="mt-4 inline-flex min-h-[44px] items-center gap-2 rounded-md bg-crimson-700 px-4 text-sm font-medium text-white hover:bg-crimson-600 disabled:opacity-50"
        >
          <PhotoIcon className="h-4 w-4" />
          {generate.isPending ? t`Queueing…` : t`Generate ${assetTypeLabel(requestedType)}`}
        </button>
      </form>

      <p className="mt-4 text-xs text-pearl-500">
        {t`${counts.pending} pending · ${counts.running} running · ${counts.ready} ready · ${counts.failed} failed · ${counts.stale} stale`}
      </p>
      {error && (
        <p
          role="alert"
          className="mt-4 rounded-md border border-crimson-800 bg-crimson-950/30 px-3 py-2 text-sm text-crimson-200"
        >
          {t`Generated asset data could not be loaded or the request could not be completed. Retry the operation or inspect the server logs.`}
        </p>
      )}

      <div className="mt-4 overflow-x-auto rounded-lg border border-noir-700 bg-noir-900">
        {assets.isPending ? (
          <p role="status" className="p-4 text-sm text-pearl-500">
            {t`Loading generated assets…`}
          </p>
        ) : assets.data?.items.length ? (
          <table className="min-w-full divide-y divide-noir-700 text-start text-sm">
            <thead className="text-xs uppercase tracking-wide text-pearl-500">
              <tr>
                <th className="px-4 py-3 font-medium">{t`Asset`}</th>
                <th className="px-4 py-3 font-medium">{t`Status`}</th>
                <th className="px-4 py-3 font-medium">{t`Attempts`}</th>
                <th className="px-4 py-3 font-medium">{t`Updated`}</th>
                <th className="px-4 py-3 text-end font-medium">{t`Action`}</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-noir-800">
              {assets.data.items.map((asset) => (
                <tr key={asset.id}>
                  <td className="px-4 py-3">
                    <p className="font-medium text-pearl-100">
                      {assetTypeLabel(asset.type as DisplayAssetType)}
                    </p>
                    <p className="mt-1 font-mono text-xs text-pearl-500">
                      {asset.identityDigest.slice(0, 12)}…
                    </p>
                  </td>
                  <td className="px-4 py-3 text-pearl-300">
                    <span aria-live="polite">{STATUS_LABELS[asset.status]}</span>
                  </td>
                  <td className="px-4 py-3 text-pearl-400">{asset.attemptCount}</td>
                  <td className="px-4 py-3 text-pearl-400">{formatTime(asset.updatedAt)}</td>
                  <td className="px-4 py-3 text-end">
                    <div className="flex justify-end gap-2">
                      <button
                        type="button"
                        onClick={() => setSelectedAsset(asset)}
                        className="min-h-[44px] rounded-md border border-noir-600 px-3 text-xs text-pearl-200 hover:bg-noir-800"
                      >
                        {t`Details`}
                      </button>
                      <button
                        type="button"
                        disabled={ACTIVE.has(asset.status) || regenerate.isPending}
                        // A seek video regenerates in its background lane: Core queues it
                        // behind background admission, so it waits while processing is paused.
                        title={
                          asset.type === 'seek_video'
                            ? t`Queues the seek video in its background lane; it starts when background processing allows.`
                            : undefined
                        }
                        onClick={() => regenerate.mutate(asset)}
                        className="inline-flex min-h-[44px] items-center gap-2 rounded-md border border-noir-600 px-3 text-xs text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
                      >
                        <ArrowPathIcon className="h-4 w-4" /> {t`Regenerate`}
                      </button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        ) : (
          <p className="p-4 text-sm text-pearl-500">{t`No generated assets match this view.`}</p>
        )}
      </div>

      {selectedAsset && (
        <section
          aria-labelledby="generated-asset-detail-title"
          className="mt-4 rounded-lg border border-noir-700 bg-noir-900 p-4"
        >
          <div className="flex items-start justify-between gap-4">
            <div>
              <h3
                id="generated-asset-detail-title"
                className="text-sm font-semibold text-pearl-100"
              >
                {t`${assetTypeLabel(selectedAsset.type as DisplayAssetType)} attempt history`}
              </h3>
              <p className="mt-1 font-mono text-xs text-pearl-500">
                {selectedAsset.identityDigest}
              </p>
            </div>
            <button
              type="button"
              onClick={() => setSelectedAsset(null)}
              className="min-h-[44px] rounded-md border border-noir-600 px-3 text-xs text-pearl-200 hover:bg-noir-800"
            >
              {t`Close`}
            </button>
          </div>
          {detail.isPending ? (
            <p role="status" className="mt-4 text-sm text-pearl-500">
              {t`Loading attempt history…`}
            </p>
          ) : detail.isError ? (
            <div className="mt-4">
              <p role="alert" className="text-sm text-crimson-200">
                {t`Attempt history could not be loaded. Retry or inspect the server logs.`}
              </p>
              <button
                type="button"
                onClick={() => void detail.refetch()}
                className="mt-2 min-h-[44px] rounded-md border border-noir-600 px-3 text-xs text-pearl-200 hover:bg-noir-800"
              >
                {t`Retry details`}
              </button>
            </div>
          ) : detail.data ? (
            <div className="mt-4 space-y-3">
              {detail.data.error.code && (
                <p className="rounded-md border border-crimson-800 bg-crimson-950/30 px-3 py-2 text-sm text-crimson-200">
                  <span className="font-medium">{detail.data.error.code}</span>:{' '}
                  {detail.data.error.message}
                </p>
              )}
              {detail.data.attempts.length ? (
                <ul className="divide-y divide-noir-800 rounded-md border border-noir-700">
                  {detail.data.attempts.map((attempt) => (
                    <li
                      key={attempt.id}
                      className="grid gap-1 px-3 py-3 text-xs text-pearl-400 sm:grid-cols-5"
                    >
                      <span>{t`Attempt ${attempt.attempt}`}</span>
                      <span>{attempt.executor}</span>
                      <span className="font-mono" title={attempt.capabilityKey}>
                        {attempt.capabilityKey.slice(0, 18)}…
                      </span>
                      <span>{attempt.status}</span>
                      <span>{attempt.error.message || formatTime(attempt.completedAt)}</span>
                    </li>
                  ))}
                </ul>
              ) : (
                <p className="text-sm text-pearl-500">{t`No execution attempts were recorded.`}</p>
              )}
            </div>
          ) : null}
        </section>
      )}
    </section>
  );
};

export default GeneratedAssetsAdmin;
