import AdminFields, { AdminTableFrame } from './AdminFields';
import React from 'react';
import { t } from '@lingui/core/macro';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import { getFormattingLocale } from '../../../i18n/formattingLocale';
import { forgetDirectPlayFailures } from '../../../platform/admin/performanceApi';
import { playbackDeliveryQuery } from '../../../platform/admin/performanceQueries';
import { queryKeys } from '../../../platform/query/keys';
import type {
  PlaybackDeliveryCounts,
  PlaybackDeliveryWindow,
} from '../../../platform/velvet/generated';

const cellClass = 'px-3 py-2 text-end tabular-nums text-pearl-200';
const headClass = 'px-3 py-2 text-end font-medium text-pearl-400';

const windowLabel = (window: PlaybackDeliveryWindow['window']): string =>
  window === '24h' ? t`last 24 hours` : t`last 7 days`;

const reasonLabel = (code: string): string => {
  switch (code) {
    case 'video_codec_unsupported':
      return t`Video codec not supported`;
    case 'video_profile_or_level_unsupported':
      return t`Video profile or level not supported`;
    case 'resolution_exceeds_client':
      return t`Resolution above the client limit`;
    case 'resolution_exceeds_policy':
      return t`Resolution above the server policy`;
    case 'frame_rate_exceeds_client':
      return t`Frame rate above the client limit`;
    case 'bitrate_exceeds_client':
      return t`Bitrate above the client limit`;
    case 'bitrate_exceeds_policy':
      return t`Bitrate above the server policy`;
    case 'container_unsupported':
      return t`Container not supported`;
    case 'hdr_unsupported':
      return t`HDR not supported`;
    case 'dolby_vision_unsupported':
      return t`HDR layer removed for this device`;
    case 'projection_conversion':
      return t`Converted to a flat view`;
    case 'eye_conversion':
      return t`One eye cropped`;
    case 'client_requested':
      return t`Requested by the client`;
    case 'audio_conversion_required':
      return t`Audio converted`;
    case 'audio_stream_selected':
      return t`Another audio track picked`;
    case 'subtitle_conversion_required':
      return t`Subtitles converted`;
    case 'subtitle_omitted':
      return t`Subtitles left out`;
    case 'direct_play_failed_reported':
      return t`Direct play failed on the device`;
    case 'direct_play_failure_remembered':
      return t`Earlier direct-play failure on the device`;
    case 'transcode_resolution_limited':
      return t`Limited by the maximum transcode size`;
    case 'network_downshift':
      return t`Lowered for a slow network`;
    default:
      return code;
  }
};

const share = (count: number, total: number): string => {
  const value = count.toLocaleString(getFormattingLocale());
  if (total <= 0) return value;
  return `${value} (${Math.round((count / total) * 100)}%)`;
};

const CountsRow: React.FC<{ label: string; counts: PlaybackDeliveryCounts }> = ({
  label,
  counts,
}) => (
  <tr className="border-b border-noir-700 last:border-0">
    <th scope="row" className="px-3 py-2 text-start font-normal text-pearl-100">
      {label}
      {counts.total > 0 && (
        <span
          aria-hidden="true"
          className="mt-1.5 flex h-1.5 min-w-24 overflow-hidden rounded-full bg-noir-700"
        >
          {[counts.direct, counts.remux, counts.audioOnly, counts.videoTranscode].map(
            (value, i) => (
              <span
                key={i}
                className={['bg-emerald-400', 'bg-sky-400', 'bg-amber-400', 'bg-crimson-400'][i]}
                style={{ width: (value / counts.total) * 100 + '%' }}
              />
            )
          )}
        </span>
      )}
    </th>
    <td className={cellClass}>{counts.total.toLocaleString(getFormattingLocale())}</td>
    <AdminFields labels={[t`Direct`, t`Remux`, t`Audio only`, t`Video transcode`]}>
      <td className={cellClass}>{share(counts.direct, counts.total)}</td>
      <td className={cellClass}>{share(counts.remux, counts.total)}</td>
      <td className={cellClass}>{share(counts.audioOnly, counts.total)}</td>
      <td className={cellClass}>{share(counts.videoTranscode, counts.total)}</td>
    </AdminFields>
  </tr>
);

/**
 * How recent plays were delivered (direct, remux, audio-only conversion,
 * video transcode) and why they were not direct, with a way to forget the
 * direct-play failures devices reported.
 */
const PlaybackDeliveryAdmin: React.FC = () => {
  const queryClient = useQueryClient();
  const delivery = useQuery(playbackDeliveryQuery());
  // An older server answers without this shape; show it as unavailable.
  const summary = Array.isArray(delivery.data?.windows) ? delivery.data : undefined;
  const unavailable = delivery.isError || (delivery.isSuccess && !summary);
  const forget = useMutation({
    mutationFn: forgetDirectPlayFailures,
    onSettled: () => queryClient.invalidateQueries({ queryKey: queryKeys.playbackDelivery() }),
  });

  return (
    <>
      <h3 className="mt-7 border-t border-noir-700 pt-5 text-base font-semibold text-pearl-100">{t`Playback delivery`}</h3>
      <p className="mt-1 max-w-3xl text-sm text-pearl-500">
        {t`Delivery by playback method. Anonymous counts are kept for 30 days.`}
      </p>
      {delivery.isPending ? (
        <p role="status" className="mt-3 text-sm text-pearl-500">
          {t`Loading playback delivery…`}
        </p>
      ) : null}
      {unavailable ? (
        <p className="mt-3 text-sm text-pearl-500">
          {t`Playback delivery statistics are not available from this server.`}
        </p>
      ) : null}
      {summary ? (
        <>
          <AdminTableFrame className="mt-3 overflow-x-auto rounded-md border border-noir-700">
            <table className="w-full text-sm" aria-label={t`Playback delivery`}>
              <thead className="border-b border-noir-700 bg-noir-850">
                <tr>
                  <th scope="col" className="px-3 py-2 text-start font-medium text-pearl-400">
                    {t`Plays`}
                  </th>
                  <th scope="col" className={headClass}>
                    {t`Total`}
                  </th>
                  <AdminFields labels={[t`Direct`, t`Remux`, t`Audio only`, t`Video transcode`]}>
                    <th scope="col" className={headClass}>
                      <span
                        aria-hidden="true"
                        className="me-1.5 inline-block size-2 rounded-full bg-emerald-400"
                      />
                      {t`Direct`}
                    </th>
                    <th scope="col" className={headClass}>
                      <span
                        aria-hidden="true"
                        className="me-1.5 inline-block size-2 rounded-full bg-sky-400"
                      />
                      {t`Remux`}
                    </th>
                    <th scope="col" className={headClass}>
                      <span
                        aria-hidden="true"
                        className="me-1.5 inline-block size-2 rounded-full bg-amber-400"
                      />
                      {t`Audio only`}
                    </th>
                    <th scope="col" className={headClass}>
                      <span
                        aria-hidden="true"
                        className="me-1.5 inline-block size-2 rounded-full bg-crimson-400"
                      />
                      {t`Video transcode`}
                    </th>
                  </AdminFields>
                </tr>
              </thead>
              <tbody>
                {summary.windows.map((window) => (
                  <React.Fragment key={window.window}>
                    <CountsRow label={t`All, ${windowLabel(window.window)}`} counts={window.all} />
                    <CountsRow
                      label={t`VR, ${windowLabel(window.window)}`}
                      counts={window.immersive}
                    />
                  </React.Fragment>
                ))}
              </tbody>
            </table>
          </AdminTableFrame>
          <div className="mt-5 grid gap-6 sm:grid-cols-2">
            {summary.windows.map((window) => {
              const label = t`Top transcode reasons, ${windowLabel(window.window)}`;
              return (
                <div key={window.window}>
                  <h4 className="text-sm text-pearl-300">{label}</h4>
                  {window.topReasons.length === 0 ? (
                    <p className="mt-1 text-sm text-pearl-500">{t`Every play was direct.`}</p>
                  ) : (
                    <ul aria-label={label} className="mt-2 text-sm">
                      {window.topReasons.map((reason) => (
                        <li
                          key={reason.code}
                          className="flex justify-between gap-4 border-b border-noir-700 py-2 last:border-0"
                        >
                          <span className="text-pearl-200">{reasonLabel(reason.code)}</span>
                          <span className="tabular-nums text-pearl-400">
                            {reason.count.toLocaleString(getFormattingLocale())}
                          </span>
                        </li>
                      ))}
                    </ul>
                  )}
                  <p className="mt-1 text-xs text-pearl-500">
                    {t`Plays changed by a direct-play failure: ${window.directPlayFallbacks.toLocaleString(getFormattingLocale())}`}
                  </p>
                </div>
              );
            })}
          </div>
          <div className="mt-4 flex flex-wrap items-center gap-3">
            <p className="text-sm text-pearl-400">
              {t`${summary.rememberedDirectPlayFailures.toLocaleString(getFormattingLocale())} remembered direct-play failures. Devices transcode these sources for 30 days.`}
            </p>
            <button
              type="button"
              onClick={() => forget.mutate()}
              disabled={forget.isPending}
              className="min-h-[44px] rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100 hover:bg-noir-800 disabled:opacity-50"
            >
              {t`Forget direct-play failures`}
            </button>
            {forget.isError ? (
              <p role="alert" className="text-sm text-crimson-300">
                {t`The remembered failures could not be cleared.`}
              </p>
            ) : null}
          </div>
        </>
      ) : null}
    </>
  );
};

export default PlaybackDeliveryAdmin;
