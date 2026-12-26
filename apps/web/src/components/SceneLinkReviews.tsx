import InternalLink from '../platform/router/InternalLink';
import React, { useEffect } from 'react';
import { plural, t } from '@lingui/core/macro';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import {
  decideSceneLinkReview,
  type MetadataMatchCandidate,
  type MetadataMatchDecision,
  type MetadataProvider,
} from '../platform/admin/metadataApi';
import { sceneLinkReviewsQuery } from '../platform/admin/metadataQueries';
import { linkSourceSentence } from './linkSource';
import { queryKeys } from '../platform/query/keys';

interface SceneLinkReviewsProps {
  isFilm?: boolean;
  libraryId: string;
  sceneId: string;
  provider: MetadataProvider;
  /** Told how many items this provider holds for a decision, so a parent can head them. */
  onPendingCount?: (count: number) => void;
}

interface Decision {
  item: MetadataMatchCandidate;
  decision: MetadataMatchDecision;
  entityId?: string;
}

type LocalEntity = NonNullable<MetadataMatchCandidate['localEntities']>[number];

// crimson is the velvet plum family; there is no plum color token.
const primaryButton =
  'min-h-[44px] rounded-md bg-crimson-600 px-3 text-sm text-pearl-50 hover:bg-crimson-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50';
const secondaryButton =
  'min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-100 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50';

const names = (item: MetadataMatchCandidate): string =>
  (item.localEntities ?? []).map((entity) => entity.name).join(', ');

/** The end of an entity id: enough to tell same-name entities apart at a glance. */
const shortId = (id: string): string => id.replace(/-/g, '').slice(-8);

const sceneCountLabel = (entity: LocalEntity): string =>
  plural(entity.sceneCount, { one: '# scene', other: '# scenes' });

/**
 * Match Review for scene-data linking: a provider studio that differs from the scene's studio,
 * and a studio or performer name several local entities share. Core never applies either on its
 * own; the operator decides here.
 */
const SceneLinkReviews: React.FC<SceneLinkReviewsProps> = ({
  isFilm,
  libraryId,
  sceneId,
  provider,
  onPendingCount,
}) => {
  const client = useQueryClient();
  const reviews = useQuery(sceneLinkReviewsQuery(libraryId, provider.id, sceneId));
  // Entity merges belong to performers and studios (EntityMergeReviews).
  const pendingCount = (reviews.data ?? []).filter((item) => item.kind !== 'entity_merge').length;
  useEffect(() => {
    onPendingCount?.(pendingCount);
  }, [onPendingCount, pendingCount]);
  const refreshAfterDecision = () =>
    Promise.all([
      // A resolved tie can settle the same tie on other scenes.
      client.invalidateQueries({ queryKey: queryKeys.sceneLinkReviewsRoot(libraryId) }),
      client.invalidateQueries({ queryKey: queryKeys.canonicalScene(sceneId) }),
      client.invalidateQueries({ queryKey: queryKeys.canonicalScenesRoot() }),
      client.invalidateQueries({ queryKey: queryKeys.historySceneSummariesRoot() }),
      client.invalidateQueries({ queryKey: queryKeys.scenesRoot() }),
      client.invalidateQueries({ queryKey: queryKeys.catalogEntity(libraryId, sceneId) }),
      client.invalidateQueries({ queryKey: queryKeys.adminCatalogEntity(libraryId, sceneId) }),
      client.invalidateQueries({ queryKey: queryKeys.catalogEntityById(sceneId) }),
      client.invalidateQueries({ queryKey: queryKeys.reviewInbox(libraryId) }),
    ]);
  const decide = useMutation({
    mutationFn: ({ item, decision, entityId }: Decision) =>
      decideSceneLinkReview(libraryId, provider.id, item.id, decision, entityId),
    onSuccess: refreshAfterDecision,
    // A stale conflict was refreshed on the server; show what it is now.
    onError: () =>
      client.invalidateQueries({
        queryKey: queryKeys.sceneLinkReviews(libraryId, provider.id, sceneId),
      }),
  });
  if (reviews.isPending) {
    return (
      <p role="status" className="mt-3 text-sm text-pearl-400">
        {t`Loading reviews from ${provider.name}…`}
      </p>
    );
  }
  if (reviews.isError) {
    return (
      <div role="alert" className="mt-3 text-sm text-crimson-300">
        {t`Reviews from ${provider.name} could not be loaded.`}{' '}
        <button
          type="button"
          className="min-h-[40px] underline"
          onClick={() => void reviews.refetch()}
        >
          {t`Try again`}
        </button>
      </div>
    );
  }
  // Entity merges and cross-provider performer identity items are about two entities, not this
  // scene's links.
  const items = reviews.data.filter(
    (item) => item.kind !== 'entity_merge' && item.kind !== 'performer_identity'
  );
  if (items.length === 0) return null;
  const busy = decide.isPending;
  return (
    <div className="mt-2 space-y-2">
      {items.map((item) => {
        const conflict = item.kind === 'studio_conflict';
        const performer = item.kind === 'performer_tie';
        const label = performer
          ? t`Review performer from ${provider.name}`
          : t`Review studio from ${provider.name}`;
        return (
          <div
            key={item.id}
            role="group"
            aria-label={label}
            className="rounded-md border border-amber-700/60 bg-noir-900 px-3 py-2"
          >
            <p className="text-sm text-pearl-200">
              {conflict
                ? isFilm
                  ? t`${provider.name} says ${item.displayName}. This film has ${names(item)}.`
                  : t`${provider.name} says ${item.displayName}. This scene has ${names(item)}.`
                : performer
                  ? t`${provider.name} names ${item.displayName}. Several performers here match that name.`
                  : t`${provider.name} names ${item.displayName}. Several studios here match that name.`}
            </p>
            {/* The source belongs to the scene's own studio, not to this provider's claim:
                the card once showed "From ThePornDB" under "StashDB says…". */}
            {conflict &&
              (item.localEntities ?? []).map((entity) => {
                const sentence = linkSourceSentence(entity.name, entity.linkSource);
                return sentence ? (
                  <p
                    key={entity.id}
                    className={`mt-1 text-xs ${entity.linkSource?.noLongerReturned ? 'text-amber-300' : 'text-pearl-400'}`}
                  >
                    {sentence}
                  </p>
                ) : null;
              })}
            {conflict ? (
              <div className="mt-2 flex flex-wrap gap-2">
                <button
                  type="button"
                  disabled={busy}
                  className={primaryButton}
                  onClick={() => decide.mutate({ item, decision: 'replace' })}
                >
                  {t`Use ${item.displayName}`}
                </button>
                <button
                  type="button"
                  disabled={busy}
                  className={secondaryButton}
                  onClick={() => decide.mutate({ item, decision: 'keep' })}
                >
                  {t`Keep ${names(item)}`}
                </button>
              </div>
            ) : (
              <>
                <ul className="mt-2 space-y-2">
                  {(item.localEntities ?? []).map((entity) => {
                    const count = isFilm
                      ? plural(entity.sceneCount, { one: '# title', other: '# titles' })
                      : sceneCountLabel(entity);
                    const id = shortId(entity.id);
                    return (
                      <li key={entity.id} className="flex flex-wrap items-center gap-2">
                        <button
                          type="button"
                          disabled={busy}
                          className={primaryButton}
                          aria-label={t`Link ${entity.name}, ${count}, ID ${id}`}
                          onClick={() =>
                            decide.mutate({ item, decision: 'matched', entityId: entity.id })
                          }
                        >
                          {t`Link ${entity.name}`}
                        </button>
                        <span className="text-xs text-pearl-400">
                          {count} · {t`ID ${id}`} ·{' '}
                          <InternalLink
                            href={`/${entity.kind}/${encodeURIComponent(entity.id)}`}
                            className="underline"
                            aria-label={t`View ${entity.name}, ID ${id}`}
                          >
                            {t`View`}
                          </InternalLink>
                        </span>
                      </li>
                    );
                  })}
                </ul>
                <div className="mt-2 flex flex-wrap gap-2">
                  <button
                    type="button"
                    disabled={busy}
                    className={secondaryButton}
                    onClick={() => decide.mutate({ item, decision: 'keep_separate' })}
                  >
                    {performer ? t`Create new performer` : t`Create new studio`}
                  </button>
                  <button
                    type="button"
                    disabled={busy}
                    className={secondaryButton}
                    onClick={() => decide.mutate({ item, decision: 'unmatched' })}
                  >
                    {t`Don't link`}
                  </button>
                </div>
              </>
            )}
            {decide.isError && decide.variables?.item.id === item.id && (
              <p role="alert" className="mt-2 text-sm text-crimson-300">
                {decide.error instanceof Error ? decide.error.message : t`Try again`}
              </p>
            )}
          </div>
        );
      })}
    </div>
  );
};

export default SceneLinkReviews;
