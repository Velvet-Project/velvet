import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  browserToneMapsHdr,
  dolbyVisionCodecString,
  nextDecodeCeiling,
  prepareBrowserPlaybackRequest,
  resetBrowserPlaybackProbesForTest,
  videoCodecDescriptor,
  videoCodecString,
  webglMaxTextureSize,
  type DirectPlayFailureReason,
  type PlaybackProbeSource,
} from '../browserPlayback';

const vr8k: PlaybackProbeSource = {
  rendition: {
    id: 'rendition-8k',
    videoCodec: 'hevc',
    videoProfile: 'Main 10',
    videoLevel: '183',
    bitDepth: 10,
    width: 8192,
    height: 4096,
    frameRate: '60/1',
    bitrate: 90_000_000,
    hdrFormat: '',
  },
  presentation: { kind: 'vr180', projection: 'equirectangular_180', stereoLayout: 'side_by_side' },
};

const flat4k: PlaybackProbeSource = {
  rendition: {
    id: 'rendition-4k',
    videoCodec: 'h264',
    videoProfile: 'High',
    videoLevel: '51',
    bitDepth: 8,
    width: 3840,
    height: 2160,
    frameRate: '30000/1001',
    bitrate: 40_000_000,
    hdrFormat: '',
  },
  presentation: { kind: 'flat', projection: 'rectilinear', stereoLayout: 'mono' },
};

const decodingInfo = vi.fn();

function stubWebGL(maxTextureSize: number | null) {
  const original = HTMLCanvasElement.prototype.getContext;
  const getContext = vi.fn(() =>
    maxTextureSize === null
      ? null
      : {
          MAX_TEXTURE_SIZE: 0x0d33,
          getParameter: (parameter: number) => (parameter === 0x0d33 ? maxTextureSize : 0),
          getExtension: () => ({ loseContext: vi.fn() }),
        }
  );
  HTMLCanvasElement.prototype.getContext = getContext as unknown as typeof original;
  return () => {
    HTMLCanvasElement.prototype.getContext = original;
  };
}

let restoreWebGL: () => void = () => undefined;

beforeEach(() => {
  resetBrowserPlaybackProbesForTest();
  decodingInfo.mockReset();
  vi.stubGlobal('navigator', { ...navigator, mediaCapabilities: { decodingInfo } });
  vi.stubGlobal('MediaSource', { isTypeSupported: vi.fn(() => true) });
  restoreWebGL = stubWebGL(16384);
  window.localStorage.clear();
});

afterEach(() => {
  restoreWebGL();
  vi.unstubAllGlobals();
});

describe('videoCodecString', () => {
  it('builds exact codec strings from the inspected profile and level', () => {
    expect(videoCodecString(vr8k.rendition)).toBe('hvc1.2.4.L183.B0');
    expect(videoCodecString(flat4k.rendition)).toBe('avc1.640033');
    expect(
      videoCodecString({
        ...flat4k.rendition,
        videoCodec: 'av1',
        videoProfile: 'Main',
        videoLevel: '13',
      })
    ).toBe('av01.0.13M.08.0.110.01.01.01.0');
    expect(
      videoCodecString({
        ...flat4k.rendition,
        videoCodec: 'vp9',
        videoProfile: 'Profile 0',
        videoLevel: '',
      })
    ).toBe('vp09.00.50.08.01.01.01.01.00');
  });

  it('estimates profile and level from bit depth and size when inspection has none', () => {
    // The smallest level holding the frame, never a harder decoder.
    expect(
      videoCodecString({ ...vr8k.rendition, videoProfile: undefined, videoLevel: undefined })
    ).toBe('hvc1.2.4.L180.B0');
    expect(
      videoCodecString({
        ...flat4k.rendition,
        videoProfile: '',
        videoLevel: '',
        width: 1920,
        height: 1080,
      })
    ).toBe('avc1.640028');
  });
});

describe('webglMaxTextureSize', () => {
  it('reads MAX_TEXTURE_SIZE once per device', () => {
    expect(webglMaxTextureSize()).toBe(16384);
    expect(webglMaxTextureSize()).toBe(16384);
    expect(HTMLCanvasElement.prototype.getContext).toHaveBeenCalledTimes(1);
  });
});

describe('prepareBrowserPlaybackRequest', () => {
  it('direct-plays 8K HEVC VR when the probe is supported and smooth', async () => {
    decodingInfo.mockResolvedValue({ supported: true, smooth: true, powerEfficient: true });
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-8k', {
      source: vr8k,
    });
    expect(decodingInfo).toHaveBeenCalledWith({
      type: 'media-source',
      video: {
        contentType: 'video/mp4; codecs="hvc1.2.4.L183.B0"',
        width: 8192,
        height: 4096,
        bitrate: 90_000_000,
        framerate: 60,
      },
    });
    expect(request.capabilities.videoCodecs).toContain('hevc');
    expect(request.capabilities.maxWidth).toBe(16384);
    expect(request.capabilities.maxHeight).toBe(16384);
    expect(request.directPlayFailed).toBeUndefined();
    expect(request.installationId).toMatch(/^[0-9a-f-]{36}$/);
  });

  it('bounds the VR viewer by the WebGL texture limit instead of 4096', async () => {
    restoreWebGL();
    restoreWebGL = stubWebGL(4096);
    decodingInfo.mockResolvedValue({ supported: true, smooth: true });
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-8k', {
      source: vr8k,
    });
    expect(request.capabilities.maxWidth).toBe(4096);
    expect(request.capabilities.maxHeight).toBe(4096);
  });

  it('asks for a transcode with the reason when the probe is not smooth', async () => {
    decodingInfo.mockResolvedValue({ supported: true, smooth: false });
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-8k', {
      source: vr8k,
    });
    expect(request.directPlayFailed).toEqual({ reason: 'not_smooth', renditionId: 'rendition-8k' });
    expect(request.capabilities.maxWidth).toBe(4096);
    expect(request.capabilities.maxHeight).toBe(2160);
  });

  it('reports an unsupported profile or level when the codec family itself plays', async () => {
    decodingInfo.mockResolvedValue({ supported: false, smooth: false });
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-4k', {
      source: flat4k,
    });
    expect(request.directPlayFailed).toEqual({
      reason: 'unsupported',
      renditionId: 'rendition-4k',
    });
  });

  it('treats an MSE type the browser rejects as unsupported', async () => {
    vi.stubGlobal('MediaSource', { isTypeSupported: vi.fn(() => false) });
    decodingInfo.mockResolvedValue({ supported: true, smooth: true });
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-4k', {
      source: flat4k,
    });
    expect(request.directPlayFailed?.reason).toBe('unsupported');
  });

  it('tries direct first when mediaCapabilities is missing', async () => {
    vi.stubGlobal('navigator', { ...navigator, mediaCapabilities: undefined });
    vi.stubGlobal('MediaSource', undefined);
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-8k', {
      source: vr8k,
    });
    expect(request.directPlayFailed).toBeUndefined();
    expect(request.capabilities.videoCodecs).toContain('hevc');
    expect(request.capabilities.maxWidth).toBeGreaterThanOrEqual(8192);
  });

  it('re-asks with directPlayFailed and conservative limits after a failure', async () => {
    decodingInfo.mockResolvedValue({ supported: true, smooth: true });
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-8k', {
      source: vr8k,
      directPlayFailed: 'no_first_frame',
    });
    expect(request.directPlayFailed).toEqual({
      reason: 'no_first_frame',
      renditionId: 'rendition-8k',
    });
    expect(request.capabilities.maxWidth).toBe(4096);
  });

  it('builds the same request twice so a warmed session is reused', async () => {
    decodingInfo.mockResolvedValue({ supported: true, smooth: true });
    const first = await prepareBrowserPlaybackRequest('e', 'p', 'rendition-8k', { source: vr8k });
    const calls = decodingInfo.mock.calls.length;
    const second = await prepareBrowserPlaybackRequest('e', 'p', 'rendition-8k', { source: vr8k });
    expect(second).toEqual(first);
    expect(decodingInfo).toHaveBeenCalledTimes(calls);
  });
});

describe('codecs beside H.264, HEVC, AV1 and VP9', () => {
  const file = (videoCodec: string, more: object = {}): PlaybackProbeSource => ({
    ...flat4k,
    rendition: {
      ...flat4k.rendition,
      videoCodec,
      videoProfile: '',
      videoLevel: '',
      width: 1280,
      height: 720,
      ...more,
    },
  });
  // The strings the element and MSE say yes to.
  const browser = (plays: (type: string) => boolean) => {
    const asked: string[] = [];
    vi.spyOn(HTMLMediaElement.prototype, 'canPlayType').mockImplementation((type: string) => {
      asked.push(type);
      return plays(type) ? 'probably' : '';
    });
    vi.stubGlobal('MediaSource', { isTypeSupported: (type: string) => plays(type) });
    decodingInfo.mockImplementation(async ({ video }: { video: { contentType: string } }) => ({
      supported: plays(video.contentType),
      smooth: true,
      powerEfficient: true,
    }));
    return asked;
  };
  const chromium = (type: string) => /avc1|av01|vp09|vp9|vp8/.test(type) && !/mp4.*vp8/.test(type);
  const safari = (type: string) => chromium(type) || /hvc1|mp4v/.test(type);
  const codecsFor = async (source: PlaybackProbeSource) => {
    const request = await prepareBrowserPlaybackRequest(undefined, undefined, undefined, {
      source,
    });
    expect(request.directPlayFailed).toBeUndefined();
    return request.capabilities.videoCodecs;
  };
  afterEach(() => vi.restoreAllMocks());

  // Core converts a video whose codec is not in the list.
  it.each(['mpeg1video', 'mpeg2video', 'mjpeg'])(
    'claims %s only where the browser says yes for MP4',
    async (codec) => {
      browser(chromium);
      expect(await codecsFor(file(codec))).not.toContain(codec);
      resetBrowserPlaybackProbesForTest();
      browser(safari);
      expect(await codecsFor(file(codec))).toContain(codec);
    }
  );

  it.each([
    'mpeg4',
    'vp8',
    'vc1',
    'wmv1',
    'wmv2',
    'wmv3',
    'msmpeg4v3',
    'flv1',
    'theora',
    'prores',
    'dvvideo',
    'h263',
    'rv40',
  ])('never claims %s, for which no yes would hold for MP4 pieces', async (codec) => {
    browser(safari);
    expect(await codecsFor(file(codec))).not.toContain(codec);
  });

  it('does not take a yes for WebM as one for the MP4 pieces', async () => {
    const asked = browser((type) => type.startsWith('video/webm'));
    expect(await codecsFor(file('vp8'))).not.toContain('vp8');
    expect(asked.some((type) => type.includes('vp8'))).toBe(false);
  });

  it('needs a yes also where the browser has no MediaCapabilities', async () => {
    browser(chromium);
    vi.stubGlobal('navigator', { ...navigator, mediaCapabilities: undefined });
    expect(await codecsFor(file('mpeg2video'))).not.toContain('mpeg2video');
  });

  it('still tries HEVC when its size and level are unknown', async () => {
    browser(chromium);
    expect(await codecsFor(file('hevc', { width: 0, height: 0 }))).toContain('hevc');
  });

  it.each(['h264', 'hevc', 'av1', 'vp9'])(
    'still tries %s when the browser cannot say',
    async (codec) => {
      browser(() => true);
      decodingInfo.mockRejectedValue(new TypeError('no answer'));
      expect(await codecsFor(file(codec))).toContain(codec);
      resetBrowserPlaybackProbesForTest();
      vi.stubGlobal('navigator', { ...navigator, mediaCapabilities: undefined });
      expect(await codecsFor(file(codec))).toContain(codec);
    }
  );
});

describe('codec string exactness', () => {
  it('uses the true VP9 and AV1 profile and bit depth', () => {
    expect(
      videoCodecString({
        ...flat4k.rendition,
        videoCodec: 'vp9',
        videoProfile: 'Profile 3',
        videoLevel: '51',
        bitDepth: 12,
        chromaSubsampling: '444',
        hdrFormat: 'hdr10',
      })
    ).toBe('vp09.03.51.12.03.09.16.09.00');
    expect(
      videoCodecString({
        ...flat4k.rendition,
        videoCodec: 'av1',
        videoProfile: 'Professional',
        videoLevel: '13',
        bitDepth: 12,
        chromaSubsampling: '444',
      })
    ).toBe('av01.2.13M.12.0.000.01.01.01.0');
  });

  it('marks strings with fields inspection cannot give as approximate', () => {
    expect(videoCodecDescriptor(flat4k.rendition)?.exact).toBe(true);
    expect(videoCodecDescriptor(vr8k.rendition)?.exact).toBe(false);
    expect(
      videoCodecDescriptor({
        ...flat4k.rendition,
        videoCodec: 'vp9',
        videoProfile: 'Profile 0',
        videoLevel: '51',
        bitDepth: undefined,
      })?.exact
    ).toBe(false);
    const vp9 = {
      ...flat4k.rendition,
      videoCodec: 'vp9',
      videoProfile: 'Profile 2',
      videoLevel: '51',
      bitDepth: 10,
    };
    // Without the chroma subsampling the string is only approximate.
    expect(videoCodecDescriptor(vp9)?.exact).toBe(false);
    // Chroma alone is not enough: color comes from the HDR format until inspected.
    expect(videoCodecDescriptor({ ...vp9, chromaSubsampling: '420' })?.exact).toBe(false);
    const inspected = {
      ...vp9,
      chromaSubsampling: '420',
      colour: { primaries: 'bt2020', transfer: 'smpte2084', matrix: 'bt2020nc', range: 'pc' },
    };
    expect(videoCodecDescriptor(inspected)).toEqual({
      codec: 'vp09.02.51.10.01.09.16.09.01',
      exact: true,
    });
    expect(
      videoCodecDescriptor({ ...inspected, colour: { ...inspected.colour, matrix: 'unknown' } })
        ?.exact
    ).toBe(false);
    expect(dolbyVisionCodecString({ profile: 8, level: 6, compatibility: 1 })).toBe('dvh1.08.06');
    expect(dolbyVisionCodecString({ profile: 7, level: 6 })).toBeNull();
  });

  it('trusts smooth only for an exact string; an approximate one is unknown and still direct', async () => {
    decodingInfo.mockResolvedValue({ supported: true, smooth: true });
    const exact = await prepareBrowserPlaybackRequest('e', 'p', 'rendition-4k', { source: flat4k });
    const approximate = await prepareBrowserPlaybackRequest('e', 'p', 'rendition-8k', {
      source: vr8k,
    });
    expect(exact.directPlayFailed).toBeUndefined();
    expect(approximate.directPlayFailed).toBeUndefined();
    expect(approximate.capabilities.videoCodecs).toContain('hevc');
  });
});

describe('HDR probing', () => {
  const withHdr = (
    hdrFormat: string,
    dolbyVision?: PlaybackProbeSource['rendition']['dolbyVision']
  ): PlaybackProbeSource => ({
    ...vr8k,
    rendition: { ...vr8k.rendition, id: `rendition-${hdrFormat}`, hdrFormat, dolbyVision },
  });
  type DecodingConfig = { video: { contentType: string; transferFunction?: string } };
  const answer = (hdr: (config: DecodingConfig) => boolean) =>
    decodingInfo.mockImplementation(async (config: DecodingConfig) =>
      config.video.transferFunction ||
      config.video.contentType.includes('dvh1') ||
      config.video.contentType.includes('dav1')
        ? { supported: hdr(config), smooth: true }
        : { supported: true, smooth: true }
    );

  const asBrowser = (userAgent: string) =>
    vi.stubGlobal('navigator', { mediaCapabilities: { decodingInfo }, userAgent });
  const chrome = (version: number) =>
    `Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/${version}.0.0.0 Safari/537.36`;
  const firefox =
    'Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:132.0) Gecko/20100101 Firefox/132.0';
  const safari =
    'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15';
  const display = (hdr: boolean) => vi.stubGlobal('matchMedia', () => ({ matches: hdr }));

  beforeEach(() => {
    asBrowser(chrome(130));
    display(false);
  });

  it('knows which browsers tone-map HDR for an SDR display', () => {
    asBrowser(chrome(130));
    expect(browserToneMapsHdr()).toBe(true);
    asBrowser(chrome(124));
    expect(browserToneMapsHdr()).toBe(false);
    asBrowser(safari);
    expect(browserToneMapsHdr()).toBe(true);
    asBrowser(firefox);
    expect(browserToneMapsHdr()).toBe(false);
    asBrowser('SomeTV/1.0');
    expect(browserToneMapsHdr()).toBe(false);
  });

  it('lists every HDR format the browser decodes on an HDR display', async () => {
    answer(() => true);
    display(true);
    const request = await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    expect(request.capabilities.hdrFormats).toEqual([
      'hdr10',
      'hlg',
      'dolby_vision_5',
      'dolby_vision_8',
      'dolby_vision_10',
    ]);
  });

  it('lists only what the decoder answers yes to', async () => {
    answer(
      (config) =>
        !config.video.contentType.includes('dvh1') && !config.video.contentType.includes('dav1')
    );
    display(true);
    const request = await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    expect(request.capabilities.hdrFormats).toEqual(['hdr10', 'hlg']);
  });

  it('lists nothing on an SDR display when the browser does not tone-map', async () => {
    answer(() => true);
    display(false);
    asBrowser(firefox);
    const request = await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    expect(request.capabilities.hdrFormats).toEqual([]);
  });

  it('lists what a tone-mapping browser decodes even on an SDR display', async () => {
    answer(() => true);
    display(false);
    const request = await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    expect(request.capabilities.hdrFormats).toContain('hdr10');
  });

  it('does not list a configuration the browser decodes but not smoothly', async () => {
    decodingInfo.mockImplementation(async (config: DecodingConfig) =>
      config.video.transferFunction || config.video.contentType.includes('dvh1')
        ? { supported: true, smooth: false }
        : { supported: true, smooth: true }
    );
    display(true);
    const request = await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    expect(request.capabilities.hdrFormats).toEqual([]);
  });

  it('tries unknown HDR direct only on a browser known to tone-map it', async () => {
    decodingInfo.mockImplementation(async (config: DecodingConfig) => {
      if (config.video.transferFunction || config.video.contentType.includes('dvh1')) {
        throw new TypeError('hdrMetadataType');
      }
      return { supported: true, smooth: true };
    });
    asBrowser(chrome(124));
    const old = await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    expect(old.capabilities.hdrFormats).toEqual([]);
    resetBrowserPlaybackProbesForTest();
    asBrowser(safari);
    const known = await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    expect(known.capabilities.hdrFormats).toContain('hdr10');
  });

  it('tries HDR direct when the API is missing on a known-good browser', async () => {
    vi.stubGlobal('navigator', { mediaCapabilities: undefined, userAgent: chrome(130) });
    const request = await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    expect(request.capabilities.hdrFormats).toContain('hdr10');
  });

  it('never lists a Dolby Vision profile on an unknown answer', async () => {
    decodingInfo.mockImplementation(async (config: DecodingConfig) => {
      if (
        config.video.transferFunction ||
        config.video.contentType.includes('dvh1') ||
        config.video.contentType.includes('dav1')
      ) {
        throw new TypeError('hdrMetadataType');
      }
      return { supported: true, smooth: true };
    });
    asBrowser(safari);
    const unknown = await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    expect([...(unknown.capabilities.hdrFormats ?? [])].sort()).toEqual(['hdr10', 'hlg']);
    resetBrowserPlaybackProbesForTest();
    vi.stubGlobal('navigator', { mediaCapabilities: undefined, userAgent: chrome(130) });
    const missing = await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    expect([...(missing.capabilities.hdrFormats ?? [])].sort()).toEqual(['hdr10', 'hlg']);
  });

  it("drops the current file's own profile when its exact level does not decode", async () => {
    answer((config) => !config.video.contentType.includes('dvh1.08.09'));
    display(true);
    const request = await prepareBrowserPlaybackRequest('e', 'p', 'r', {
      source: withHdr('dolby_vision', { profile: 8, level: 9, compatibility: 1 }),
    });
    expect(request.capabilities.hdrFormats).toContain('hdr10');
    expect(request.capabilities.hdrFormats).not.toContain('dolby_vision_8');
  });

  it('keeps the exact-file drop on a "colors look wrong" re-ask', async () => {
    answer((config) => !config.video.contentType.includes('dvh1.08.09'));
    display(true);
    const request = await prepareBrowserPlaybackRequest('e', 'p', 'r', {
      source: withHdr('dolby_vision', { profile: 8, level: 9, compatibility: 1 }),
      directPlayFailed: 'hdr_display',
    });
    expect(request.directPlayFailed?.reason).toBe('hdr_display');
    expect(request.capabilities.hdrFormats).toContain('hdr10');
    expect(request.capabilities.hdrFormats).not.toContain('dolby_vision_8');
  });

  it('sends hevcHdr only when the HEVC Main10 HDR probe passes on an HDR display', async () => {
    answer((config) => config.video.contentType.includes('hvc1.2.4'));
    display(true);
    expect(
      (await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') })).capabilities
        .hevcHdr
    ).toBe(true);
    resetBrowserPlaybackProbesForTest();
    answer((config) => config.video.contentType.includes('av01'));
    display(true);
    const request = await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    expect(request.capabilities.hevcHdr).toBe(false);
    expect(request.capabilities.hdrFormats).toContain('hdr10');
    expect(request.capabilities.hdrFormats).not.toContain('hevc_hdr');
  });

  it('never sends hevcHdr on an unknown answer or an SDR display that does not tone-map', async () => {
    decodingInfo.mockRejectedValue(new Error('unknown'));
    display(true);
    const unknown = await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    expect(unknown.capabilities.hevcHdr).toBe(false);
    resetBrowserPlaybackProbesForTest();
    answer(() => true);
    asBrowser(firefox);
    display(false);
    const sdr = await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    expect(sdr.capabilities.hevcHdr).toBe(false);
  });

  it('drops hevcHdr after a failed decode and keeps it on hdr_display, not_smooth, unsupported and first requests', async () => {
    answer(() => true);
    display(true);
    const reask = (directPlayFailed?: DirectPlayFailureReason) =>
      prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('hdr10'), directPlayFailed });
    for (const reason of ['decode_error', 'no_first_frame'] as const) {
      const request = await reask(reason);
      expect(request.capabilities.hevcHdr, reason).toBe(false);
      expect(request.capabilities.hdrFormats, reason).toContain('hdr10');
    }
    for (const reason of ['hdr_display', 'not_smooth', 'unsupported'] as const) {
      expect((await reask(reason)).capabilities.hevcHdr, reason).toBe(true);
    }
    expect((await reask()).capabilities.hevcHdr).toBe(true);
    // The browser decodes HEVC Main10 HDR, but not this file's own profile or level.
    decodingInfo.mockImplementation(async (config: DecodingConfig) =>
      config.video.contentType.includes('avc1')
        ? { supported: false, smooth: false }
        : { supported: true, smooth: true }
    );
    const unsupported = await prepareBrowserPlaybackRequest('e', 'p', 'r', {
      source: {
        ...flat4k,
        rendition: { ...flat4k.rendition, id: 'rendition-avc-hdr', hdrFormat: 'hdr10' },
      },
    });
    expect(unsupported.directPlayFailed?.reason).toBe('unsupported');
    expect(unsupported.capabilities.hevcHdr).toBe(true);
  });

  it('keeps hdrFormats on a re-encode re-ask', async () => {
    answer(() => true);
    display(true);
    const request = await prepareBrowserPlaybackRequest('e', 'p', 'r', {
      source: withHdr(''),
      directPlayFailed: 'decode_error',
    });
    expect(request.capabilities.hdrFormats).toContain('hdr10');
  });

  it('still lists formats on a direct-first request for a decodable HDR source', async () => {
    answer(() => true);
    display(true);
    const request = await prepareBrowserPlaybackRequest('e', 'p', 'r', {
      source: withHdr('hdr10'),
    });
    expect(request.directPlayFailed).toBeUndefined();
    expect(request.capabilities.hdrFormats).toContain('hdr10');
  });

  it('never lists dolby_vision_7 or a bare dolby_vision', async () => {
    answer(() => true);
    display(true);
    const request = await prepareBrowserPlaybackRequest('e', 'p', 'r', {
      source: withHdr('dolby_vision', { profile: 7, level: 6, compatibility: 6 }),
    });
    expect(request.capabilities.hdrFormats).not.toContain('dolby_vision_7');
    expect(request.capabilities.hdrFormats).not.toContain('dolby_vision');
  });

  it('probes the formats once per page', async () => {
    const decodingInfo = answer(() => true);
    display(true);
    const probeCodecs = [
      'hvc1.2.4.L153.B0',
      'av01.0.13M.10',
      'dvh1.05.06',
      'dvh1.08.06',
      'dav1.10.06',
    ];
    const probed = () =>
      decodingInfo.mock.calls.filter(([config]: [DecodingConfig]) =>
        probeCodecs.some((codec) => config.video.contentType.includes(codec))
      ).length;
    await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    const first = probed();
    expect(first).toBeGreaterThan(0);
    await prepareBrowserPlaybackRequest('e', 'p', 'r', { source: withHdr('') });
    expect(probed()).toBe(first);
  });
});

describe('VR viewer texture limit', () => {
  it('sends an unknown limit, not "no limit", when MAX_TEXTURE_SIZE cannot be read', async () => {
    restoreWebGL();
    restoreWebGL = stubWebGL(null);
    decodingInfo.mockResolvedValue({ supported: true, smooth: true });
    const request = await prepareBrowserPlaybackRequest('e', 'p', 'rendition-8k', { source: vr8k });
    expect(request.capabilities.maxWidth).toBe(0);
    expect(request.capabilities.maxHeight).toBe(0);
    expect(request.capabilities.maxH264Level).toBe(52);
  });

  it('re-asks with not_smooth when the viewer cannot show the frame', async () => {
    const request = await prepareBrowserPlaybackRequest('e', 'p', 'rendition-8k', {
      source: vr8k,
      directPlayFailed: 'not_smooth',
    });
    expect(request.directPlayFailed).toEqual({ reason: 'not_smooth', renditionId: 'rendition-8k' });
    expect(request.capabilities.maxWidth).toBe(4096);
  });
});

describe('HEVC conversions', () => {
  const answer = (supported: string[]) =>
    vi
      .spyOn(HTMLMediaElement.prototype, 'canPlayType')
      .mockImplementation((type: string) =>
        supported.some((codec) => type.includes(codec)) ? 'probably' : ''
      );
  const hevc61 = ['hvc1.1.6.L93.B0', 'hvc1.1.6.L153.B0', 'hvc1.1.6.L183.B0'];

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('sends level 6.1 and lifts the conversion box when the browser plays HEVC 6.1', async () => {
    answer(hevc61);
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition');
    expect(request.capabilities.videoCodecs).toContain('hevc');
    expect(request.capabilities.maxHevcLevel).toBe(61);
    expect(request.capabilities.maxWidth).toBe(8192);
    expect(request.capabilities.maxHeight).toBe(8192);
    expect(request.capabilities.maxH264Level).toBe(52);
  });

  it('sends level 5.1 and lifts the conversion box when the browser plays HEVC 5.1', async () => {
    answer(['hvc1.1.6.L93.B0', 'hvc1.1.6.L153.B0']);
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition');
    expect(request.capabilities.maxHevcLevel).toBe(51);
    expect(request.capabilities.maxWidth).toBe(8192);
    expect(request.capabilities.maxHeight).toBe(8192);
  });

  it.each([
    { level: 41, supported: ['hvc1.1.6.L93.B0', 'hvc1.1.6.L123.B0'] },
    { level: 31, supported: ['hvc1.1.6.L93.B0'] },
  ])('sends HEVC level $level and keeps 4096 x 2160', async ({ level, supported }) => {
    answer(supported);
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition');
    expect(request.capabilities.videoCodecs).toContain('hevc');
    expect(request.capabilities.maxHevcLevel).toBe(level);
    expect(request.capabilities.maxWidth).toBe(4096);
    expect(request.capabilities.maxHeight).toBe(2160);
  });

  it('keeps H.264 bounds and sends no HEVC level without HEVC', async () => {
    answer([]);
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition');
    expect(request.capabilities.videoCodecs).not.toContain('hevc');
    expect(request.capabilities).not.toHaveProperty('maxHevcLevel');
    expect(request.capabilities.maxWidth).toBe(4096);
    expect(request.capabilities.maxHeight).toBe(2160);
  });

  it('keeps 4096 x 2160 after the browser found the source not smooth', async () => {
    answer(hevc61);
    // Only the source's own 60 fps frame is not smooth; level 6.1 at 30 fps is.
    decodingInfo.mockImplementation(async ({ video }: { video: VideoConfiguration }) => ({
      supported: true,
      smooth: video.framerate !== 60,
      powerEfficient: true,
    }));
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-8k', {
      source: vr8k,
    });
    expect(request.directPlayFailed?.reason).toBe('not_smooth');
    expect(request.capabilities.maxHevcLevel).toBe(61);
    expect(request.capabilities.maxWidth).toBe(4096);
    expect(request.capabilities.maxHeight).toBe(2160);
  });

  it('keeps 4096 x 2160 and level 6.1 on a not_smooth retry', async () => {
    answer(hevc61);
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-8k', {
      source: vr8k,
      directPlayFailed: 'not_smooth',
    });
    expect(request.directPlayFailed).toEqual({ reason: 'not_smooth', renditionId: 'rendition-8k' });
    expect(request.capabilities.maxHevcLevel).toBe(61);
    expect(request.capabilities.maxWidth).toBe(4096);
    expect(request.capabilities.maxHeight).toBe(2160);
  });
});

describe('HEVC decode limits', () => {
  // A 7K VR180 side-by-side original, as the server copies it.
  const vr7k: PlaybackProbeSource = {
    rendition: {
      id: 'rendition-7k',
      videoCodec: 'hevc',
      videoProfile: 'Main 10',
      videoLevel: '183',
      bitDepth: 10,
      width: 7260,
      height: 3630,
      frameRate: '60/1',
      bitrate: 52_000_000,
      hdrFormat: '',
    },
    presentation: {
      kind: 'vr180',
      projection: 'equirectangular_180',
      stereoLayout: 'side_by_side',
    },
  };
  const hevc61 = ['hvc1.1.6.L93.B0', 'hvc1.1.6.L123.B0', 'hvc1.1.6.L153.B0', 'hvc1.1.6.L183.B0'];
  /** A decoder that takes any HEVC frame up to maxPixels, as a hardware decoder answers. */
  const decoderUpTo = (maxPixels: number) =>
    decodingInfo.mockImplementation(async ({ video }: { video: VideoConfiguration }) => {
      const fits = video.width * video.height <= maxPixels;
      return { supported: fits, smooth: fits, powerEfficient: fits };
    });

  beforeEach(() => {
    vi.spyOn(HTMLMediaElement.prototype, 'canPlayType').mockImplementation((type: string) =>
      hevc61.some((codec) => type.includes(codec)) ? 'probably' : ''
    );
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('sends level 5.1, not canPlayType’s 6.1, when the codec plays but a 7K frame does not', async () => {
    decoderUpTo(4096 * 2304);
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-7k', {
      source: vr7k,
    });
    expect(decodingInfo).toHaveBeenCalledWith({
      type: 'media-source',
      video: {
        contentType: 'video/mp4; codecs="hvc1.1.6.L183.B0"',
        width: 8192,
        height: 4320,
        bitrate: 60_000_000,
        framerate: 30,
      },
    });
    expect(request.capabilities.maxHevcLevel).toBe(51);
    expect(request.directPlayFailed).toEqual({
      reason: 'unsupported',
      renditionId: 'rendition-7k',
    });
  });

  it('sends level 6.1 when the decoder takes an 8K frame', async () => {
    decoderUpTo(8192 * 8192);
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-7k', {
      source: vr7k,
    });
    expect(request.capabilities.maxHevcLevel).toBe(61);
    expect(request.directPlayFailed).toBeUndefined();
  });

  it('does not claim 6.1 from a software (not power-efficient) answer', async () => {
    decodingInfo.mockImplementation(async ({ video }: { video: VideoConfiguration }) => ({
      supported: true,
      smooth: true,
      powerEfficient: video.width * video.height <= 4096 * 2304,
    }));
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition');
    expect(request.capabilities.maxHevcLevel).toBe(51);
  });

  it('takes level 5.1 from a supported 4K answer even when it is not power-efficient', async () => {
    decodingInfo.mockImplementation(async ({ video }: { video: VideoConfiguration }) => ({
      supported: video.width * video.height <= 4096 * 2176,
      smooth: true,
      powerEfficient: false,
    }));
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition');
    expect(request.capabilities.maxHevcLevel).toBe(51);
  });

  it('keeps the level after a slow start of a 4K frame, which may be the network', async () => {
    decoderUpTo(8192 * 8192);
    const uhd = { ...vr7k, rendition: { ...vr7k.rendition, width: 3840, height: 2160 } };
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-7k', {
      source: uhd,
      directPlayFailed: 'no_first_frame',
    });
    expect(request.capabilities.maxHevcLevel).toBe(61);
  });

  it('never claims HEVC Main10 HDR under a step-down ceiling', async () => {
    vi.stubGlobal('matchMedia', () => ({ matches: true }));
    decoderUpTo(8192 * 8192);
    const first = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-7k', {
      source: vr7k,
    });
    expect(first.capabilities.hevcHdr).toBe(true);
    const stepped = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-7k', {
      source: vr7k,
      decodeCeiling: 51,
    });
    expect(stepped.capabilities.hevcHdr).toBe(false);
  });

  it('keeps canPlayType’s level when MediaCapabilities cannot answer', async () => {
    decodingInfo.mockRejectedValue(new TypeError('unknown configuration'));
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition');
    expect(request.capabilities.maxHevcLevel).toBe(61);
  });

  it('asks each level once per page', async () => {
    decoderUpTo(4096 * 2304);
    await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition');
    const levelCalls = () =>
      decodingInfo.mock.calls.filter(([config]) => config.video.framerate === 30).length;
    const calls = levelCalls();
    await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition');
    expect(levelCalls()).toBe(calls);
  });

  it.each(['decode_error', 'no_first_frame', 'stalled'] as const)(
    'after %s on a 7K frame, claims no level that holds it and converts inside 4K',
    async (reason) => {
      decoderUpTo(8192 * 8192);
      const request = await prepareBrowserPlaybackRequest(
        'edition',
        'presentation',
        'rendition-7k',
        { source: vr7k, directPlayFailed: reason }
      );
      expect(request.directPlayFailed).toEqual({ reason, renditionId: 'rendition-7k' });
      expect(request.capabilities.maxHevcLevel).toBe(51);
      expect(request.capabilities.maxWidth).toBe(4096);
      expect(request.capabilities.maxHeight).toBe(2160);
    }
  );

  it.each([
    ['8K', { ...vr7k, rendition: { ...vr7k.rendition, width: 8192, height: 4096 } }],
    [
      '4K HDR10',
      {
        presentation: flat4k.presentation,
        rendition: {
          ...vr7k.rendition,
          width: 3840,
          height: 2160,
          bitDepth: 10,
          hdrFormat: 'hdr10',
        },
      },
    ],
  ])('limits a re-ask by what failed, not by the reason: HEVC %s', async (_name, source) => {
    decoderUpTo(8192 * 8192);
    vi.stubGlobal('matchMedia', () => ({ matches: true }));
    const reask = async (directPlayFailed: DirectPlayFailureReason, decoderFailed?: boolean) => {
      const { directPlayFailed: told, ...rest } = await prepareBrowserPlaybackRequest(
        'e',
        'p',
        source.rendition.id,
        { source, directPlayFailed, decoderFailed }
      );
      expect(told?.reason).toBe(directPlayFailed);
      return rest;
    };
    const failed = await reask('decode_error');
    expect(failed.capabilities.hevcHdr).toBe(false);
    // Not remembered for the device, and otherwise the same request.
    expect(await reask('stalled_unverified', true)).toEqual(failed);
    // A stall by a weak signal, or the viewer's "Play converted": no decoder failed.
    expect((await reask('stalled_unverified')).capabilities).toMatchObject({
      maxHevcLevel: 61,
      maxWidth: 8192,
      maxHeight: 8192,
      hevcHdr: true,
    });
  });

  it('keeps the level after a failure of another rendition than the probed one', async () => {
    decoderUpTo(8192 * 8192);
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-7k', {
      source: vr7k,
      directPlayFailed: 'decode_error',
      failedRenditionId: 'another-rendition',
    });
    expect(request.capabilities.maxHevcLevel).toBe(61);
  });

  it('drops HEVC after a 720p HEVC frame failed to decode', async () => {
    decoderUpTo(8192 * 8192);
    const small = { ...vr7k, rendition: { ...vr7k.rendition, width: 1280, height: 720 } };
    const request = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-7k', {
      source: small,
      directPlayFailed: 'decode_error',
    });
    expect(request.capabilities.videoCodecs).not.toContain('hevc');
    expect(request.capabilities).not.toHaveProperty('maxHevcLevel');
  });

  it('bounds every frame, a copy too, by a viewer step-down ceiling', async () => {
    decoderUpTo(8192 * 8192);
    const at4k = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-7k', {
      source: vr7k,
      decodeCeiling: 51,
    });
    expect(at4k.capabilities).toMatchObject({
      maxHevcLevel: 51,
      maxWidth: 4096,
      maxHeight: 2160,
      maxH264Level: 52,
    });
    const at1080 = await prepareBrowserPlaybackRequest('edition', 'presentation', 'rendition-7k', {
      source: vr7k,
      decodeCeiling: 41,
    });
    expect(at1080.capabilities).toMatchObject({
      maxHevcLevel: 41,
      maxWidth: 1920,
      maxHeight: 1080,
      maxH264Level: 41,
    });
  });
});

describe('nextDecodeCeiling', () => {
  it('steps below the frame, then below the current ceiling, then stops', () => {
    expect(nextDecodeCeiling({ width: 7260, height: 3630 })).toBe(51);
    expect(nextDecodeCeiling({ width: 3840, height: 2160 })).toBe(41);
    expect(nextDecodeCeiling({ width: 1920, height: 1080 })).toBe(31);
    expect(nextDecodeCeiling(undefined)).toBe(51);
    expect(nextDecodeCeiling({ width: 7260, height: 3630 }, 51)).toBe(41);
    expect(nextDecodeCeiling(undefined, 31)).toBeUndefined();
    expect(nextDecodeCeiling({ width: 640, height: 360 })).toBeUndefined();
  });
});
