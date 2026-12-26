import React from 'react';
import { t } from '@lingui/core/macro';
import { useQuery } from '@tanstack/react-query';
import { getFormattingLocale } from '../../../i18n/formattingLocale';
import { processingMonitorQuery } from '../../../platform/admin/processingControl';
import { useMultipleLibraries } from '../../../platform/admin/useMultipleLibraries';
import LibraryFingerprintsAdmin from './LibraryFingerprintsAdmin';
import BackgroundProcessorAdmin from './BackgroundProcessorAdmin';
import PreviewGenerationAdmin from './PreviewGenerationAdmin';
import PreviewSamplingAdmin from './PreviewSamplingAdmin';
import MediaDevicesAdmin from './MediaDevicesAdmin';

// These controls share one navigation target. Fetch them together on first use.
export default function MediaProcessingTools({ libraryId }: { libraryId: string | null }) {
  // The controls below already poll this monitor.
  const monitor = useQuery({ ...processingMonitorQuery(), enabled: false });
  const data = monitor.isSuccess ? monitor.data : undefined;
  const heading = useMultipleLibraries() ? t`All libraries` : t`Background work`;
  return (
    <>
      {data && (
        <section className="my-5 space-y-2" aria-label={heading}>
          <h3 className="text-sm font-medium text-pearl-200">{heading}</h3>
          <dl className="grid grid-cols-2 gap-3 rounded-lg border border-noir-700 px-4 py-3 sm:grid-cols-4">
            {(
              [
                [t`Queued`, data.queued],
                [t`Running`, data.running],
                [t`Failed (24 h)`, data.failed],
                [t`Rate-limited retries (24 h)`, data.rateLimited],
              ] as const
            ).map(
              ([label, count]) =>
                count !== undefined && (
                  <div key={label}>
                    <dt className="text-xs text-pearl-400">{label}</dt>
                    <dd className="text-lg font-medium tabular-nums text-pearl-100">
                      {count.toLocaleString(getFormattingLocale())}
                    </dd>
                  </div>
                )
            )}
          </dl>
          {data.previewBacklog && data.previewGeneration && (
            <p className="text-sm text-pearl-300">
              {t`Scrubbers`} {data.previewBacklog.scrubbers.toLocaleString(getFormattingLocale())}
              {' · '}
              {t`Hover previews`}{' '}
              {data.previewBacklog.previews.toLocaleString(getFormattingLocale())}
              {' · '}
              {t`VR hover previews`}{' '}
              {data.previewBacklog.stereoPreviews.toLocaleString(getFormattingLocale())}
              {data.previewBacklog.oldestDueAt && (
                <span className="block">
                  {t`Oldest due before policy limits`} ·{' '}
                  {new Date(data.previewBacklog.oldestDueAt).toLocaleString(getFormattingLocale())}
                </span>
              )}
              {data.previewBacklog.lastAssetSuccessAt !== undefined && (
                <span className="block">
                  {t`Last successful asset`} ·{' '}
                  {data.previewBacklog.lastAssetSuccessAt
                    ? new Date(data.previewBacklog.lastAssetSuccessAt).toLocaleString(
                        getFormattingLocale()
                      )
                    : t`None in 24 hours`}
                </span>
              )}
              <span className="block text-pearl-400">
                {data.previewGeneration.mode === 'trickle'
                  ? t`Slow trickle allows up to ${data.previewGeneration.tricklePerHour} background starts per hour for each kind. Visible items take priority.`
                  : data.previewGeneration.mode === 'on_demand_only'
                    ? t`Waiting until someone views an item.`
                    : t`Processing the full backlog as capacity allows.`}
              </span>
            </p>
          )}
          {data.paused && (
            <p className="text-sm text-amber-200">{t`Background processing is paused.`}</p>
          )}
          {data.metadataLookupsPaused && (
            <p className="text-sm text-amber-200">{t`Metadata lookups are paused.`}</p>
          )}
        </section>
      )}
      {libraryId ? (
        <div>
          <LibraryFingerprintsAdmin key={libraryId} libraryId={libraryId} />
        </div>
      ) : null}
      <BackgroundProcessorAdmin />
      <PreviewGenerationAdmin />
      <PreviewSamplingAdmin />
      <MediaDevicesAdmin />
    </>
  );
}
