import React from 'react';
import { t } from '@lingui/core/macro';
import { useVRHubApp, useVRHubEligible, vrHubSceneHref } from '../hooks/useVRHubApp';

const actionClass =
  'inline-flex min-h-[44px] items-center justify-center gap-2 rounded-md border border-noir-700 px-3 text-sm text-pearl-200 transition-colors hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-wait disabled:opacity-50';

// Only this inner part queries, so desktop renders never need a query client.
const PlayInVRHubAnchor: React.FC<{ sceneId: string }> = ({ sceneId }) => {
  const app = useVRHubApp();
  if (!app) return null;
  return (
    <a href={vrHubSceneHref(app.slug, sceneId)} className={actionClass}>
      {t`Play in VR Hub`}
    </a>
  );
};

const PlayInVRHubLink: React.FC<{ sceneId: string }> = ({ sceneId }) =>
  useVRHubEligible() ? <PlayInVRHubAnchor sceneId={sceneId} /> : null;

export default PlayInVRHubLink;
