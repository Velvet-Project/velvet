import React from 'react';
import { useQuery } from '@tanstack/react-query';
import { processingMonitorQuery } from '../../../platform/admin/processingControl';
import ProcessingQueue from './ProcessingQueue';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  libraryProcessingQuery,
  retryProcessingFailureMutation,
} from '../../../platform/admin/libraryProcessingQueries';

const LibraryProcessingAdmin: React.FC<{ libraryId: string }> = ({ libraryId }) => {
  const query = useQuery(libraryProcessingQuery(libraryId));
  const monitor = useQuery({ ...processingMonitorQuery(), enabled: false });
  const retry = useAdminMutation(retryProcessingFailureMutation);
  const summary = query.isError ? undefined : query.data;
  const heading = !summary
    ? 'Media processing'
    : summary.thumbnails.pending + summary.thumbnails.running > 0
      ? 'Thumbnails still processing'
      : summary.inspections.pending + summary.inspections.running > 0
        ? 'Media inspection still processing'
        : summary.inspections.failed + summary.thumbnails.failed > 0
          ? 'Media processing needs attention'
          : 'Media processing complete';

  return (
    <section
      id="media-processing"
      aria-label="Media processing"
      className="admin-section-anchor mt-10 space-y-3 border-t border-noir-700 pt-8"
    >
      <h2 className="text-lg font-semibold text-pearl-50">Media processing</h2>
      {summary ? (
        <p className="text-sm font-medium text-pearl-100" aria-live="polite">
          {heading}
        </p>
      ) : null}
      {query.isPending ? (
        <p className="text-sm text-pearl-500">Loading processing status…</p>
      ) : null}
      {query.isError ? (
        <div role="alert" className="text-sm text-pearl-300">
          Processing status could not be loaded.
          <button
            type="button"
            onClick={() => void query.refetch()}
            className="ms-3 min-h-[44px] text-crimson-300 underline"
          >
            Try again
          </button>
        </div>
      ) : null}
      {summary ? (
        <>
          <div
            key={libraryId}
            className="grid divide-y divide-noir-700 rounded-lg border border-noir-700 bg-noir-850 sm:grid-cols-2 sm:divide-x sm:divide-y-0"
          >
            <ProcessingQueue
              label="Inspections"
              counts={summary.inspections}
              paused={monitor.data?.paused}
              at={query.dataUpdatedAt}
            />
            <ProcessingQueue
              label="Scene thumbnails"
              counts={summary.thumbnails}
              paused={monitor.data?.paused}
              at={query.dataUpdatedAt}
            />
          </div>
          {summary.failures.length ? (
            <details>
              <summary className="min-h-11 cursor-pointer py-3 text-sm text-crimson-300">
                Review recent failures ({summary.failures.length})
              </summary>
              <ul className="divide-y divide-noir-700">
                {summary.failures.map((failure) => (
                  <li
                    key={`${failure.kind}-${failure.id}`}
                    className="flex flex-wrap items-center justify-between gap-3 py-3"
                  >
                    <div className="min-w-0 flex-1 text-sm">
                      <p className="text-pearl-300">
                        {failure.code === 'probe_failed'
                          ? 'Check that the file exists and is readable. If it is, verify the media format before retrying.'
                          : failure.message || 'Processing failed. Check source availability and retry.'}
                      </p>
                      <p className="mt-1 break-words select-all text-xs text-pearl-500">
                        {failure.kind} · {failure.id} · {failure.code}
                      </p>
                    </div>
                    <button
                      type="button"
                      aria-label={`Retry ${failure.kind} ${failure.id}`}
                      disabled={retry.isPending}
                      onClick={() => retry.mutate({ libraryId, failure })}
                      className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-45"
                    >
                      Retry {failure.kind}
                    </button>
                  </li>
                ))}
              </ul>
            </details>
          ) : null}
        </>
      ) : null}
      {retry.isError ? (
        <p role="alert" className="text-sm text-crimson-200">
          The retry could not be queued. Refresh the status and try again.
        </p>
      ) : null}
    </section>
  );
};

export default LibraryProcessingAdmin;
