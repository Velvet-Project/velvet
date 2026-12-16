import { localeDeltaPlugin } from './src/config/viteLocaleDelta';
import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';
import babel from '@rolldown/plugin-babel';
import { precompress } from './src/config/vitePrecompress';
import { lingui } from '@lingui/vite-plugin';
import { manualChunkGroups } from './src/config/viteManualChunks';
import { appShellPreloadPlugin } from './src/config/viteAppShellPreload';
import { klingonAvailabilityPlugin } from './src/config/viteKlingonAvailability';

import { existsSync, readFileSync } from 'fs';
// The release tag (image builds pass it in); everything else is a dev build.
const APP_VERSION = process.env.VELVET_APP_VERSION || 'dev';
// The commit for image builds, else new per build or dev-server start, so persisted query caches never outlive the code that wrote them.
const BUILD_ID = process.env.VELVET_WEB_BUILD_ID || new Date().toISOString();
const HTTPS_KEY_PATH = process.env.HTTPS_KEY_PATH || './.certs/stash-local.key';
const HTTPS_CERT_PATH = process.env.HTTPS_CERT_PATH || './.certs/stash-local.crt';
const devHttps =
  existsSync(HTTPS_KEY_PATH) && existsSync(HTTPS_CERT_PATH)
    ? {
        key: readFileSync(HTTPS_KEY_PATH),
        cert: readFileSync(HTTPS_CERT_PATH),
      }
    : undefined;

// https://vite.dev/config/
export default defineConfig({
  plugins: [
    react(),
    // plugin-react 6 no longer runs Babel; the Lingui macro needs it.
    babel({ plugins: ['@lingui/babel-plugin-lingui-macro'] }),
    localeDeltaPlugin(),
    lingui(),
    klingonAvailabilityPlugin(),
    // Keep the classic script parser-blocking for first-layout direction and
    // headset viewport. The production URL changes only when its bytes do.
    {
      name: 'velvet-entry-asset',
      apply: 'build',
      buildStart() {
        this.emitFile({
          type: 'asset',
          name: 'velvet-entry.js',
          source: readFileSync('public/velvet-entry.js'),
        });
      },
      transformIndexHtml: {
        order: 'post',
        handler(html, { bundle }) {
          const entry = Object.values(bundle ?? {}).find(
            (file) => file.type === 'asset' && file.names.includes('velvet-entry.js')
          );
          if (!entry) throw new Error('Missing Velvet entry script');
          return html.replace('src="/velvet-entry.js"', `src="/${entry.fileName}"`);
        },
      },
    },
    appShellPreloadPlugin(),
    {
      name: 'velvet-release',
      transformIndexHtml: () => [
        { tag: 'meta', attrs: { name: 'velvet-version', content: APP_VERSION } },
        { tag: 'meta', attrs: { name: 'velvet-build', content: BUILD_ID } },
      ],
    },
    // Generate gzip and brotli assets for production
    precompress(),
  ],
  build: {
    license: { fileName: 'licenses.txt' },
    // dist/.vite/manifest.json feeds scripts/perf/bundle-budget.mjs (route chunk groups).
    // Dot-directories are not served by the static middleware.
    manifest: true,
    rolldownOptions: {
      output: {
        // Preload lists repeat these URLs. The manifest keeps each entry's source name.
        chunkFileNames: (chunk) =>
          chunk.isDynamicEntry ? 'assets/d-[hash].js' : 'assets/c-[hash].js',
        codeSplitting: { groups: manualChunkGroups },
      },
    },
  },
  server: {
    https: devHttps,
    proxy: {
      '/api': 'http://localhost:3000',
      '/branding': 'http://localhost:3000',
      '/graphql': 'http://localhost:3000',
      '/media': {
        target: 'https://localhost:3443',
        secure: false,
        changeOrigin: true,
      },
      '/auth': 'http://localhost:3000',
      '/deovr': 'http://localhost:3000',
      '/heresphere': 'http://localhost:3000',
      '/slr-api': 'http://localhost:3000',
      '/drive-api': 'http://localhost:3000',
    },
  },
});
