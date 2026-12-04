import { beforeEach, describe, expect, it, vi } from 'vitest';

const mocks = vi.hoisted(() => ({
  prepareBrowserPlaybackRequest: vi.fn(),
  warmPlaybackSession: vi.fn(),
}));

vi.mock('../../platform/velvet/browserPlayback', () => ({
  prepareBrowserPlaybackRequest: mocks.prepareBrowserPlaybackRequest,
}));
vi.mock('../../platform/velvet/playbackSessions', () => ({
  warmPlaybackSession: mocks.warmPlaybackSession,
}));

import { warmPlaybackSource } from '../useCanonicalPlaybackSource';

const source = {
  edition: { id: 'edition' },
  presentation: { id: 'presentation' },
  rendition: { id: 'rendition' },
} as Parameters<typeof warmPlaybackSource>[1];

describe('warmPlaybackSource', () => {
  beforeEach(() => {
    mocks.prepareBrowserPlaybackRequest.mockReset().mockResolvedValue({ editionId: 'edition' });
    mocks.warmPlaybackSession.mockReset();
  });

  it('warms the Auto request the player probes for the same source', async () => {
    await warmPlaybackSource('scene-1', source, () => true);

    expect(mocks.prepareBrowserPlaybackRequest).toHaveBeenCalledWith(
      'edition',
      'presentation',
      undefined,
      { source }
    );
    expect(mocks.warmPlaybackSession).toHaveBeenCalledWith('scene-1', { editionId: 'edition' });
  });

  it('drops the warm when the intent ended during the probe', async () => {
    let wanted = true;
    mocks.prepareBrowserPlaybackRequest.mockImplementation(async () => {
      wanted = false;
      return { editionId: 'edition' };
    });

    await warmPlaybackSource('scene-1', source, () => wanted);

    expect(mocks.warmPlaybackSession).not.toHaveBeenCalled();
  });
});
