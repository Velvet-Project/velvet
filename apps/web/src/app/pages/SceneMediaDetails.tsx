import React, { useMemo, useState } from 'react';
import { plural, t } from '@lingui/core/macro';
import { useMutation, useQuery } from '@tanstack/react-query';
import { CheckCircleIcon, ExclamationTriangleIcon } from '@heroicons/react/24/outline';

import { getFormattingLocale } from '../../i18n/formattingLocale';
import { useAppLocale } from '../../i18n/LinguiAppProvider';
import { queryKeys } from '../../platform/query/keys';
import {
  listSceneFileLocations,
  type CanonicalScene,
} from '../../platform/velvet/canonicalScenesSdk';
import {
  deleteRenditionTimedAction,
  setRenditionTimedAction,
  type RenditionTimedAction,
  type TimedActionAxis,
  type TimedActionCandidate,
} from '../../platform/velvet/timedActionsSdk';
import { presentationLabel } from './sceneSpecs';

// The scene editor's file, seek asset and interactive action details. Only the editor shows
// them, so they load with it rather than with the scene page.

const formatFileSize = (bytes: number): string => {
  if (!Number.isFinite(bytes) || bytes < 0) return '';
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let value = bytes / 1024;
  let unitIndex = 0;
  while (value >= 1024 && unitIndex < units.length - 1) {
    value /= 1024;
    unitIndex += 1;
  }
  const digits = value >= 10 ? 1 : 2;
  return `${value.toFixed(digits)} ${units[unitIndex]}`;
};

const containerLabel = (value: string): string => {
  const formats = value
    .toLowerCase()
    .split(',')
    .map((format) => format.trim());
  if (formats.includes('mp4') && formats.includes('mov')) return 'MP4 / QuickTime';
  if (formats.includes('matroska') && formats.includes('webm')) return 'Matroska / WebM';
  return value ? formats.map((format) => format.toUpperCase()).join(' / ') : t`Container unknown`;
};

const frameRateLabel = (value?: string): string => {
  const parts = (value ?? '').split('/');
  const denominator = parts.length === 2 ? Number(parts[1]) : 1;
  const rate = Number(parts[0]) / denominator;
  return parts.length <= 2 && denominator > 0 && Number.isFinite(rate) && rate > 0
    ? `${Number(rate.toFixed(2))} fps`
    : t`Frame rate unknown`;
};

const seekAssetLabel = (type: string): string => {
  switch (type) {
    case 'preview':
      return t`Preview video`;
    case 'sprite':
      return t`Seek sprite`;
    case 'vtt':
      return t`WebVTT manifest`;
    case 'perceptual_fingerprint':
      return t`Perceptual fingerprint`;
    case 'heatmap':
      return t`Seek heatmap`;
    default:
      return t`Seek asset`;
  }
};

const seekAssetStatusLabel = (status: string): string => {
  switch (status) {
    case 'missing':
      return t`Missing`;
    case 'pending':
      return t`Pending`;
    case 'running':
      return t`Running`;
    case 'ready':
      return t`Ready`;
    case 'failed':
      return t`Failed`;
    case 'stale':
      return t`Stale`;
    default:
      return t`Unavailable`;
  }
};

const timedActionAxisLabel = (axis: string): string => {
  switch (axis) {
    case 'stroke':
      return t`Stroke`;
    case 'vibrate':
      return t`Vibration`;
    case 'suction':
      return t`Suction`;
    case 'lubricate':
      return t`Lubrication`;
    case 'surge':
      return t`Surge`;
    case 'sway':
      return t`Sway`;
    case 'twist':
      return t`Twist`;
    case 'roll':
      return t`Roll`;
    case 'pitch':
      return t`Pitch`;
    case 'valve':
      return t`Valve`;
    default:
      return t`Interactive axis`;
  }
};

const timedActionAxes: TimedActionAxis[] = [
  'stroke',
  'surge',
  'sway',
  'twist',
  'roll',
  'pitch',
  'vibrate',
  'valve',
  'suction',
  'lubricate',
];

interface RenditionTimedActionsProps {
  libraryId: string;
  renditionId: string;
  tracks: RenditionTimedAction[];
  isAdmin: boolean;
  onChanged: () => Promise<void>;
  candidates: TimedActionCandidate[];
}

const RenditionTimedActions: React.FC<RenditionTimedActionsProps> = ({
  libraryId,
  renditionId,
  tracks,
  isAdmin,
  onChanged,
  candidates,
}) => {
  const { locale } = useAppLocale();
  const summaryNumber = useMemo(
    () => new Intl.NumberFormat(getFormattingLocale(locale), { maximumFractionDigits: 1 }),
    [locale]
  );
  const [offsets, setOffsets] = useState<Record<string, string>>({});
  const [axisOverrides, setAxisOverrides] = useState<Record<string, TimedActionAxis>>({});
  const [candidateId, setCandidateId] = useState('');
  const [candidateAxis, setCandidateAxis] = useState<TimedActionAxis>('stroke');
  const mutation = useMutation({
    mutationFn: async ({
      track,
      remove,
      previousAxis,
    }: {
      track: RenditionTimedAction;
      remove?: boolean;
      previousAxis?: TimedActionAxis;
    }) => {
      if (remove) return deleteRenditionTimedAction(libraryId, renditionId, track.axis);
      const parsedOffset = Number(offsets[previousAxis ?? track.axis] ?? track.bindingOffsetMs);
      if (!Number.isSafeInteger(parsedOffset)) throw new Error(t`Offset must be a whole number.`);
      await setRenditionTimedAction(libraryId, renditionId, {
        assetId: track.assetId,
        axis: track.axis,
        previousAxis,
        bindingOffsetMs: parsedOffset,
        enabled: remove === undefined ? track.enabled : !track.enabled,
      });
    },
    onSuccess: onChanged,
  });

  if (tracks.length === 0 && (!isAdmin || candidates.length === 0)) return null;
  return (
    <div className="mt-3 border-t border-noir-800 pt-3">
      <p className="text-xs font-medium text-pearl-300">{t`Interactive actions`}</p>
      <ul className="mt-2 space-y-2 text-xs text-pearl-500">
        {tracks.map((track) => (
          <li key={track.axis} className="flex flex-wrap items-center gap-2">
            <span className="min-w-20 text-pearl-300">{timedActionAxisLabel(track.axis)}</span>
            <span>
              {plural(track.actionCount, { one: '# action', other: '# actions' })} ·{' '}
              {track.enabled ? t`Enabled` : t`Disabled`}
            </span>
            {track.summary?.version &&
              track.summary.heatmap.length > 0 &&
              (() => {
                const motionSummary = t`Motion summary: average ${summaryNumber.format(track.summary.averageSpeed)} position units per second, peak ${summaryNumber.format(track.summary.peakSpeed)} position units per second, active ${summaryNumber.format(track.summary.activeDurationMs / 1000)} seconds`;
                return (
                  <span
                    className="flex h-2 w-20 overflow-hidden rounded-sm bg-noir-800"
                    title={motionSummary}
                    aria-label={motionSummary}
                    role="img"
                  >
                    {track.summary.heatmap.map((intensity, index) => (
                      <span
                        key={index}
                        aria-hidden="true"
                        className="h-full flex-1 bg-pearl-400"
                        style={{ opacity: 0.12 + intensity * 0.0088 }}
                      />
                    ))}
                  </span>
                );
              })()}
            {isAdmin && (
              <>
                <label className="sr-only" htmlFor={`timed-offset-${renditionId}-${track.axis}`}>
                  {t`Binding offset in milliseconds`}
                </label>
                <input
                  id={`timed-offset-${renditionId}-${track.axis}`}
                  type="number"
                  min={-86400000}
                  max={86400000}
                  value={offsets[track.axis] ?? String(track.bindingOffsetMs)}
                  onChange={(event) =>
                    setOffsets((current) => ({ ...current, [track.axis]: event.target.value }))
                  }
                  className="h-9 w-28 rounded border border-noir-600 bg-noir-950 px-2 text-pearl-100"
                />
                <label className="sr-only" htmlFor={`timed-axis-${renditionId}-${track.axis}`}>
                  {t`Correct interactive axis`}
                </label>
                <select
                  id={`timed-axis-${renditionId}-${track.axis}`}
                  value={axisOverrides[track.axis] ?? track.axis}
                  onChange={(event) =>
                    setAxisOverrides((current) => ({
                      ...current,
                      [track.axis]: event.target.value as TimedActionAxis,
                    }))
                  }
                  className="h-9 rounded border border-noir-600 bg-noir-950 px-2 text-pearl-100"
                >
                  {timedActionAxes.map((axis) => (
                    <option key={axis} value={axis}>
                      {timedActionAxisLabel(axis)}
                    </option>
                  ))}
                </select>
                <button
                  type="button"
                  disabled={mutation.isPending}
                  onClick={() => {
                    const axis = axisOverrides[track.axis] ?? track.axis;
                    mutation.mutate({
                      track: { ...track, axis },
                      previousAxis: axis === track.axis ? undefined : track.axis,
                    });
                  }}
                  className="min-h-9 rounded border border-noir-600 px-3 text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
                >
                  {t`Save binding`}
                </button>
                <button
                  type="button"
                  disabled={mutation.isPending}
                  onClick={() => mutation.mutate({ track, remove: false })}
                  className="min-h-9 rounded border border-noir-600 px-3 text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
                >
                  {track.enabled ? t`Disable` : t`Enable`}
                </button>
                <button
                  type="button"
                  disabled={mutation.isPending}
                  onClick={() => mutation.mutate({ track, remove: true })}
                  className="min-h-9 rounded border border-noir-700 px-3 text-pearl-400 hover:text-pearl-100 disabled:opacity-50"
                >
                  {t`Unbind`}
                </button>
              </>
            )}
          </li>
        ))}
      </ul>
      {isAdmin && candidates.length > 0 && (
        <div className="mt-3 flex flex-wrap items-end gap-2 border-t border-noir-800 pt-3">
          <label className="text-xs text-pearl-400" htmlFor={`timed-candidate-${renditionId}`}>
            {t`Unmatched script`}
            <select
              id={`timed-candidate-${renditionId}`}
              value={candidateId}
              onChange={(event) => {
                setCandidateId(event.target.value);
                const candidate = candidates.find((item) => item.assetId === event.target.value);
                if (candidate) setCandidateAxis(candidate.axis);
              }}
              className="mt-1 block min-h-9 max-w-64 rounded border border-noir-600 bg-noir-950 px-2 text-pearl-100"
            >
              <option value="">{t`Select a script`}</option>
              {candidates.map((candidate) => (
                <option key={`${candidate.assetId}-${candidate.axis}`} value={candidate.assetId}>
                  {timedActionAxisLabel(candidate.axis)} · {candidate.diagnosticCode}
                </option>
              ))}
            </select>
          </label>
          <label className="text-xs text-pearl-400" htmlFor={`timed-candidate-axis-${renditionId}`}>
            {t`Axis`}
            <select
              id={`timed-candidate-axis-${renditionId}`}
              value={candidateAxis}
              onChange={(event) => setCandidateAxis(event.target.value as TimedActionAxis)}
              className="mt-1 block min-h-9 rounded border border-noir-600 bg-noir-950 px-2 text-pearl-100"
            >
              {timedActionAxes.map((axis) => (
                <option key={axis} value={axis}>
                  {timedActionAxisLabel(axis)}
                </option>
              ))}
            </select>
          </label>
          <button
            type="button"
            disabled={!candidateId || mutation.isPending}
            onClick={() => {
              const candidate = candidates.find((item) => item.assetId === candidateId);
              if (!candidate) return;
              mutation.mutate({
                track: {
                  assetId: candidate.assetId,
                  axis: candidateAxis,
                  status: 'playable',
                  diagnosticCode: candidate.diagnosticCode,
                  parserVersion: '',
                  detectedVersion: '',
                  actionCount: 0,
                  bindingOffsetMs: 0,
                  enabled: true,
                  confidence: 1,
                  summary: {
                    version: '',
                    heatmap: [],
                    averageSpeed: 0,
                    peakSpeed: 0,
                    activeDurationMs: 0,
                  },
                },
              });
            }}
            className="min-h-9 rounded border border-noir-600 px-3 text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
          >
            {t`Bind to rendition`}
          </button>
        </div>
      )}
      {mutation.isError && (
        <p role="alert" className="mt-2 text-xs text-crimson-300">
          {t`The interactive-action binding could not be updated.`}
        </p>
      )}
    </div>
  );
};

interface SceneMediaDetailsProps {
  scene: CanonicalScene;
  isAdmin: boolean;
  candidates: TimedActionCandidate[];
  onTimedActionsChanged: () => Promise<void>;
}

const SceneMediaDetails: React.FC<SceneMediaDetailsProps> = ({
  scene,
  isAdmin,
  candidates,
  onTimedActionsChanged,
}) => {
  const filesQuery = useQuery({
    queryKey: queryKeys.sceneFiles(scene.id),
    queryFn: ({ signal }) => listSceneFileLocations(scene.id, signal),
    staleTime: 30_000,
  });
  const filesByLocation = new Map(
    filesQuery.data?.map((file) => [`${file.renditionId}:${file.locationId}`, file]) ?? []
  );
  return (
    <div className="space-y-6">
      <header>
        <h2 className="text-base font-medium text-pearl-100">{t`Matched files`}</h2>
        <p className="mt-1 text-sm text-pearl-400">
          {scene.contentType === 'film'
            ? t`Files attached to this film and their editions and renditions.`
            : t`Files attached to this scene and their editions and renditions.`}
        </p>
        {filesQuery.isLoading && (
          <p role="status" className="mt-2 text-sm text-pearl-500">{t`Loading file details…`}</p>
        )}
        {filesQuery.isError && (
          <p
            role="alert"
            className="mt-2 text-sm text-crimson-300"
          >{t`File details could not be loaded.`}</p>
        )}
      </header>
      {scene.editions.map((edition) => (
        <section key={edition.id}>
          <h3 className="text-sm font-medium text-pearl-100">
            <bdi>{edition.name}</bdi>
          </h3>
          <div className="mt-3 overflow-x-auto">
            <table className="w-full border-collapse text-start text-sm">
              <thead>
                <tr className="border-b border-noir-700 text-xs text-pearl-500">
                  <th scope="col" className="py-2 pe-4 font-medium">{t`Format`}</th>
                  <th scope="col" className="py-2 pe-4 font-medium">{t`Info`}</th>
                  <th scope="col" className="py-2 font-medium">{t`Path`}</th>
                </tr>
              </thead>
              <tbody>
                {edition.presentations.flatMap((presentation) => {
                  const label = presentationLabel(presentation.kind, presentation.projection);
                  const isVR = label !== '2D';
                  return presentation.renditions.flatMap((rendition) => {
                    const locations = rendition.availability.length
                      ? rendition.availability
                      : [undefined];
                    return locations.map((location, index) => {
                      const file = location
                        ? filesByLocation.get(`${rendition.id}:${location.locationId}`)
                        : undefined;
                      const size = file ? formatFileSize(file.sizeBytes) : '';
                      return (
                        <tr
                          key={`${rendition.id}:${location?.locationId ?? index}`}
                          className="border-b border-noir-800 align-top"
                        >
                          <th scope="row" className="py-3 pe-4 font-medium text-pearl-100">
                            {label}
                            {location &&
                              (location.available ? (
                                <CheckCircleIcon
                                  className="ms-2 inline h-4 w-4 text-emerald-400"
                                  aria-label={t`Available`}
                                />
                              ) : (
                                <ExclamationTriangleIcon
                                  className="ms-2 inline h-4 w-4 text-amber-400"
                                  aria-label={t`Unavailable`}
                                />
                              ))}
                          </th>
                          <td className="py-3 pe-4 text-xs text-pearl-400">
                            {index === 0 ? (
                              <p className="font-medium text-pearl-200">{rendition.label}</p>
                            ) : null}
                            <p className="mt-1">
                              {rendition.width}×{rendition.height} ·{' '}
                              {rendition.videoCodec.toUpperCase()} ·{' '}
                              <span title={rendition.container}>
                                {containerLabel(rendition.container)}
                              </span>
                              {' · '}
                              {frameRateLabel(rendition.frameRate)}
                              {' · '}
                              {rendition.bitrate > 0
                                ? `${Number((rendition.bitrate / 1000000).toFixed(2))} Mbps`
                                : t`Bitrate unknown`}
                            </p>
                            <p className="mt-1">
                              {presentation.stereoLayout.replaceAll('_', ' ')}
                              {size ? ` · ${size}` : ''}
                            </p>
                            {location ? (
                              <p className="mt-1">
                                {location.source.name} —{' '}
                                {location.available ? t`available` : t`unavailable`}
                              </p>
                            ) : null}
                            {index === 0 && isVR && presentation.flatViewMode !== 'disabled' ? (
                              <p className="mt-1 text-pearl-500">{t`View in a 2D window`}</p>
                            ) : null}
                          </td>
                          <td className="py-3 break-all font-mono text-xs text-pearl-300">
                            {file?.relativePath || location?.source.name || t`No file path`}
                          </td>
                        </tr>
                      );
                    });
                  });
                })}
              </tbody>
            </table>
          </div>
          <div className="mt-4 space-y-4">
            {edition.presentations.flatMap((presentation) =>
              presentation.renditions.map((rendition) => (
                <div key={rendition.id}>
                  <p className="text-xs font-medium text-pearl-300">{t`Seek assets`}</p>
                  <ul className="mt-2 grid grid-cols-2 gap-x-3 gap-y-1 text-xs text-pearl-500">
                    {rendition.seekAssets.map((asset) => (
                      <li key={asset.type}>
                        {asset.status === 'ready' && asset.url ? (
                          <a
                            className="text-pearl-300 underline hover:text-pearl-100"
                            href={asset.url}
                          >
                            {seekAssetLabel(asset.type)}
                          </a>
                        ) : (
                          <span>
                            {seekAssetLabel(asset.type)} — {seekAssetStatusLabel(asset.status)}
                          </span>
                        )}
                      </li>
                    ))}
                  </ul>
                  <RenditionTimedActions
                    libraryId={scene.library.id}
                    renditionId={rendition.id}
                    tracks={rendition.timedActions ?? []}
                    isAdmin={isAdmin}
                    onChanged={onTimedActionsChanged}
                    candidates={candidates}
                  />
                </div>
              ))
            )}
          </div>
        </section>
      ))}
    </div>
  );
};

export default SceneMediaDetails;
