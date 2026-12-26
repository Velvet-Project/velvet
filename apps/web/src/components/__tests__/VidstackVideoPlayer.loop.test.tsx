import { vi } from 'vitest';
import VidstackVideoPlayer from '../VidstackVideoPlayer';
import { describeLoops } from './loopPlayerSuite';

const saves = vi.hoisted(() => ({ saveProgress: vi.fn(), stopped: vi.fn() }));
vi.mock('../../modules/playback/playbackProgressReporting', async (load) => ({
  ...(await load<object>()),
  createPlaybackTrustReporters: () => ({
    saveProgress: saves.saveProgress,
    reportStarted: vi.fn(),
    reportStopped: saves.stopped,
  }),
}));

describeLoops('development', VidstackVideoPlayer, saves);
