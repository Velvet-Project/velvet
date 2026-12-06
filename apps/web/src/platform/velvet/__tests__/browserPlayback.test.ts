import { afterEach, describe, expect, it, vi } from 'vitest';

import { browserAudioCodecs, browserPlaybackRequest } from '../browserPlayback';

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

describe('browser audio codecs', () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  // The element answers for direct files and native HLS; MSE answers for hls.js.
  const stub = (element: string[], mse?: string[]) => {
    vi.spyOn(HTMLMediaElement.prototype, 'canPlayType').mockImplementation((type) =>
      element.some((codec) => type.includes(`"${codec}"`)) ? 'probably' : ''
    );
    vi.stubGlobal('ManagedMediaSource', undefined);
    vi.stubGlobal(
      'MediaSource',
      mse === undefined
        ? undefined
        : { isTypeSupported: (type: string) => mse.some((codec) => type.includes(`"${codec}"`)) }
    );
  };

  it('lists AC-3 and E-AC-3 where the element and MSE both play them', () => {
    stub(['ac-3', 'ec-3'], ['ac-3', 'ec-3']);
    expect(browserAudioCodecs()).toEqual(['aac', 'ac3', 'eac3']);
    expect(browserPlaybackRequest().capabilities.audioCodecs).toEqual(['aac', 'ac3', 'eac3']);
  });

  it('lists them from the element alone without MSE (native HLS)', () => {
    stub(['opus', 'ec-3']);
    expect(browserAudioCodecs()).toEqual(['aac', 'opus', 'eac3']);
  });

  it('leaves out a codec MSE refuses, since hls.js would play it', () => {
    stub(['ac-3', 'ec-3'], ['ac-3']);
    expect(browserAudioCodecs()).toEqual(['aac', 'ac3']);
  });

  it('leaves them out where MSE cannot answer', () => {
    stub(['ac-3', 'ec-3']);
    vi.stubGlobal('MediaSource', {
      isTypeSupported: () => {
        throw new Error('unsupported');
      },
    });
    expect(browserAudioCodecs()).toEqual(['aac']);
  });

  it('leaves them out where the element cannot play them', () => {
    stub(['opus'], ['ac-3', 'ec-3']);
    expect(browserAudioCodecs()).toEqual(['aac', 'opus']);
  });
});
