import React from 'react';
import { t } from '@lingui/core/macro';
import { useQuery } from '@tanstack/react-query';
import { getFormattingLocale } from '../../../i18n/formattingLocale';
import { processingMonitorQuery } from '../../../platform/admin/processingControl';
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
  return (
    <>
      {data && (
        <section className="my-5 space-y-2" aria-label={t`All libraries`}>
          <h3 className="text-sm font-medium text-pearl-200">{t`All libraries`}</h3>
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
