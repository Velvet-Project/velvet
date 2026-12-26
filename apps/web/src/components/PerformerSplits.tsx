import InternalLink from '../platform/router/InternalLink';
import React, { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { t } from '@lingui/core/macro';

import {
  listCatalogEntitySplits,
  unsplitCatalogEntity,
  type CatalogEntitySplitEvent,
} from '../platform/admin/catalogEntitiesApi';
import { queryKeys } from '../platform/query/keys';
import { refreshCatalogEntity } from '../platform/admin/catalogEntitiesQueries';
import { VelvetSdkError } from '../platform/velvet/velvetSdkError';

/** Why a split could not be undone, in the editor's words. */
const unsplitError = (error: unknown): { message: string; mergedIntoId?: string } => {
  if (error instanceof VelvetSdkError && error.code === 'performer_split_participant_merged') {
    const details = (error.details ?? {}) as { mergedIntoId?: string; mergedIntoName?: string };
    const name = details.mergedIntoName || t`another performer`;
    return {
      message: t`A performer of this split was merged into ${name} since. Unmerge it from ${name} first, then join again.`,
      mergedIntoId: details.mergedIntoId,
    };
  }
  return { message: t`The split could not be undone.` };
};

/**
 * A performer's splits: the duplicate performer check takes apart a record holding two
 * StashDB people, one performer per person. An administrator sees each split of this performer and
 * can join a split person back, which also keeps the record from being split again. Joining back
 * from the split-off performer's own page removes that performer: onJoined then takes the editor to
 * the record it joined (through the editor's navigation, which asks about unsaved edits).
 */
const PerformerSplits: React.FC<{
  libraryId: string;
  entityId: string;
  onJoined?: (survivorId: string) => void;
}> = ({ libraryId, entityId, onJoined }) => {
  const queryClient = useQueryClient();
  const splits = useQuery({
    queryKey: queryKeys.entitySplits(libraryId, entityId),
    queryFn: ({ signal }) => listCatalogEntitySplits(libraryId, entityId, signal),
  });
  // Each split's own state: several may be joined at once.
  const [pending, setPending] = useState<ReadonlySet<string>>(new Set());
  const [failed, setFailed] = useState<Readonly<Record<string, ReturnType<typeof unsplitError>>>>(
    {}
  );
  const join = async (split: CatalogEntitySplitEvent) => {
    setPending((current) => new Set(current).add(split.id));
    setFailed((current) =>
      Object.fromEntries(Object.entries(current).filter(([id]) => id !== split.id))
    );
    try {
      // Asked from this page: the keeper may have been merged into another performer since.
      const survivor = await unsplitCatalogEntity(libraryId, entityId, split.id);
      // The split-off performer is merged into the record: its graph is gone.
      refreshCatalogEntity(queryClient, libraryId, 'performer', split.newEntityId, 'deleted');
      refreshCatalogEntity(queryClient, libraryId, 'performer', survivor);
      if (survivor !== entityId) {
        onJoined?.(survivor);
        return;
      }
      await queryClient.invalidateQueries({
        queryKey: queryKeys.entitySplits(libraryId, entityId),
      });
    } catch (error) {
      setFailed((current) => ({ ...current, [split.id]: unsplitError(error) }));
    } finally {
      setPending((current) => {
        const next = new Set(current);
        next.delete(split.id);
        return next;
      });
    }
  };
  if (splits.isError) {
    return (
      <p role="alert" className="mt-8 text-sm text-crimson-300">
        {t`This performer's splits could not be loaded.`}
      </p>
    );
  }
  const items = splits.data ?? [];
  if (items.length === 0) return null;
  return (
    <section
      className="mt-8 border-t border-noir-800 pt-6"
      aria-labelledby="performer-splits-heading"
    >
      <h2 id="performer-splits-heading" className="text-sm font-medium text-pearl-100">
        {t`Split records`}
      </h2>
      <p className="mt-1 text-sm text-pearl-400">
        {t`The duplicate performer check split records that held two StashDB people.`}
      </p>
      <ul className="mt-3 space-y-2">
        {items.map((split) => {
          const joining = pending.has(split.id);
          const error = failed[split.id];
          return (
            <li key={split.id} className="space-y-1">
              <div className="flex flex-wrap items-center justify-between gap-3">
                <p className="text-sm text-pearl-300">
                  {split.entityId !== entityId
                    ? t`Split out of another record.`
                    : split.newEntityName
                      ? t`Split ${split.newEntityName} out of this record.`
                      : t`Split a performer out of this record.`}
                </p>
                {split.reversedAt ? (
                  <span className="text-xs text-pearl-500">{t`Joined back`}</span>
                ) : (
                  <button
                    type="button"
                    disabled={joining}
                    onClick={() => void join(split)}
                    className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-100 hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50"
                  >
                    {joining ? t`Joining…` : t`Join again`}
                  </button>
                )}
              </div>
              {error && (
                <p role="alert" className="text-sm text-crimson-300">
                  {error.message}{' '}
                  {error.mergedIntoId && (
                    <InternalLink
                      href={`/performer/${encodeURIComponent(error.mergedIntoId)}/edit?library=${encodeURIComponent(libraryId)}`}
                      className="underline underline-offset-2 hover:text-crimson-200 focus-visible:ring-2 focus-visible:ring-crimson-400"
                    >
                      {t`Open that performer`}
                    </InternalLink>
                  )}
                </p>
              )}
            </li>
          );
        })}
      </ul>
    </section>
  );
};

export default PerformerSplits;
