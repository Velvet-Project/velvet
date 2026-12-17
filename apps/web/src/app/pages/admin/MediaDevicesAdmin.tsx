import React from 'react';
import { t } from '@lingui/core/macro';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import { getFormattingLocale } from '../../../i18n/formattingLocale';
import { mediaDevicesQuery } from '../../../platform/admin/generatedAssetsQueries';
import { queryKeys } from '../../../platform/query/keys';
import {
  reprobeMediaDevices,
  type MediaDevice,
  type MediaDeviceGraph,
} from '../../../platform/velvet/generatedAssetsSdk';
import AdminErrorNotice from './AdminErrorNotice';

const backendLabel = (backend: MediaDevice['backend']): string => {
  switch (backend) {
    case 'nvidia':
      return t`NVIDIA (CUDA / NVENC)`;
    case 'vaapi':
      return t`VAAPI (Intel or AMD on Linux)`;
    case 'qsv':
      return t`Intel Quick Sync`;
    case 'videotoolbox':
      return t`Apple VideoToolbox`;
    case 'amf':
      return t`AMD AMF (D3D11)`;
    case 'v4l2m2m':
      return t`ARM V4L2 M2M`;
    case 'software':
      return t`CPU (software)`;
  }
};

const operationLabel = (operation: MediaDeviceGraph['operation']): string => {
  switch (operation) {
    case 'preview_segments':
      return t`Preview segments`;
    case 'sprite_tile':
      return t`Sprite tiles`;
    case 'cover_frame':
      return t`Cover frames`;
    case 'stereo_eye_crop':
      return t`Stereo eye crops`;
    case 'seek_video':
      return t`Seek video`;
    case 'phash_frame':
      return t`pHash frame grabs`;
    case 'playback_transcode':
      return t`Playback transcode`;
  }
};

const stepLabel = (step: MediaDeviceGraph['decode']): string =>
  step === 'gpu' ? t`GPU` : step === 'cpu' ? t`CPU` : '—';

const probeLabel = (graph: MediaDeviceGraph): string => {
  switch (graph.probe) {
    case 'passed':
      return t`Passed`;
    case 'failed':
      return graph.probeReason ? t`Failed (${graph.probeReason})` : t`Failed`;
    case 'unprobed':
      return t`Not probed yet`;
    case 'not_required':
      return t`Not required`;
  }
};

// The hardware encoder mode a graph's probe proved, and why each mode tried before it
// was refused. An unknown code shows as itself.
const encodeModeLabel = (mode: string): string => {
  switch (mode) {
    case 'default':
      return t`default mode`;
    case 'low_power_on':
      return t`low-power mode`;
    case 'low_power_off':
      return t`full-power mode`;
    default:
      return mode;
  }
};

const encodeModeFailureLabel = (reason: string): string => {
  switch (reason) {
    case 'encoder_open_failed':
      return t`the encoder would not open`;
    case 'probe_timeout':
      return t`the probe timed out`;
    case 'probe_failed':
      return t`the probe failed`;
    case 'probe_validation_failed':
      return t`the output failed validation`;
    case 'stalled':
      return t`the encoder stalled`;
    default:
      return reason;
  }
};

const encodeModeLine = (encodeMode: string): string => {
  const mode = encodeModeLabel(encodeMode);
  return t`Runs in ${mode}`;
};

const encodeModeFailureLine = (failure: { mode: string; reason: string }): string => {
  const mode = encodeModeLabel(failure.mode);
  const reason = encodeModeFailureLabel(failure.reason);
  return t`${mode} (${reason})`;
};

const backgroundReasonLabel = (reason: string): string => {
  switch (reason) {
    case 'measured':
      return t`measured`;
    case 'hardware_faster':
      return t`GPU faster`;
    case 'software_faster':
      return t`CPU faster`;
    case 'tie':
      return t`tie (GPU not 10% faster)`;
    case 'hardware_failed':
      return t`GPU failed on this source`;
    case 'no_measurement':
      return t`no measurement yet (CPU)`;
    case 'measurement_failed':
      return t`measurement failed (CPU)`;
    case 'hardware_stalled':
      return t`GPU stalled on this source`;
    case 'fingerprint_cpu_only':
      return t`fingerprints always decode on the CPU`;
    case 'pinned_elsewhere':
      return t`pinned to another device`;
    case 'software_pinned':
      return t`pinned to software`;
    case 'probe_failed':
      return t`probe failed`;
    case 'software':
      return t`software`;
    case 'playback_prefers_strongest_encoder':
      return t`playback uses the strongest healthy encoder`;
    case 'thumbnail_planner_times_each_source':
      return t`the thumbnail planner times each source`;
    default:
      return reason;
  }
};

const backgroundPathLabel = (path: MediaDeviceGraph['background']['path']): string => {
  switch (path) {
    case 'gpu':
      return t`GPU`;
    case 'cpu':
      return t`CPU`;
    case 'by_source':
      return t`By source`;
    case 'not_background':
      return t`Not background`;
  }
};

const formatTime = (value: string): string =>
  new Intl.DateTimeFormat(getFormattingLocale(), {
    dateStyle: 'medium',
    timeStyle: 'short',
  }).format(new Date(value));

/** The kind of source a decode limit covers, as an operator reads it. */
const decodeClassLabel = (decodeClass: string): string => {
  switch (decodeClass) {
    case 'hevc_beyond_uhd':
      return t`HEVC above 4096×2304 pixels`;
    default:
      return decodeClass;
  }
};

/**
 * A GPU that hangs when it decodes several heavy sources at once runs only so many of them:
 * which kind, how many, and how many run now.
 */
const decodeLimitStatus = (device: MediaDevice): string[] =>
  (device.decodeLimits ?? []).map(({ decodeClass, limit, inUse }) => {
    const kind = decodeClassLabel(decodeClass);
    return t`${kind}: at most ${limit} at a time, ${inUse} decoding now`;
  });

const deviceStatus = (device: MediaDevice): string[] => {
  const status: string[] = [];
  if (!device.allowed) status.push(t`Not in the configured device list`);
  if (device.paused && device.pausedUntil)
    status.push(t`Paused after a stall until ${formatTime(device.pausedUntil)}`);
  if (device.playbackRank === 1) status.push(t`Preferred for playback`);
  else if (device.playbackRank) status.push(t`Playback choice ${device.playbackRank}`);
  if (device.backgroundPinned) status.push(t`Background work pinned here`);
  if (device.backgroundExcluded) status.push(t`Background work pinned elsewhere`);
  if (status.length === 0 && device.backend !== 'software') status.push(t`Healthy`);
  return [...status, ...decodeLimitStatus(device)];
};

/**
 * Lists every media device (each GPU of every vendor, then the CPU): its health, and for each
 * operation where its FFmpeg graph decodes, scales, crops and encodes, why a step uses the CPU,
 * and whether the graph passed its capability probe on this FFmpeg build.
 */
const MediaDevicesAdmin: React.FC = () => {
  const devices = useQuery(mediaDevicesQuery());
  const queryClient = useQueryClient();
  const reprobe = useMutation({
    mutationFn: reprobeMediaDevices,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: queryKeys.mediaDevices() }),
  });
  const lostDevices = devices.data?.lostDevices ?? [];

  return (
    <section
      id="media-devices"
      aria-label={t`Media devices`}
      className="admin-section-anchor mt-10 space-y-4 border-t border-noir-700 pt-8"
    >
      <div>
        <h2 className="text-lg font-semibold text-pearl-50">{t`Media devices`}</h2>
        <p className="mt-1 max-w-3xl text-sm text-pearl-500">
          {t`Every GPU the server senses, of any vendor, and the CPU. A graph runs on a GPU only after its probe passed on this FFmpeg build; a stall pauses only the device it happened on. Fingerprints always match the software result.`}
        </p>
      </div>
      <div className="flex items-center gap-3">
        <button
          type="button"
          onClick={() => reprobe.mutate()}
          disabled={reprobe.isPending}
          className="rounded-md border border-noir-600 px-3 py-1.5 text-sm text-pearl-100 hover:bg-noir-800 disabled:opacity-50"
        >
          {t`Re-probe GPUs`}
        </button>
        {reprobe.isSuccess ? (
          <p role="status" className="text-sm text-pearl-500">
            {t`Re-probing. A GPU busy with playback is re-probed once it is idle.`}
          </p>
        ) : null}
        {reprobe.isError ? (
          <p role="status" className="text-sm text-pearl-400">{t`The re-probe could not start.`}</p>
        ) : null}
      </div>
      {lostDevices.length ? (
        <div
          role="alert"
          className="rounded-lg border border-amber-700 bg-noir-900 px-4 py-3 text-sm text-pearl-200"
        >
          <p className="font-medium">{t`GPUs the server no longer finds`}</p>
          <ul className="mt-1 space-y-0.5 text-pearl-400">
            {lostDevices.map((device) => (
              <li key={device.key}>
                {backendLabel(device.backend)}{' '}
                <span className="font-mono text-xs">{device.key}</span>{' '}
                {t`last seen ${formatTime(device.lastSeenAt)}`}
              </li>
            ))}
          </ul>
        </div>
      ) : null}
      {devices.isError ? (
        <AdminErrorNotice
          summary={t`Media devices could not be inspected.`}
          detail={devices.error instanceof Error ? devices.error.message : null}
        />
      ) : null}
      {devices.isPending ? (
        <p role="status" className="text-sm text-pearl-500">
          {t`Inspecting media devices…`}
        </p>
      ) : null}
      {devices.data?.items.map((device) => (
        <article
          key={`${device.backend}:${device.deviceId}`}
          aria-label={backendLabel(device.backend)}
          className="overflow-x-auto rounded-lg border border-noir-700 bg-noir-900"
        >
          <div className="border-b border-noir-700 px-4 py-3">
            <h3 className="text-sm font-semibold text-pearl-100">
              {backendLabel(device.backend)}
              {device.runtimeSelector ? (
                <span className="ms-2 font-mono text-xs font-normal text-pearl-500">
                  {device.runtimeSelector}
                </span>
              ) : null}
            </h3>
            <p className="mt-1 text-xs text-pearl-400">
              <span className="font-mono text-pearl-500">{device.deviceId}</span>
              {deviceStatus(device).map((status) => (
                <span key={status} className="ms-3">
                  {status}
                </span>
              ))}
            </p>
          </div>
          <table className="device-operations min-w-full divide-y divide-noir-700 text-start text-xs">
            <thead className="uppercase tracking-wide text-pearl-500">
              <tr>
                <th className="px-4 py-2 font-medium">{t`Operation`}</th>
                <th className="px-4 py-2 font-medium">{t`Decode`}</th>
                <th className="px-4 py-2 font-medium">{t`Scale`}</th>
                <th className="px-4 py-2 font-medium">{t`Crop`}</th>
                <th className="px-4 py-2 font-medium">{t`Encode`}</th>
                <th className="px-4 py-2 font-medium">{t`Probe`}</th>
                <th className="px-4 py-2 font-medium">{t`Background path`}</th>
                <th className="px-4 py-2 font-medium">{t`Why a step uses the CPU`}</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-noir-800">
              {device.graphs.map((graph) => (
                <tr key={graph.operation}>
                  <td data-label={t`Operation`} className="px-4 py-2 font-medium text-pearl-200">
                    {operationLabel(graph.operation)}
                    {graph.quarantined ? (
                      <span className="ms-2 text-pearl-400">{t`(quarantined)`}</span>
                    ) : null}
                  </td>
                  <td data-label={t`Decode`} className="px-4 py-2 text-pearl-400">
                    {stepLabel(graph.decode)}
                  </td>
                  <td data-label={t`Scale`} className="px-4 py-2 text-pearl-400">
                    {stepLabel(graph.scale)}
                    {graph.scaler ? (
                      <span className="ms-1 font-mono text-pearl-500">{graph.scaler}</span>
                    ) : null}
                  </td>
                  <td data-label={t`Crop`} className="px-4 py-2 text-pearl-400">
                    {stepLabel(graph.crop)}
                  </td>
                  <td data-label={t`Encode`} className="px-4 py-2 text-pearl-400">
                    {stepLabel(graph.encode)}
                    <span className="ms-1 font-mono text-pearl-500">{graph.encoderName}</span>
                    {graph.encodeMode ? (
                      <span className="block text-pearl-300">
                        {encodeModeLine(graph.encodeMode)}
                      </span>
                    ) : null}
                    {graph.encodeModeFailures?.length ? (
                      <span className="block text-pearl-500">
                        {graph.encodeMode ? t`Refused first:` : t`No mode passed:`}{' '}
                        {graph.encodeModeFailures.map(encodeModeFailureLine).join(', ')}
                      </span>
                    ) : null}
                  </td>
                  <td data-label={t`Probe`} className="px-4 py-2 text-pearl-400">
                    {probeLabel(graph)}
                    {graph.probeDurationMs !== undefined ? (
                      <span className="ms-1 text-pearl-500">{t`${graph.probeDurationMs} ms`}</span>
                    ) : null}
                  </td>
                  <td data-label={t`Background path`} className="px-4 py-2 text-pearl-400">
                    <span className="font-medium text-pearl-200">
                      {backgroundPathLabel(graph.background.path)}
                    </span>
                    <span className="ms-1 text-pearl-500">
                      {backgroundReasonLabel(graph.background.reason)}
                    </span>
                    {graph.background.measurements.map((measurement) => (
                      <span key={measurement.sourceClass} className="block text-pearl-500">
                        {measurement.hardwareFailed
                          ? t`${measurement.sourceClass}: GPU failed, CPU ${measurement.softwareMs} ms → ${backgroundPathLabel(measurement.path)}`
                          : t`${measurement.sourceClass}: GPU ${measurement.hardwareMs ?? 0} ms, CPU ${measurement.softwareMs} ms → ${backgroundPathLabel(measurement.path)} (${backgroundReasonLabel(measurement.reason)})`}
                      </span>
                    ))}
                  </td>
                  <td
                    data-label={t`Why a step uses the CPU`}
                    className="max-w-md px-4 py-2 text-pearl-500"
                  >
                    {graph.notes.length ? graph.notes.join(' ') : '—'}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </article>
      ))}
    </section>
  );
};

export default MediaDevicesAdmin;
