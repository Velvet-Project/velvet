import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  browserToneMapsHdr,
  dolbyVisionCodecString,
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
      source: { ...flat4k, rendition: { ...flat4k.rendition, id: 'rendition-avc-hdr', hdrFormat: 'hdr10' } },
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
    decodingInfo.mockResolvedValue({ supported: true, smooth: false });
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
