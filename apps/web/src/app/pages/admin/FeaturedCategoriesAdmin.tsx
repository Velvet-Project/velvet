import React, { useMemo, useState } from 'react';
import { plural, t } from '@lingui/core/macro';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import { getFormattingLocale } from '../../../i18n/formattingLocale';
import AdminErrorNotice from './AdminErrorNotice';
import { listCatalogEntityDirectorySummary } from '../../../platform/admin/catalogEntitiesApi';
import {
  featuredCategoriesQuery,
  featuredCategoryCurationQuery,
  featuredCategoryStatusQuery,
  setFeaturedCategoryCuration,
  type FeaturedCategoryCuration,
} from '../../../platform/velvet/featuredCategoriesSdk';
import { queryKeys } from '../../../platform/query/keys';
import { VelvetSdkError } from '../../../platform/velvet/sdkTransport';
import {
  CURATION_BOUNDS,
  curationProblem,
  hideCategory,
  type CurationProblem,
  movePinnedCategory,
  pinCategory,
  releaseCategory,
} from './featuredCurationDraft';

const PREVIEW_PAGE_SIZE = 12;
const DEFAULT_CURATION: FeaturedCategoryCuration = {
  limit: 60,
  overlapThreshold: 0.7,
  pinned: [],
  hidden: [],
};

const buttonClass =
  'min-h-9 rounded-md border border-noir-600 px-3 text-xs text-pearl-200 transition-colors hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50';
const inputClass =
  'mt-1 min-h-11 w-full rounded-md border border-noir-600 bg-noir-950 px-3 text-sm text-pearl-100';

const problemText = (problem: CurationProblem): string => {
  switch (problem.kind) {
    case 'limit':
      return t`Enter a whole number of tiles from ${CURATION_BOUNDS.minLimit} to ${CURATION_BOUNDS.maxLimit}.`;
    case 'overlap':
      return t`Enter an overlap from ${CURATION_BOUNDS.minOverlapPercent}% to ${CURATION_BOUNDS.maxOverlapPercent}%.`;
    case 'pins': {
      const { pins, limit } = problem;
      return t`Pinned tags: ${pins}. Tiles shown: ${limit}. Unpin a tag or show more tiles.`;
    }
    case 'hidden':
      return t`At most ${CURATION_BOUNDS.maxHidden} tags can be hidden. Stop hiding some tags.`;
  }
};

/**
 * Administrator curation of the Categories page's featured tiles: the tile cap,
 * the overlap share the calculation uses, pinned tags in tile order, and tags never featured. Saved
 * as a deployment setting of the library; viewers only read the result.
 */
const FeaturedCategoriesAdmin: React.FC<{ libraryId: string }> = ({ libraryId }) => {
  const queryClient = useQueryClient();
  const curationQuery = useQuery(featuredCategoryCurationQuery(libraryId));
  // This page loads the whole tag directory as summary rows (id, name, scene count, artwork): it
  // names up to 1,200 pinned and hidden tags and searches them locally. We chose to keep
  // that one whole read here (an administrator page) rather than add a lookup by ID; it is cached
  // and revalidated by ETag.
  const directoryQuery = useQuery({
    queryKey: queryKeys.entityDirectorySummary(libraryId, 'tag', { all: true }),
    queryFn: ({ signal }) =>
      listCatalogEntityDirectorySummary(libraryId, 'tag', signal, {}).then((page) => page.items),
    enabled: Boolean(libraryId),
    staleTime: 60_000,
  });
  const previewQuery = useQuery(featuredCategoriesQuery(libraryId, undefined));
  const statusQuery = useQuery(featuredCategoryStatusQuery(libraryId));
  const [draft, setDraft] = useState<FeaturedCategoryCuration | null>(null);
  const [previewLimit, setPreviewLimit] = useState(PREVIEW_PAGE_SIZE);
  const [search, setSearch] = useState('');
  const current = draft ?? curationQuery.data;
  const save = useMutation({
    mutationFn: (curation: FeaturedCategoryCuration) =>
      setFeaturedCategoryCuration(libraryId, curation),
    onSuccess: async () => {
      setDraft(null);
      await queryClient.invalidateQueries({
        queryKey: queryKeys.featuredCategoriesForLibrary(libraryId),
      });
    },
  });
  const tagsById = useMemo(
    () => new Map((directoryQuery.data ?? []).map((tag) => [tag.id, tag])),
    [directoryQuery.data]
  );
  const matches = useMemo(() => {
    const needle = search.trim().toLowerCase();
    if (!needle) return [];
    return (directoryQuery.data ?? [])
      .filter((tag) => tag.name.toLowerCase().includes(needle))
      .slice(0, 8);
  }, [directoryQuery.data, search]);

  const tagName = (id: string) => tagsById.get(id)?.name ?? t`Unknown tag`;
  const edit = (change: (value: FeaturedCategoryCuration) => FeaturedCategoryCuration) => {
    if (current) setDraft(change(current));
  };
  const problem = current ? curationProblem(current) : null;

  return (
    <section
      id="featured-categories"
      aria-labelledby="featured-categories-admin-title"
      className="admin-section-anchor"
    >
      <h2 id="featured-categories-admin-title" className="text-lg font-semibold text-pearl-50">
        {t`Featured categories`}
      </h2>
      <p className="mt-1 max-w-3xl text-sm text-pearl-400">
        {t`Pinned tags appear first on Categories. Velvet fills the remaining slots automatically. Hidden tags stay in All tags.`}
      </p>
      {statusQuery.data && (
        <div className="mt-1 space-y-1 text-xs text-pearl-500" aria-live="polite">
          <p>
            {statusQuery.data.computedAt
              ? t`Last calculated ${new Date(statusQuery.data.computedAt).toLocaleString(getFormattingLocale())}.`
              : t`Not calculated yet. The first calculation runs in the background.`}
            {statusQuery.data.running && <> {t`Calculating…`}</>}
          </p>
          {statusQuery.data.lastOutcome === 'failed' && (
            <AdminErrorNotice
              summary={t`The last calculation failed. The page shows the previous result until one succeeds.`}
              detail={statusQuery.data.lastError}
              compact
            />
          )}
        </div>
      )}

      {curationQuery.isPending && (
        <p role="status" className="mt-3 text-sm text-pearl-500">{t`Loading…`}</p>
      )}
      {curationQuery.isError && (
        <div className="mt-3">
          <AdminErrorNotice summary={t`Featured categories could not be loaded.`} />
        </div>
      )}

      {current && (
        <form
          className="mt-5 space-y-4 rounded-lg border border-noir-700 bg-noir-850 p-4"
          onSubmit={(event) => {
            event.preventDefault();
            if (!problem) save.mutate(current);
          }}
        >
          <div className="grid items-start gap-4 md:grid-cols-2">
            <div className="grid grid-cols-2 gap-3">
              <label className="text-xs font-medium text-pearl-400">
                {t`Most tiles`}
                <input
                  type="number"
                  min={CURATION_BOUNDS.minLimit}
                  max={CURATION_BOUNDS.maxLimit}
                  step={1}
                  aria-invalid={problem?.kind === 'limit' || problem?.kind === 'pins'}
                  value={current.limit}
                  onChange={(event) =>
                    edit((value) => ({ ...value, limit: Number(event.target.value) }))
                  }
                  className={inputClass}
                />
              </label>
              <label className="text-xs font-medium text-pearl-400">
                {t`Skip tiles that overlap (%)`}
                <input
                  type="number"
                  min={CURATION_BOUNDS.minOverlapPercent}
                  max={CURATION_BOUNDS.maxOverlapPercent}
                  step={1}
                  aria-invalid={problem?.kind === 'overlap'}
                  aria-describedby="featured-overlap-help"
                  value={Math.round(current.overlapThreshold * 100)}
                  onChange={(event) =>
                    edit((value) => ({
                      ...value,
                      overlapThreshold: Number(event.target.value) / 100,
                    }))
                  }
                  className={inputClass}
                />
              </label>
              <p id="featured-overlap-help" className="col-span-2 text-xs text-pearl-500">
                {t`Velvet skips a tag when this percentage of its scenes already appears in an earlier tile.`}
              </p>
            </div>

            <div className="min-w-0">
              <label className="text-xs font-medium text-pearl-400">
                {t`Find a tag to pin or hide`}
                <input
                  type="search"
                  value={search}
                  onChange={(event) => setSearch(event.target.value)}
                  className={inputClass}
                />
              </label>
              {matches.length > 0 && (
                <ul className="mt-2 max-h-64 space-y-1 overflow-y-auto">
                  {matches.map((tag) => (
                    <li key={tag.id} className="flex items-center gap-2 text-sm text-pearl-100">
                      <span className="min-w-0 flex-1 truncate">
                        {tag.name}{' '}
                        <span className="text-xs text-pearl-500">
                          {plural(tag.sceneCount, { one: '# scene', other: '# scenes' })}
                        </span>
                      </span>
                      <button
                        type="button"
                        className={buttonClass}
                        disabled={current.pinned.includes(tag.id)}
                        aria-label={t`Pin ${tag.name}`}
                        onClick={() => edit((value) => pinCategory(value, tag.id))}
                      >
                        {t`Pin`}
                      </button>
                      <button
                        type="button"
                        className={buttonClass}
                        disabled={current.hidden.includes(tag.id)}
                        aria-label={t`Hide ${tag.name}`}
                        onClick={() => edit((value) => hideCategory(value, tag.id))}
                      >
                        {t`Hide`}
                      </button>
                    </li>
                  ))}
                </ul>
              )}
            </div>
          </div>
          <div className="grid gap-4 border-y border-noir-700 py-4 md:grid-cols-2">
            <div className="min-w-0">
              <h3 className="flex items-center gap-2 text-sm font-medium text-pearl-100">
                {t`Pinned`}
                <span className="text-xs tabular-nums text-pearl-400">{current.pinned.length}</span>
              </h3>
              {current.pinned.length === 0 ? (
                <p className="mt-1 text-xs text-pearl-500">{t`No pinned tags.`}</p>
              ) : (
                <ol
                  className="mt-2 max-h-64 space-y-1 overflow-y-auto p-1"
                  aria-label={t`Pinned tags`}
                >
                  {current.pinned.map((id, index) => (
                    <li
                      key={id}
                      className="flex flex-wrap items-center gap-2 text-sm text-pearl-100"
                    >
                      <span className="w-6 text-end text-xs text-pearl-500">{index + 1}</span>
                      <span className="min-w-0 flex-1 truncate">{tagName(id)}</span>
                      <button
                        type="button"
                        className={buttonClass}
                        disabled={index === 0}
                        aria-label={t`Move ${tagName(id)} up`}
                        onClick={() => edit((value) => movePinnedCategory(value, id, -1))}
                      >
                        {t`Up`}
                      </button>
                      <button
                        type="button"
                        className={buttonClass}
                        disabled={index === current.pinned.length - 1}
                        aria-label={t`Move ${tagName(id)} down`}
                        onClick={() => edit((value) => movePinnedCategory(value, id, 1))}
                      >
                        {t`Down`}
                      </button>
                      <button
                        type="button"
                        className={buttonClass}
                        aria-label={t`Unpin ${tagName(id)}`}
                        onClick={() => edit((value) => releaseCategory(value, id))}
                      >
                        {t`Unpin`}
                      </button>
                    </li>
                  ))}
                </ol>
              )}
            </div>

            <div className="min-w-0">
              <h3 className="flex items-center gap-2 text-sm font-medium text-pearl-100">
                {t`Hidden`}
                <span className="text-xs tabular-nums text-pearl-400">{current.hidden.length}</span>
              </h3>
              {current.hidden.length === 0 ? (
                <p className="mt-1 text-xs text-pearl-500">{t`No hidden tags.`}</p>
              ) : (
                <ul
                  className="mt-2 flex max-h-64 flex-wrap gap-2 overflow-y-auto p-1"
                  aria-label={t`Hidden tags`}
                >
                  {current.hidden.map((id) => (
                    <li key={id}>
                      <button
                        type="button"
                        className={buttonClass}
                        aria-label={t`Stop hiding ${tagName(id)}`}
                        onClick={() => edit((value) => releaseCategory(value, id))}
                      >
                        {tagName(id)} ×
                      </button>
                    </li>
                  ))}
                </ul>
              )}
            </div>
          </div>
          {problem && (
            <p role="alert" className="text-xs text-crimson-300">
              {problemText(problem)}
            </p>
          )}
          {save.isError && (
            <AdminErrorNotice
              summary={
                save.error instanceof VelvetSdkError &&
                save.error.code === 'featured_categories_conflict'
                  ? save.error.message
                  : t`Featured categories could not be saved.`
              }
              compact
            />
          )}
          <div className="flex flex-wrap gap-2">
            <button
              type="submit"
              disabled={!draft || Boolean(problem) || save.isPending}
              className="min-h-11 rounded-md bg-crimson-600 px-4 text-sm font-medium text-white hover:bg-crimson-500 disabled:opacity-50"
            >
              {save.isPending ? t`Saving…` : t`Save`}
            </button>
            <button
              type="button"
              disabled={!draft || save.isPending}
              onClick={() => setDraft(null)}
              className="min-h-11 rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
            >
              {t`Discard changes`}
            </button>
            <button
              type="button"
              disabled={save.isPending}
              onClick={() => setDraft(DEFAULT_CURATION)}
              className="min-h-11 rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
            >
              {t`Use the default rule`}
            </button>
          </div>
        </form>
      )}

      <div className="mt-6">
        <h3 className="flex items-center gap-2 text-base font-semibold text-pearl-100">
          {t`Featured now`}
          <span className="text-xs font-normal tabular-nums text-pearl-400">
            {previewQuery.data?.items.length}
          </span>
        </h3>
        <p className="mt-1 text-xs text-pearl-500">
          {t`What viewers see with every content type shown, as last saved.`}
        </p>
        {previewQuery.isError && (
          <AdminErrorNotice summary={t`Featured categories could not be loaded.`} compact />
        )}
        {previewQuery.data && previewQuery.data.items.length === 0 && (
          <p className="mt-2 text-xs text-pearl-500">{t`No tag is featured yet.`}</p>
        )}
        {previewQuery.data && previewQuery.data.items.length > 0 && current && (
          <ol className="mt-3 grid gap-x-5 md:grid-cols-2" aria-label={t`Featured now`}>
            {previewQuery.data.items.slice(0, previewLimit).map((item, index) => (
              <li
                key={item.tagId}
                className="flex min-w-0 items-center gap-2 border-t border-noir-700 py-2 text-sm text-pearl-100"
              >
                <span className="w-6 text-end text-xs text-pearl-500">{index + 1}</span>
                <span className="min-w-0 flex-1">
                  <span className="block truncate font-medium" title={item.name}>
                    {item.name}
                  </span>
                  <span className="block text-xs tabular-nums text-pearl-400">
                    {item.pinned
                      ? t`pinned`
                      : plural(item.sceneCount, { one: '# scene', other: '# scenes' })}
                  </span>
                </span>
                {!current.pinned.includes(item.tagId) && (
                  <button
                    type="button"
                    className={buttonClass}
                    aria-label={t`Pin ${item.name}`}
                    onClick={() => edit((value) => pinCategory(value, item.tagId))}
                  >
                    {t`Pin`}
                  </button>
                )}
                {!current.hidden.includes(item.tagId) && (
                  <button
                    type="button"
                    className={buttonClass}
                    aria-label={t`Hide ${item.name}`}
                    onClick={() => edit((value) => hideCategory(value, item.tagId))}
                  >
                    {t`Hide`}
                  </button>
                )}
              </li>
            ))}
          </ol>
        )}
        {previewQuery.data && current && previewQuery.data.items.length > previewLimit && (
          <button
            type="button"
            className="mt-3 min-h-11 w-full rounded-md border border-noir-700 text-sm text-pearl-200 hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400"
            onClick={() => setPreviewLimit((value) => value + PREVIEW_PAGE_SIZE)}
          >
            {t`Load more`}
          </button>
        )}
      </div>
    </section>
  );
};

export default FeaturedCategoriesAdmin;
