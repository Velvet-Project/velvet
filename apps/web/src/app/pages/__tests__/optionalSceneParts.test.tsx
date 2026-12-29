import React from 'react';
import { cleanup, render, screen } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import * as recovery from '../../preloadErrorRecovery';
import { ExternalPlaybackActions, SceneClips, SceneSiteLinks } from '../optionalSceneParts';

// Simulate the Vite preload event at the import boundary. A throwing
// module mock wraps the error and changes the identity of its payload.
const missing = vi.fn(async (): Promise<never> => {
  const payload = new Error('missing optional file');
  const event = Object.assign(new Event('vite:preloadError', { cancelable: true }), { payload });
  window.dispatchEvent(event);
  throw payload;
});

it('keeps the player and plain links when optional files are gone after an update', async () => {
  const reload = vi.fn();
  const load = recovery.loadWithoutReload;
  const loading = vi.spyOn(recovery, 'loadWithoutReload').mockImplementation(() => load(missing));
  const stop = recovery.installVitePreloadErrorRecovery({ reload });
  try {
    render(
      <>
        <video data-testid="player" />
        <React.Suspense fallback={null}>
          <ExternalPlaybackActions sceneId="scene" viewerId="viewer" selection={{}} />
          <SceneClips sceneId="scene" onPlay={vi.fn()} />
          <SceneSiteLinks urls={[new URL('https://example.org/scene')]} />
        </React.Suspense>
      </>
    );
    const video = screen.getByTestId('player');
    const link = await screen.findByRole('link', { name: 'example.org' });
    expect(link.getAttribute('href')).toBe('https://example.org/scene');
    expect(screen.getByTestId('player')).toBe(video);
    expect(missing).toHaveBeenCalledTimes(3);
    expect(reload).not.toHaveBeenCalled();
  } finally {
    cleanup();
    loading.mockRestore();
    stop();
  }
});
