import React, { useState } from 'react';
import { t } from '@lingui/core/macro';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { metadataProvidersQuery } from '../platform/admin/metadataQueries';
import { runMetadataProvider, type MetadataProvider } from '../platform/admin/metadataApi';
import { waitForMetadataJob } from '../platform/admin/waitForMetadataJob';
import { metadataJobOutcome } from '../platform/admin/metadataJobOutcome';
import { queryKeys } from '../platform/query/keys';
import { randomUUID } from '../utils/randomUUID';

interface Props {
  libraryId: string;
  performerId: string;
  externalAliases: Array<{ namespace: string; externalId: string; retiredInto?: string }>;
}
type PullResult = { id: string; failed: boolean; message: string };

export default function PerformerGalleryPulls({ libraryId, performerId, externalAliases }: Props) {
  const client = useQueryClient();
  const providersQuery = useQuery(metadataProvidersQuery(libraryId));
  const [results, setResults] = useState<PullResult[]>([]);
  const providers = (providersQuery.data ?? []).filter(
    (provider) =>
      provider.enabled &&
      provider.outboundEnabled &&
      provider.allowedFields?.includes('performer_image_set') &&
      (provider.adapter === 'performer_gallery' ||
        provider.adapter === 'stash_box' ||
        (provider.adapter === 'plugin' &&
          [
            'app.velvetproject.metadata.stashbox',
            'app.velvetproject.metadata.babepedia',
            'app.velvetproject.metadata.boobpedia',
          ].includes(provider.pluginId ?? '')))
  );
  const matched = (provider: MetadataProvider) =>
    externalAliases.some((alias) => {
      if (!alias.externalId || alias.retiredInto) return false;
      if (alias.namespace === provider.key) return true;
      try {
        return (
          alias.namespace ===
          `stash-box:${new URL(provider.endpoint).hostname.toLowerCase()}:performer`
        );
      } catch {
        return false;
      }
    });
  const available = providers.filter(matched);
  const pull = useMutation({
    mutationFn: async (targets: MetadataProvider[]) => {
      setResults((current) =>
        current.filter((result) => !targets.some((target) => target.id === result.id))
      );
      return Promise.all(
        targets.map(async (provider): Promise<PullResult> => {
          try {
            const key = `gallery-pull-${randomUUID()}`;
            const job = await runMetadataProvider(libraryId, provider.id, performerId, key, {
              pullGalleries: true,
            });
            const completed = await waitForMetadataJob(libraryId, job.id);
            const outcome = metadataJobOutcome(completed);
            if (outcome.state === 'partial') {
              return {
                id: provider.id,
                failed: true,
                message: t`Some images could not be pulled. Check Activity and try again.`,
              };
            }
            if (outcome.state === 'not_applied' && outcome.code === 'matched') {
              return { id: provider.id, failed: false, message: outcome.description };
            }
            if (outcome.code === 'no_match' || outcome.code === 'review_required') {
              return { id: provider.id, failed: true, message: outcome.label };
            }
            if (outcome.state !== 'applied') {
              return {
                id: provider.id,
                failed: true,
                message: t`Galleries were not pulled. Review this provider's match and check Activity.`,
              };
            }
            return { id: provider.id, failed: false, message: t`Gallery pull complete.` };
          } catch {
            return {
              id: provider.id,
              failed: true,
              message: t`Galleries could not be pulled. Check Activity and try again.`,
            };
          }
        })
      );
    },
    onSuccess: async (completed) => {
      setResults((current) => [
        ...current.filter((item) => !completed.some((result) => result.id === item.id)),
        ...completed,
      ]);
      await Promise.all(
        [
          queryKeys.entityGalleries(libraryId, performerId),
          queryKeys.catalogGalleriesForLibrary(libraryId),
          queryKeys.catalogGalleryForLibrary(libraryId),
          queryKeys.catalogImages(libraryId),
          queryKeys.providerPortraits(libraryId, performerId),
        ].map((queryKey) => client.invalidateQueries({ queryKey }))
      );
    },
  });

  return (
    <section aria-label={t`Provider galleries`} className="mt-6 border-t border-noir-700 pt-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="text-sm font-medium text-pearl-200">{t`Provider galleries`}</h2>
        <button
          type="button"
          onClick={() => pull.mutate(available)}
          disabled={!available.length || pull.isPending}
          className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50"
        >
          {t`Force pull all galleries`}
        </button>
      </div>
      <p className="mt-2 text-sm text-pearl-400">{t`Pull photos and galleries from matched providers. This does not change automatic pulling or your performer details.`}</p>
      {providersQuery.isPending && (
        <p role="status" className="mt-3 text-sm text-pearl-400">{t`Loading providers…`}</p>
      )}
      {providersQuery.isError && (
        <div role="alert" className="mt-3 text-sm text-crimson-300">
          <p>{t`Providers could not be loaded.`}</p>
          <button
            type="button"
            onClick={() => providersQuery.refetch()}
            className="min-h-[44px] underline"
          >{t`Try again`}</button>
        </div>
      )}
      {!providersQuery.isPending && !providersQuery.isError && !providers.length && (
        <p className="mt-3 text-sm text-pearl-400">{t`No gallery providers connected.`}</p>
      )}
      <div className="mt-4 divide-y divide-noir-700">
        {providers.map((provider) => {
          const result = results.find((item) => item.id === provider.id);
          const running = pull.isPending && pull.variables.some((item) => item.id === provider.id);
          return (
            <section key={provider.id} aria-label={t`${provider.name} galleries`} className="py-3">
              <div className="flex min-w-0 flex-wrap items-center justify-between gap-3">
                <div className="min-w-0 flex-1">
                  <h3 className="break-words text-sm text-pearl-200">{provider.name}</h3>
                  {!matched(provider) && (
                    <p className="mt-1 text-xs text-pearl-500">{t`Match this provider in Metadata first.`}</p>
                  )}
                </div>
                <button
                  type="button"
                  aria-label={t`Force pull galleries from ${provider.name}`}
                  onClick={() => pull.mutate([provider])}
                  disabled={!matched(provider) || pull.isPending}
                  className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50"
                >
                  {t`Force pull galleries`}
                </button>
              </div>
              {running && (
                <p role="status" className="mt-2 text-sm text-pearl-400">{t`Pulling galleries…`}</p>
              )}
              {result && (
                <p
                  role={result.failed ? 'alert' : 'status'}
                  className={`mt-2 text-sm ${result.failed ? 'text-amber-300' : 'text-emerald-300'}`}
                >
                  {result.message}
                </p>
              )}
            </section>
          );
        })}
      </div>
    </section>
  );
}
