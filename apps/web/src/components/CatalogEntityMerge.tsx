import React, { useEffect, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { plural, t } from '@lingui/core/macro';

import {
  checkCatalogEntityMerge,
  listCatalogEntities,
  listCatalogEntityMerges,
  mergeCatalogEntities,
  unmergeCatalogEntity,
  type CatalogEntity,
  type CatalogEntityKind,
} from '../platform/admin/catalogEntitiesApi';
import { queryKeys } from '../platform/query/keys';
import { VelvetSdkError } from '../platform/velvet/sdkTransport';
import { refreshCatalogEntity } from '../platform/admin/catalogEntitiesQueries';
import { useScopedClientPolicy } from '../app/context/ClientPolicyProvider';
import ProfileMergeChoice from './ProfileMergeChoice';
import PolicyImage from './PolicyImage';
import StudioArtwork from './StudioArtwork';

type MergeKind = Extract<CatalogEntityKind, 'performer' | 'studio'>;

const CatalogEntityMerge: React.FC<{
  libraryId: string;
  destinationId: string;
  destinationName: string;
  kind: MergeKind;
}> = ({ libraryId, destinationId, destinationName, kind }) => {
  const queryClient = useQueryClient();
  const { imagesAllowed } = useScopedClientPolicy(libraryId);
  const [query, setQuery] = useState('');
  const [deferredQuery, setDeferredQuery] = useState('');
  const [selected, setSelected] = useState<CatalogEntity | null>(null);
  const [mergedName, setMergedName] = useState('');

  useEffect(() => {
    const timer = window.setTimeout(() => setDeferredQuery(query.trim()), 250);
    return () => window.clearTimeout(timer);
  }, [query]);

  const search = useQuery({
    queryKey: queryKeys.entityMergeSearch(libraryId, kind, deferredQuery),
    queryFn: ({ signal }) => listCatalogEntities(libraryId, kind, null, signal, 20, deferredQuery),
    enabled: deferredQuery.length >= 2,
  });
  const matches = (search.data?.items ?? []).filter((entity) => entity.id !== destinationId);
  const merges = useQuery({
    queryKey: queryKeys.entityMerges(libraryId, destinationId),
    queryFn: ({ signal }) => listCatalogEntityMerges(libraryId, destinationId, signal),
  });

  const refreshMerged = async () => {
    refreshCatalogEntity(queryClient, libraryId, kind, destinationId);
    await queryClient.invalidateQueries({
      queryKey: queryKeys.entityMerges(libraryId, destinationId),
    });
  };

  // A merge StashDB would refuse is shown before the user confirms.
  const check = useQuery({
    queryKey: queryKeys.entityMergeCheck(libraryId, destinationId, selected?.id ?? ''),
    queryFn: ({ signal }) =>
      checkCatalogEntityMerge(libraryId, destinationId, selected?.id ?? '', signal),
    enabled: Boolean(selected) && kind === 'performer',
    staleTime: 0,
  });
  const stashdbConflict = check.data ?? [];
  const blocked = stashdbConflict.length > 0;

  const merge = useMutation({
    mutationFn: (choice: { source: CatalogEntity; keep: 'this' | 'other' }) =>
      choice.keep === 'this'
        ? mergeCatalogEntities(libraryId, destinationId, choice.source.id)
        : mergeCatalogEntities(libraryId, choice.source.id, destinationId),
    onSuccess: async (_result, choice) => {
      if (choice.keep === 'other') {
        refreshCatalogEntity(queryClient, libraryId, kind, choice.source.id);
        window.location.assign(
          `/${kind}/${encodeURIComponent(choice.source.id)}/edit?library=${encodeURIComponent(libraryId)}`
        );
        return;
      }
      setMergedName(choice.source.name);
      setSelected(null);
      setQuery('');
      setDeferredQuery('');
      await refreshMerged();
    },
  });
  const unmerge = useMutation({
    mutationFn: () => unmergeCatalogEntity(libraryId, destinationId),
    onSuccess: async () => {
      setMergedName('');
      await refreshMerged();
    },
  });

  const heading = kind === 'performer' ? t`Merge performers` : t`Merge studios`;

  return (
    <section aria-labelledby="catalog-entity-merge" className="mt-8 border-t border-noir-700 pt-6">
      <h2 id="catalog-entity-merge" className="text-sm font-medium text-pearl-200">
        {heading}
      </h2>
      <p className="mt-2 text-sm text-pearl-400">
        {t`Search for the other record. Choose which profile to keep. You can separate them again.`}
      </p>
      <label className="mt-3 block text-sm text-pearl-400">
        {t`Search`}
        <input
          type="search"
          value={query}
          onChange={(event) => {
            setQuery(event.target.value);
            setSelected(null);
            setMergedName('');
          }}
          className="mt-2 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100 outline-none focus:border-crimson-500 focus:ring-1 focus:ring-crimson-500"
        />
      </label>
      {deferredQuery.length >= 2 && (
        <ul className="mt-3 max-h-64 overflow-y-auto rounded-md border border-noir-700">
          {search.isFetching && matches.length === 0 && (
            <li className="px-3 py-2 text-sm text-pearl-400">{t`Loading…`}</li>
          )}
          {search.isError && (
            <li role="alert" className="px-3 py-2 text-sm text-crimson-300">
              {t`The catalog could not be loaded.`}
            </li>
          )}
          {!search.isFetching && !search.isError && matches.length === 0 && (
            <li className="px-3 py-2 text-sm text-pearl-400">{t`No matches.`}</li>
          )}
          {matches.map((entity) => (
            <li key={entity.id}>
              <button
                type="button"
                onClick={() => {
                  setSelected(entity);
                  setMergedName('');
                }}
                className={`flex min-h-[44px] w-full items-center justify-between gap-3 px-3 text-start text-sm hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400 ${
                  selected?.id === entity.id ? 'bg-noir-800 text-pearl-50' : 'text-pearl-200'
                }`}
              >
                <span className="flex min-w-0 items-center gap-3">
                  {/* A portrait tells similarly named records apart before a merge. */}
                  {kind === 'studio' ? (
                    // A 32 px square: the mark, else the monogram.
                    <StudioArtwork
                      studio={entity}
                      size={32}
                      allowed={imagesAllowed}
                      loading="lazy"
                    />
                  ) : entity.artworkState === 'ready' && entity.artworkUrl ? (
                    <PolicyImage
                      src={entity.artworkUrl}
                      allowed={imagesAllowed}
                      alt=""
                      loading="lazy"
                      className={`${kind === 'performer' ? 'h-12 w-10' : 'h-8 w-8'} shrink-0 rounded bg-noir-900 object-cover`}
                    />
                  ) : (
                    <span
                      aria-hidden="true"
                      className={`${kind === 'performer' ? 'h-12 w-10' : 'h-8 w-8'} flex shrink-0 items-center justify-center rounded bg-noir-800 text-sm font-medium text-pearl-500`}
                    >
                      {entity.name.slice(0, 1).toUpperCase()}
                    </span>
                  )}
                  <span className="truncate">{entity.name}</span>
                </span>
                <span className="shrink-0 text-xs text-pearl-500">
                  {plural(entity.sceneCount, { one: '# scene', other: '# scenes' })}
                </span>
              </button>
            </li>
          ))}
        </ul>
      )}
      {selected && blocked && (
        <div
          role="alert"
          className="mt-4 rounded-md border border-crimson-700/60 bg-crimson-950/30 p-3 text-sm"
        >
          <p className="text-crimson-200">
            {t`StashDB lists these as different performers. Merge them on StashDB first; Velvet follows StashDB.`}
          </p>
          <ul className="mt-2 space-y-1 text-pearl-300">
            {stashdbConflict
              .filter((person) => person.externalId)
              .map((person) => (
                <li key={person.externalId}>
                  <a
                    href={`https://stashdb.org/performers/${encodeURIComponent(person.externalId)}`}
                    target="_blank"
                    rel="noreferrer"
                    className="underline-offset-4 hover:underline focus-visible:ring-2 focus-visible:ring-crimson-400"
                  >
                    {person.name || person.externalId}
                  </a>{' '}
                  <span className="font-mono text-xs text-pearl-500">{person.externalId}</span>
                </li>
              ))}
          </ul>
        </div>
      )}
      {selected && (
        <div className="mt-4">
          <ProfileMergeChoice
            key={`${destinationId}:${selected.id}`}
            currentName={destinationName}
            resultName={selected.name}
            pending={merge.isPending}
            disabled={blocked || check.isFetching}
            onConfirm={(keep) => merge.mutate({ source: selected, keep })}
          />
        </div>
      )}
      {(merges.data ?? []).slice(0, 1).map((event) => (
        <div key={event.id} className="mt-4 flex flex-wrap items-center justify-between gap-3">
          <p className="text-sm text-pearl-300">{t`Merged ${event.sourceName} into this record.`}</p>
          <button
            type="button"
            disabled={unmerge.isPending}
            onClick={() => unmerge.mutate()}
            className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-100 hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50"
          >
            {unmerge.isPending ? t`Separating…` : t`Separate again`}
          </button>
        </div>
      ))}
      {merge.isError && (
        <p role="alert" className="mt-3 text-sm text-crimson-300">
          {/* StashDB decides whether two StashDB IDs are one performer. */}
          {merge.error instanceof VelvetSdkError &&
          merge.error.code === 'performer_stashdb_identity_conflict'
            ? t`StashDB lists these as different performers. Merge them on StashDB first; Velvet follows StashDB.`
            : t`These records could not be merged.`}
        </p>
      )}
      {mergedName && !merge.isPending && (
        <p role="status" className="mt-3 text-sm text-emerald-300">
          {t`Merged ${mergedName} into this record.`}
        </p>
      )}
    </section>
  );
};

export default CatalogEntityMerge;
