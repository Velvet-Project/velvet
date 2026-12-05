import { afterEach, describe, expect, it, vi } from 'vitest';

import { browserPlaybackRequest } from '../browserPlayback';

describe('browserPlaybackRequest', () => {
  it('advertises WebVTT caption rendering through the canonical plan contract', () => {
    expect(browserPlaybackRequest().capabilities.subtitleFormats).toContain('webvtt');
  });

  it('carries a network shift', () => {
    const network = {
      action: 'down' as const,
      fromSessionId: '00000000-0000-4000-8000-000000000001',
      measuredKbps: 3200,
    };
    expect(browserPlaybackRequest(undefined, 'presentation', undefined, { network }).network).toEqual(
      network
    );
    expect(browserPlaybackRequest(undefined, 'presentation').network).toBeUndefined();
  });

  it('asks for a picked audio stream, and for the first by leaving it out', () => {
    expect(
      browserPlaybackRequest(undefined, 'presentation', undefined, { audioStreamIndex: 3 })
        .audioStreamIndex
    ).toBe(3);
    expect(
      'audioStreamIndex' in
        browserPlaybackRequest(undefined, 'presentation', undefined, { audioStreamIndex: 0 })
    ).toBe(false);
  });
});

describe('browser decoder canvas', () => {
  afterEach(() => vi.unstubAllGlobals());
  it.each([{ width: 1280, height: 720, ratio: 1 }, { width: 7680, height: 4320, ratio: 2 }])(
    'keeps decoder limits independent of the window size: %j',
    ({ width, height, ratio }) => {
      vi.stubGlobal('screen', { width, height });
      vi.stubGlobal('devicePixelRatio', ratio);
      const request = browserPlaybackRequest('edition', 'presentation', 'rendition');
      expect(request.capabilities.maxWidth).toBe(4096);
      expect(request.capabilities.maxHeight).toBe(2160);
      expect(request).toMatchObject({ editionId: 'edition', presentationId: 'presentation', renditionId: 'rendition' });
    }
  );
});
