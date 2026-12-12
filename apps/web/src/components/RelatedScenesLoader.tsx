import React, { useEffect, useState } from 'react';
import { t } from '@lingui/core/macro';

import type RelatedSceneRecommendations from './RelatedSceneRecommendations';
import {
  loadRelatedSceneRecommendations,
  peekRelatedSceneRecommendations,
} from './relatedScenesChunk';

type RelatedProps = React.ComponentProps<typeof RelatedSceneRecommendations>;

/**
 * Related scenes before their code has loaded: the section's own loading state until it arrives,
 * its error state when it cannot load.
 */
function RelatedScenesLoader(props: RelatedProps) {
  const [module, setModule] = useState(peekRelatedSceneRecommendations);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    // One load at a time: Try again starts the next only after this one failed.
    if (module || failed) return;
    // Code that arrives after unmount stays in the chunk cache; it must not update this one.
    let active = true;
    loadRelatedSceneRecommendations().then(
      (loaded) => active && setModule(loaded),
      () => active && setFailed(true)
    );
    return () => {
      active = false;
    };
  }, [module, failed]);

  if (module) return <module.default {...props} />;
  const heading = props.isFilm ? t`Related films` : t`Related scenes`;
  return (
    <section aria-label={heading} className="pt-2">
      <h2 className="text-xl font-semibold text-pearl-50 sm:text-2xl">{heading}</h2>
      {failed ? (
        <div role="alert" className="mt-4 text-sm text-pearl-400">
          <p>{t`Recommendations could not be loaded.`}</p>
          <button
            type="button"
            className="mt-2 min-h-[44px] rounded-md px-3 text-pearl-200 hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400"
            onClick={() => setFailed(false)}
          >{t`Try again`}</button>
        </div>
      ) : (
        <p role="status" className="mt-4 text-sm text-pearl-400">{t`Loading…`}</p>
      )}
    </section>
  );
}

export default React.memo(RelatedScenesLoader);
