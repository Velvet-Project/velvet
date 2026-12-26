import { vi } from 'vitest';
import VidstackVideoPlayer from '../VidstackVideoPlayer';
import { describeLoops } from './loopPlayerSuite';

// Viewers get the production build, which the patch changes separately.
vi.mock('@vidstack/react', () => import('../../../node_modules/@vidstack/react/prod/vidstack.js'));
vi.mock(
  '@vidstack/react/player/layouts/default',
  () => import('../../../node_modules/@vidstack/react/prod/player/vidstack-default-layout.js')
);

const saves = vi.hoisted(() => ({ saveProgress: vi.fn(), stopped: vi.fn() }));
vi.mock('../../modules/playback/playbackProgressReporting', async (load) => ({
  ...(await load<object>()),
  createPlaybackTrustReporters: () => ({
    saveProgress: saves.saveProgress,
    reportStarted: vi.fn(),
    reportStopped: saves.stopped,
  }),
}));

describeLoops('production', VidstackVideoPlayer, saves);
