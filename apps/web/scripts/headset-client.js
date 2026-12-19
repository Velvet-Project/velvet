// Signs in to a headset route the way the app does and checks what a headset would play.
export const HERESPHERE_PROJECTIONS = Object.freeze(
  new Set([
    'perspective',
    'equirectangular',
    'equirectangular360',
    'fisheye',
    'cubemap',
    'equiangularCubemap',
  ])
);
export const HERESPHERE_STEREO = Object.freeze(new Set(['mono', 'sbs', 'tb']));
export const DEOVR_SCREEN_TYPES = Object.freeze(
  new Set(['flat', 'dome', 'sphere', 'fisheye', 'mkx200', 'rf52'])
);
export const DEOVR_STEREO_MODES = Object.freeze(new Set(['off', 'sbs', 'tb']));

const RANGE = 'bytes=0-1023';
const CONTENT_RANGE = /^bytes 0-\d+\/\d+$/;

export async function runHeadsetCheck({
  baseUrl,
  mode,
  username,
  code,
  maxScenes = 3,
  fetchImpl = fetch,
}) {
  const steps = [];
  const base = String(baseUrl).replace(/\/+$/, '');
  // Strips the code from anything echoed into a step.
  const clean = (text) => String(text).split(code).join('<code>');
  const step = (name, ok, detail = '') => {
    steps.push({ name, ok, detail: clean(detail) });
    return ok;
  };
  const postJson = async (url, body, headers = {}) => {
    const response = await fetchImpl(url, {
      method: 'POST',
      headers: { 'content-type': 'application/json', ...headers },
      body: JSON.stringify(body),
    });
    const json = await response.json().catch(() => null);
    return { response, json };
  };
  const probe = async (url) => {
    const response = await fetchImpl(url, { headers: { range: RANGE } });
    await response.body?.cancel();
    const ranged =
      response.status === 206 && CONTENT_RANGE.test(response.headers.get('content-range') || '');
    // The path carries a live grant: never print it.
    const path = new URL(url).pathname.replace(/\/m\/[^/]+\//, '/m/<grant>/');
    return step('media', ranged, `${response.status} ${path}`);
  };
  // Refuses to send the credential to an origin other than the one under test.
  const sameOrigin = (url) => {
    if (new URL(url).origin === new URL(base).origin) return true;
    return step('video', false, 'scene URL on another origin');
  };
  const run = mode === 'deovr' ? checkDeoVR : checkHereSphere;
  try {
    await run({ base, username, code, maxScenes, step, postJson, probe, sameOrigin, fetchImpl });
  } catch (error) {
    step('error', false, error?.message || String(error));
  }
  return { ok: steps.length > 0 && steps.every((entry) => entry.ok), steps };
}

async function checkHereSphere({
  base,
  username,
  code,
  maxScenes,
  step,
  postJson,
  probe,
  sameOrigin,
}) {
  const auth = await postJson(`${base}/heresphere/auth`, { username, password: code });
  const token = auth.json?.['auth-token'];
  if (!step('auth', auth.json?.access === 1 && Boolean(token), `access ${auth.json?.access}`))
    return;
  const headers = { 'auth-token': token };
  const library = await postJson(`${base}/heresphere`, {}, headers);
  const lists = Array.isArray(library.json?.library) ? library.json.library : [];
  const urls = [...new Set(lists.flatMap((list) => list.list || []))];
  const versioned = library.response.headers.get('heresphere-json-version') === '1';
  if (
    !step('library', versioned && urls.length > 0, `${lists.length} lists, ${urls.length} scenes`)
  )
    return;
  const scan = await postJson(`${base}/heresphere/scan`, {}, headers);
  const scanned = Array.isArray(scan.json?.scanData) ? scan.json.scanData : [];
  const indexed = new Set(urls);
  const unknown = scanned.filter((entry) => !indexed.has(entry.link)).length;
  step(
    'scan',
    scanned.length > 0 && unknown === 0,
    `${scanned.length} entries, ${unknown} not in the library`
  );
  let listed = 0;
  for (const url of urls.slice(0, maxScenes)) {
    if (!sameOrigin(url)) continue;
    const video = await postJson(url, { needsMediaSource: true }, headers);
    const data = video.json || {};
    const framed =
      HERESPHERE_PROJECTIONS.has(data.projection) && HERESPHERE_STEREO.has(data.stereo);
    step(
      'video',
      video.response.ok && framed,
      `${new URL(url).pathname} ${data.projection}/${data.stereo}`
    );
    // The hls entry starts a real stream session: probe only direct media.
    const source = data.media?.find((m) => m.name !== 'hls')?.sources?.[0]?.url;
    if (data.media?.length) listed += 1;
    if (source) await probe(source);
    else if (data.media?.length) step('media', true, 'hls only, not opened');
  }
  if (listed === 0) step('media', false, `no scene in the first ${maxScenes} listed media`);
}

async function checkDeoVR({ base, username, code, maxScenes, step, probe, sameOrigin, fetchImpl }) {
  // DeoVR posts a login form to every JSON route.
  const form = new URLSearchParams({ login: username, password: code }).toString();
  const post = async (url) => {
    const response = await fetchImpl(url, {
      method: 'POST',
      headers: { 'content-type': 'application/x-www-form-urlencoded' },
      body: form,
    });
    return { response, json: await response.json().catch(() => null) };
  };
  const library = await post(`${base}/deovr`);
  const lists = Array.isArray(library.json?.scenes) ? library.json.scenes : [];
  const urls = [
    ...new Set(lists.flatMap((list) => (list.list || []).map((item) => item.video_url))),
  ].filter(Boolean);
  if (
    !step(
      'library',
      library.response.ok && urls.length > 0,
      `${lists.length} lists, ${urls.length} scenes`
    )
  )
    return;
  let listed = 0;
  for (const url of urls.slice(0, maxScenes)) {
    if (!sameOrigin(url)) continue;
    const video = await post(url);
    const data = video.json || {};
    const framed =
      typeof data.is3d === 'boolean' &&
      DEOVR_SCREEN_TYPES.has(data.screenType) &&
      DEOVR_STEREO_MODES.has(data.stereoMode);
    step(
      'video',
      video.response.ok && framed,
      `${new URL(url).pathname} ${data.screenType}/${data.stereoMode}`
    );
    // The hls entry starts a real stream session: probe only direct media.
    const source = data.encodings?.find((e) => e.name !== 'hls')?.videoSources?.[0]?.url;
    if (data.encodings?.length) listed += 1;
    if (source) await probe(source);
    else if (data.encodings?.length) step('media', true, 'hls only, not opened');
  }
  if (listed === 0) step('media', false, `no scene in the first ${maxScenes} listed media`);
}

const USAGE =
  'usage: HEADSET_CODE=<device code> node scripts/headset-client.mjs --url <base> --mode deovr|heresphere --user <name> [--scenes N]';

export function parseHeadsetArgs(argv, env) {
  const value = (flag) => {
    const index = argv.indexOf(flag);
    return index >= 0 ? argv[index + 1] : undefined;
  };
  const baseUrl = value('--url');
  const mode = value('--mode');
  const username = value('--user');
  const code = env.HEADSET_CODE;
  const maxScenes = Number(value('--scenes') || 3);
  if (
    !baseUrl ||
    !username ||
    !code ||
    !['deovr', 'heresphere'].includes(mode) ||
    !(maxScenes > 0)
  ) {
    throw new Error(USAGE);
  }
  return { baseUrl, mode, username, code, maxScenes };
}
