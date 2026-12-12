import React, { useState } from 'react';
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { t, plural } from '@lingui/core/macro';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  sourceConflictsQuery,
  conflictLocationsQuery,
  resolveSourceConflictMutation,
} from '../../../platform/admin/librarySourcesQueries';
import type { LibrarySource } from '../../../platform/admin/librarySourcesApi';
import { LocationTypeLabel } from './LocationTypeReview';

const button =
  'min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-45';

function Copies({ sceneId, sources }: { sceneId: string; sources: LibrarySource[] }) {
  const locations = useQuery(conflictLocationsQuery(sceneId));
  if (locations.isPending) return <p role="status">{t`Loading copies…`}</p>;
  if (locations.isError) return <p role="alert">{t`Copies could not be loaded.`}</p>;
  const files = new Map(
    locations.data.filter((item) => item.available).map((item) => [item.locationId, item])
  );
  return (
    <ul className="text-xs text-pearl-300">
      {Array.from(files.values()).map((file) => {
        const source = sources.find((source) => source.id === file.sourceId);
        if (!source?.enabled) return null;
        const match = source.organization?.folderRules
          ?.filter((rule) => file.relativePath.startsWith(rule.folder + '/'))
          .sort((a, b) => b.folder.length - a.folder.length)[0];
        return (
          <li className="break-all py-1" key={file.locationId}>
            {file.sourceName} ·{' '}
            <LocationTypeLabel value={match?.contentType ?? source.contentType ?? 'mixed'} />{' '}
            <span className="block font-mono text-pearl-400">{file.relativePath}</span>
          </li>
        );
      })}
    </ul>
  );
}

export default function LocationConflictReview({
  libraryId,
  sources,
}: {
  libraryId: string;
  sources: LibrarySource[];
}) {
  const [open, setOpen] = useState(false);
  const [expanded, setExpanded] = useState<string>();
  const conflicts = useInfiniteQuery({ ...sourceConflictsQuery(libraryId), enabled: open });
  const resolve = useAdminMutation(resolveSourceConflictMutation, {
    onSuccess: () => setExpanded(undefined),
  });
  const count = conflicts.data?.pages[0].total ?? 0;
  return (
    <details
      onToggle={(event) => setOpen(event.currentTarget.open)}
      className="space-y-2 text-sm text-pearl-300"
    >
      <summary className="min-h-[44px] cursor-pointer py-3">{t`Review conflicting types`}</summary>
      {open && (
        <>
          {conflicts.isPending ? (
            <p role="status">{t`Checking titles…`}</p>
          ) : conflicts.isError || resolve.isError ? (
            <div role="alert">
              {t`This review could not be completed.`}{' '}
              <button
                className={button}
                type="button"
                onClick={() => {
                  resolve.reset();
                  void conflicts.refetch();
                }}
              >{t`Refresh review`}</button>
            </div>
          ) : count === 0 ? (
            <p role="status">{t`No titles have conflicting types.`}</p>
          ) : (
            <>
              <p>
                {plural(count, {
                  one: '# title has copies with different types.',
                  other: '# titles have copies with different types.',
                })}{' '}
                {t`Choose a title to inspect its copies. Your choice overrides the folders for this title only.`}
              </p>
              {conflicts.data.pages
                .flatMap((page) => page.items)
                .map((scene) => {
                  const title = scene.title;
                  return (
                    <div key={scene.id} className="border-t border-noir-700 py-1">
                      <button
                        type="button"
                        className="min-h-[44px] w-full break-words text-left text-pearl-100 underline underline-offset-4"
                        aria-expanded={expanded === scene.id}
                        onClick={() => setExpanded(expanded === scene.id ? undefined : scene.id)}
                      >
                        {title}
                      </button>
                      {expanded === scene.id && (
                        <>
                          <Copies sceneId={scene.id} sources={sources} />
                          <div className="my-2 flex flex-wrap gap-2">
                            {(['scene', 'film'] as const).map((contentType) => (
                              <button
                                type="button"
                                key={contentType}
                                className={button}
                                disabled={resolve.isPending}
                                onClick={() =>
                                  resolve.mutate({ libraryId, sceneId: scene.id, contentType })
                                }
                              >
                                {contentType === 'scene' ? t`Mark as scene` : t`Mark as film`}
                              </button>
                            ))}
                          </div>
                        </>
                      )}
                    </div>
                  );
                })}
              {conflicts.hasNextPage && (
                <button
                  className={button}
                  disabled={conflicts.isFetchingNextPage}
                  type="button"
                  onClick={() => void conflicts.fetchNextPage()}
                >{t`Load more conflicts`}</button>
              )}
            </>
          )}
        </>
      )}
    </details>
  );
}
