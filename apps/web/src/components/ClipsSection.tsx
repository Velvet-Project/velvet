import React from 'react';
import { useNavigate } from '@tanstack/react-router';
import { FilmIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';

import ClipRow from './ClipRow';
import { useAppLocale } from '../i18n/LinguiAppProvider';
import { clipRouteSearch } from '../modules/clips/clipRange';
import type { useAccountClips } from '../platform/query/clipQueryOptions';
import type { Clip } from '../platform/velvet/clipsSdk';

/**
 * My Collection's clips: open plays the clip's scene from its start and loops its
 * range; rename and delete as for saved searches. Shown only when the server stores clips. Opening
 * one puts only the range in the URL, never the clip's name.
 */
const ClipsSection: React.FC<{ collection: ReturnType<typeof useAccountClips> }> = ({
  collection: { available, query: clips },
}) => {
  useAppLocale();
  const navigate = useNavigate();
  if (!available) return null;
  const open = (clip: Clip) =>
    void navigate({
      to: '/scene/$id',
      params: { id: clip.sceneId },
      search: clipRouteSearch(clip),
    });

  return (
    <section aria-labelledby="clips-heading" className="mb-8">
      <h2 id="clips-heading" className="mb-3 font-display text-2xl text-pearl-50">
        {t`Saved moments`}
      </h2>
      <div className="overflow-hidden rounded-lg border border-noir-700 bg-noir-900/30">
        {clips.isPending ? (
          <p role="status" className="px-4 py-4 text-sm text-pearl-500">
            {t`Loading clips…`}
          </p>
        ) : clips.isError ? (
          <p role="alert" className="px-4 py-4 text-sm text-crimson-300">
            {t`Saved moments could not be loaded. Try refreshing.`}
          </p>
        ) : clips.data.length === 0 ? (
          <p className="flex items-center gap-2 px-4 py-4 text-sm text-pearl-500">
            <FilmIcon className="h-5 w-5 shrink-0" aria-hidden="true" />
            {t`Mark a range with the player's A-B loop, then use Save clip to keep it here.`}
          </p>
        ) : (
          <ul className="divide-y divide-noir-700">
            {clips.data.map((clip) => (
              <ClipRow key={clip.id} clip={clip} onOpen={open} />
            ))}
          </ul>
        )}
      </div>
    </section>
  );
};

export default ClipsSection;
