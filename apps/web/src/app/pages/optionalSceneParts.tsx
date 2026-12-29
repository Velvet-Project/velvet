import React from 'react';
import { loadWithoutReload } from '../preloadErrorRecovery';

// An optional chunk can disappear after an update. Keep playback mounted
// and let these imports handle their own errors without reloading the page.
const omit = () => ({ default: () => null });

export const ExternalPlaybackActions = React.lazy(() =>
  loadWithoutReload(() => import('../../components/ExternalPlaybackActions')).catch(omit)
);

// Saved clips load only for a person whose server stores them.
export const SceneClips = React.lazy<typeof import('../../components/SceneClips').default>(() =>
  loadWithoutReload(() => import('../../components/SceneClips')).catch(omit)
);

export const SceneSiteLinks = React.lazy(() =>
  loadWithoutReload(() => import('./SceneSiteLinks')).catch(() => ({ default: PlainSceneLinks }))
);

function PlainSceneLinks({ urls }: { urls: URL[] }) {
  return (
    <>
      {urls.map((url) => (
        <a
          key={url.href}
          href={url.href}
          target="_blank"
          rel="noopener noreferrer"
          className="scene-site-link inline-flex min-h-11 items-center text-crimson-300"
        >
          {url.hostname}
        </a>
      ))}
    </>
  );
}
