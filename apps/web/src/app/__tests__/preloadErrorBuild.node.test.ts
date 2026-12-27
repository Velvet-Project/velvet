// @vitest-environment node
import { mkdtemp, readdir, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
import { build, type Plugin } from 'vite';
import { afterAll, beforeAll, beforeEach, expect, it, vi } from 'vitest';

// Vite turns `import(file).then(use)` into one step, so an error of `use` counts as a file that
// could not load. Only compiled code shows this.
const ENTRY = `
  export { installVitePreloadErrorRecovery } from '/src/app/preloadErrorRecovery.ts';
  export { refreshProblemReportStatus } from '/src/modules/diagnostics/openProblemReport.ts';
  export { observeOfflineAccount } from '/src/modules/user-data/accountState.ts';
  export { VelvetSdkError } from '/src/platform/velvet/velvetSdkError.ts';
  export const loadMissing = () => import('virtual:missing');
`;
interface Built {
  installVitePreloadErrorRecovery: (options: object) => () => void;
  refreshProblemReportStatus: () => Promise<void>;
  observeOfflineAccount: (subject: string) => void;
  VelvetSdkError: new (message: string) => Error;
  loadMissing: () => Promise<unknown>;
}

const request = vi.fn<() => Promise<unknown>>();
const virtual: Plugin = {
  name: 'test-modules',
  enforce: 'pre',
  resolveId(id) {
    if (id === 'virtual:entry' || id === 'virtual:missing') return `\0${id}`;
    return id.endsWith('/problemReportsSdk') ? '\0virtual:sdk' : undefined;
  },
  load(id) {
    if (id === '\0virtual:entry') return ENTRY;
    if (id === '\0virtual:missing') return 'export default 1;';
    if (id === '\0virtual:sdk')
      return 'export const readProblemReportStatus = () => globalThis.testRequest();';
    return undefined;
  },
};

let outDir: string;
let app: Built;
beforeAll(async () => {
  outDir = await mkdtemp(join(tmpdir(), 'velvet-preload-'));
  await build({
    configFile: false,
    root: resolve(import.meta.dirname, '../../..'),
    logLevel: 'error',
    plugins: [virtual],
    build: {
      outDir,
      minify: false,
      copyPublicDir: false,
      modulePreload: { polyfill: false, resolveDependencies: () => [] },
      rollupOptions: {
        input: 'virtual:entry',
        preserveEntrySignatures: 'strict',
        output: { entryFileNames: 'entry.js', chunkFileNames: '[name].js' },
      },
    },
  });
  const missing = (await readdir(outDir)).filter((file) => file.includes('missing'));
  expect(missing).toHaveLength(1);
  await rm(join(outDir, missing[0]));
  const location = new URL('http://localhost/settings');
  vi.stubGlobal('window', Object.assign(new EventTarget(), { location }));
  vi.stubGlobal('testRequest', request);
  app = (await import(/* @vite-ignore */ pathToFileURL(join(outDir, 'entry.js')).href)) as Built;
  app.observeOfflineAccount('account');
}, 60_000);
afterAll(async () => {
  vi.unstubAllGlobals();
  await rm(outDir, { recursive: true, force: true });
});

const reload = vi.fn();
const stored = new Map<string, string>();
beforeEach(() => {
  reload.mockClear();
  request.mockReset();
  stored.clear();
});
const install = () =>
  app.installVitePreloadErrorRecovery({
    reload,
    leaving: () => false,
    storage: {
      getItem: (key: string) => stored.get(key) ?? null,
      setItem: (key: string, value: string) => stored.set(key, value),
    },
  });

it.each([
  ['the server refuses', () => new app.VelvetSdkError('Not found.')],
  // The same kind of error as a file that cannot load, so only the call's shape tells them apart.
  ['the network fails', () => new TypeError('Failed to fetch')],
])('keeps the page and its one reload when %s the problem report status', async (_n, failure) => {
  const cleanup = install();
  request.mockRejectedValue(failure());
  await app.refreshProblemReportStatus();
  expect(request).toHaveBeenCalledTimes(1);
  expect(reload).not.toHaveBeenCalled();
  expect(stored.size).toBe(0);

  // A file that is really missing still reloads, once.
  await app.loadMissing();
  await app.loadMissing();
  expect(reload).toHaveBeenCalledTimes(1);
  cleanup();
});
