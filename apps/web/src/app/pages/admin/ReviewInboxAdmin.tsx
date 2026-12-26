import InternalLink from '../../../platform/router/InternalLink';
import React, { useEffect, useRef, useState } from 'react';
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  reviewInboxQuery,
  queueSceneMetadataRefresh,
  sceneMatchEvidenceQuery,
  type ReviewInboxFilter as ReviewFilter,
} from '../../../platform/admin/metadataQueries';
import LocationConflictReview from './LocationConflictReview';
import EntityMetadataRefresh from '../../../components/EntityMetadataRefresh';
import type { CanonicalSceneListItem } from '../../../platform/velvet/canonicalScenesSdk';
import { randomUUID } from '../../../utils/randomUUID';
const control =
  'min-h-[44px] rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-200 focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50';

function StudioSummary({ libraryId, scene }: { libraryId: string; scene: CanonicalSceneListItem }) {
  const attached = scene.studios
    .map((studio) => studio.name.trim())
    .filter(Boolean)
    .join(', ');
  const evidence = useQuery({
    ...sceneMatchEvidenceQuery(libraryId, scene.id),
    enabled: Boolean(libraryId && scene.id) && !attached,
  });
  if (attached) return attached;
  const folderStudios = evidence.data?.studioHints.map((name) => name.trim()).filter(Boolean);
  if (folderStudios?.length) return `${folderStudios.join(', ')} (from folder)`;
  if (evidence.isError) return 'Studio unavailable';
  if (evidence.isPending) return 'Loading studio…';
  return 'No studio identified';
}

type InboxFilter = ReviewFilter | 'conflict' | 'unclassified';

function Inbox({ libraryId }: { libraryId: string }) {
  const queryClient = useQueryClient();
  const refreshController = useRef<AbortController | null>(null);
  useEffect(() => () => refreshController.current?.abort(), []);
  const [filter, setFilter] = useState<InboxFilter>('unmatched');
  const [selected, setSelected] = useState<string[]>([]);
  const [expanded, setExpanded] = useState<string | null>(null);
  const [outcomes, setOutcomes] = useState<Array<{ id: string; title: string; message: string }>>(
    []
  );
  const typeReview = filter === 'conflict' || filter === 'unclassified';
  const scenes = useInfiniteQuery({
    ...reviewInboxQuery(libraryId, typeReview ? 'unmatched' : filter),
    enabled: !typeReview,
  });
  const items = scenes.data?.pages.flatMap((page) => page.items) ?? [];
  const refresh = useMutation({
    mutationFn: async () => {
      refreshController.current?.abort();
      const controller = new AbortController();
      refreshController.current = controller;
      const targets = items.filter((item) => selected.includes(item.id)).slice(0, 10);
      const results: Array<{ id: string; title: string; message: string }> = [];
      const result = await queueSceneMetadataRefresh(
        queryClient,
        libraryId,
        targets.map((item) => item.id),
        randomUUID(),
        {
          signal: controller.signal,
          isFilm: (id) => targets.some((item) => item.id === id && item.contentType === 'film'),
          onProgress: ({ entityId, queued, providerCount }) => {
            results.push({
              id: entityId,
              title: targets.find((item) => item.id === entityId)!.title,
              message: `${queued} of ${providerCount} refresh jobs started. Check Activity for completion.`,
            });
            setOutcomes([...results]);
          },
        }
      );
      if (!result.providerCount)
        throw new Error('No enabled metadata providers. Configure one before refreshing.');
      setSelected([]);
    },
  });
  const filterControl = (
    <label className="flex flex-col gap-1 text-sm text-pearl-300">
      Review filter
      <select
        className={control}
        value={filter}
        disabled={refresh.isPending}
        onChange={(event) => {
          setFilter(event.target.value as InboxFilter);
          setSelected([]);
          setExpanded(null);
          setOutcomes([]);
        }}
      >
        <option value="unmatched">Unmatched metadata</option>
        <option value="ambiguous">Ambiguous matches</option>
        <option value="linking">Studio and performer reviews</option>
        <option value="missing_artwork">Missing artwork</option>
        <option value="unclassified">Unclassified titles</option>
        <option value="conflict">Conflicting title types</option>
      </select>
    </label>
  );
  if (typeReview) {
    return (
      <div className="mt-4">
        <div className="flex">{filterControl}</div>
        <LocationConflictReview key={filter} libraryId={libraryId} filter={filter} />
      </div>
    );
  }
  return (
    <>
      <div className="mt-4 flex flex-wrap items-end gap-3">
        {filterControl}
        <button
          className={control}
          type="button"
          disabled={!selected.length || refresh.isPending}
          onClick={() => {
            setOutcomes([]);
            refresh.mutate();
          }}
        >
          Refresh selected metadata ({selected.length})
        </button>
        <button
          className={control}
          type="button"
          disabled={scenes.isFetching}
          onClick={() => scenes.refetch()}
        >
          Reload results
        </button>
      </div>
      <p className="mt-2 text-sm text-pearl-400">
        Select up to 10 scenes. Refreshing imports provider data; ambiguous identities still require
        review. Studio and performer reviews list scenes where a provider names a different studio,
        or a studio or performer that several local entries match; open a scene to decide. Missing
        artwork includes associated performers and studios.
      </p>
      {refresh.isError && (
        <p role="alert" className="mt-2 text-sm text-crimson-300">
          {refresh.error.message}
        </p>
      )}
      {!!outcomes.length && (
        <ul aria-label="Refresh outcomes" className="mt-2 text-sm text-pearl-300">
          {outcomes.map((item) => (
            <li key={item.id}>
              {item.title}: {item.message}
            </li>
          ))}
        </ul>
      )}
      {scenes.isError ? (
        <p role="alert" className="mt-4 text-sm text-crimson-300">
          Review results could not be loaded. Retry with Reload results.
        </p>
      ) : scenes.isPending ? (
        <p role="status" className="mt-4 text-sm text-pearl-400">
          Loading review inbox…
        </p>
      ) : (
        <>
          <p className="mt-4 text-sm text-pearl-400">
            {scenes.data?.pages[0]?.total ?? 0} scenes need this review
          </p>
          {!items.length && <p className="mt-3 text-pearl-300">No scenes need this review.</p>}
          <ul className="mt-2 divide-y divide-noir-700">
            {items.map((item) => (
              <li key={item.id} className="py-4">
                <div className="flex flex-wrap items-center gap-3">
                  <input
                    type="checkbox"
                    aria-label={`Select ${item.title}`}
                    checked={selected.includes(item.id)}
                    disabled={
                      refresh.isPending || (!selected.includes(item.id) && selected.length >= 10)
                    }
                    onChange={(event) =>
                      setSelected((previous) =>
                        event.target.checked
                          ? [...previous, item.id]
                          : previous.filter((id) => id !== item.id)
                      )
                    }
                    className="h-5 w-5 accent-crimson-500"
                  />
                  <div className="min-w-0 flex-1">
                    <InternalLink
                      className="break-words text-pearl-100 underline"
                      href={`/scene/${item.id}?library=${libraryId}`}
                    >
                      {item.title}
                    </InternalLink>
                    <p className="mt-1 text-sm text-pearl-400">
                      <StudioSummary libraryId={libraryId} scene={item} /> · Cover:{' '}
                      {item.artworkState}
                    </p>
                  </div>
                  <button
                    type="button"
                    className={control}
                    aria-expanded={expanded === item.id}
                    onClick={() => setExpanded(expanded === item.id ? null : item.id)}
                  >
                    {expanded === item.id ? 'Close review' : 'Review match'}
                  </button>
                </div>
                {expanded === item.id && (
                  <div className="mt-4">
                    <EntityMetadataRefresh
                      libraryId={libraryId}
                      entityId={item.id}
                      entityName={item.title}
                      entityKind="scene"
                      isFilm={item.contentType === 'film'}
                      studioNames={item.studios.map((studio) => studio.name)}
                    />
                  </div>
                )}
              </li>
            ))}
          </ul>
          {scenes.hasNextPage && (
            <button
              type="button"
              className={control}
              disabled={scenes.isFetchingNextPage}
              onClick={() => scenes.fetchNextPage()}
            >
              Load more
            </button>
          )}
        </>
      )}
    </>
  );
}

export default function ReviewInboxAdmin({ libraryId }: { libraryId: string | null }) {
  return (
    <section
      id="review-inbox"
      className="admin-section-anchor mt-10 border-t border-noir-700 pt-8"
      aria-label="Review inbox"
    >
      <h2 className="text-lg font-semibold text-pearl-100">Review inbox</h2>
      {libraryId ? (
        <Inbox key={libraryId} libraryId={libraryId} />
      ) : (
        <p className="mt-2 text-sm text-pearl-400">Select a library above to review its scenes.</p>
      )}
    </section>
  );
}
