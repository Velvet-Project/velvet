import { createHash } from 'node:crypto';

const API_VERSION = 'v1';
const SLUG = /^[a-z][a-z0-9-]{1,31}$/;
const SHA256 = /^[0-9a-f]{64}$/;
export const SUPPORTED_CLIENT_API_VERSIONS = Object.freeze(['v1']);
export const KNOWN_CLIENT_CONTRACTS = Object.freeze(['webxr-player-v1']);

export class ClientPluginUnavailableError extends Error {}
export class ClientPluginIntegrityError extends Error {
  constructor(pluginId, path) {
    super('Client plugin file failed its hash check');
    this.pluginId = pluginId;
    this.path = path;
  }
}

const validFile = (file) =>
  file &&
  typeof file.path === 'string' &&
  SHA256.test(String(file.sha256)) &&
  Number.isInteger(file.size) &&
  file.size >= 0 &&
  typeof file.contentType === 'string' &&
  file.contentType.includes('/');

export function createClientPluginHost({
  baseUrl,
  token,
  fetchImpl = fetch,
  now = Date.now,
  listTtlMs = 2000,
  cacheBytes = 64 * 1024 * 1024,
  timeoutMs = 10_000,
  contractEnabled = () => false,
  logger,
} = {}) {
  const origin = String(baseUrl || '').replace(/\/$/, '');
  if (!origin || !String(token || '').trim()) {
    throw new Error('Client plugin host requires a server URL and the catalog credential');
  }
  // Network failures are reported without the underlying error, which could echo the URL.
  const coreFetch = async (path, accept, what) => {
    try {
      return await fetchImpl(new URL(path, `${origin}/`), {
        headers: {
          Accept: accept,
          Authorization: `Bearer ${token}`,
          'Velvet-API-Version': API_VERSION,
        },
        redirect: 'error',
        signal: AbortSignal.timeout(timeoutMs),
      });
    } catch {
      throw new ClientPluginUnavailableError(`${what} failed (no response)`);
    }
  };

  const toApp = (item) => {
    if (!item || !KNOWN_CLIENT_CONTRACTS.includes(item.contract)) return null;
    if (!SUPPORTED_CLIENT_API_VERSIONS.includes(item.apiVersion) || !SLUG.test(String(item.slug))) {
      return null;
    }
    if (!contractEnabled(item.contract) || !Array.isArray(item.files)) return null;
    if (!item.files.every(validFile)) return null;
    const files = new Map(item.files.map((file) => [file.path, { ...file }]));
    if (!files.has(item.entry)) return null;
    const { id, name, version, slug, contract, apiVersion, entry } = item;
    return { id, name, version, slug, contract, apiVersion, entry, files };
  };

  let listed = null;
  let listing = null;
  const load = async () => {
    const response = await coreFetch(
      '/api/v1/client-plugins',
      'application/json',
      'Client plugin list'
    );
    if (!response.ok) {
      throw new ClientPluginUnavailableError(`Client plugin list failed (${response.status})`);
    }
    let body;
    try {
      body = await response.json();
    } catch {
      throw new ClientPluginUnavailableError('Client plugin list was not valid JSON');
    }
    const apps = [];
    for (const item of Array.isArray(body?.items) ? body.items : []) {
      const app = toApp(item);
      if (!app || apps.some((other) => other.slug === app.slug)) {
        logger?.warn?.('Client plugin not served', { plugin: String(item?.id ?? '') });
        continue;
      }
      apps.push(app);
    }
    return apps;
  };
  const apps = async () => {
    if (listed && now() - listed.at < listTtlMs) return listed.apps;
    const startedAt = now();
    listing ??= load()
      .then((result) => {
        listed = { at: startedAt, apps: result };
        return result;
      })
      .finally(() => {
        listing = null;
      });
    return listing;
  };
  const findBySlug = async (slug) => (await apps()).find((app) => app.slug === slug) ?? null;

  // Bytes by SHA-256; Map order is recency, oldest first.
  const cache = new Map();
  let cachedBytes = 0;
  const inflight = new Map();
  const remember = (sha, bytes) => {
    if (bytes.length > cacheBytes || cache.has(sha)) return;
    cache.set(sha, bytes);
    cachedBytes += bytes.length;
    for (const [key, value] of cache) {
      if (cachedBytes <= cacheBytes) break;
      cache.delete(key);
      cachedBytes -= value.length;
    }
  };
  const fetchFile = async (app, entry) => {
    const response = await coreFetch(
      `/api/v1/client-plugins/${encodeURIComponent(app.id)}/files/${entry.sha256}`,
      '*/*',
      'Client plugin file'
    );
    if (!response.ok) {
      throw new ClientPluginUnavailableError(`Client plugin file failed (${response.status})`);
    }
    let bytes;
    try {
      bytes = Buffer.from(await response.arrayBuffer());
    } catch {
      throw new ClientPluginUnavailableError('Client plugin file failed (no body)');
    }
    const digest = createHash('sha256').update(bytes).digest('hex');
    if (bytes.length !== entry.size || digest !== entry.sha256) {
      logger?.error?.('Client plugin file failed its hash check', {
        plugin: app.id,
        path: entry.path,
      });
      throw new ClientPluginIntegrityError(app.id, entry.path);
    }
    remember(entry.sha256, bytes);
    return bytes;
  };
  const file = async (app, entry) => {
    const hit = cache.get(entry.sha256);
    if (hit) {
      cache.delete(entry.sha256);
      cache.set(entry.sha256, hit);
      return hit;
    }
    if (!inflight.has(entry.sha256)) {
      inflight.set(
        entry.sha256,
        fetchFile(app, entry).finally(() => inflight.delete(entry.sha256))
      );
    }
    return inflight.get(entry.sha256);
  };

  return { apps, findBySlug, file };
}
