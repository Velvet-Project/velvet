import { staticClosure } from './bundle-budget-lib.mjs';
// Inspect the artifacts as served. A successful compressor exit alone doesn't guarantee both encodings.
import { readFileSync, readdirSync, statSync } from 'node:fs';
import { brotliDecompressSync, gunzipSync } from 'node:zlib';
import { join } from 'node:path';

const dir = process.argv[2] ?? 'dist';
const entry = readFileSync(join(dir, 'index.html'), 'utf8').match(
  /<script src="\/(assets\/velvet-entry-[\w-]{8,}\.js)"/
)?.[1];
if (!entry || !readFileSync(join(dir, entry)).equals(readFileSync(join(dir, 'velvet-entry.js'))))
  throw new Error('Missing or stale fingerprinted entry script');

let checked = 0;
for (const file of readdirSync(dir, { recursive: true })) {
  if (!/\.(js|css|html|json|svg)$/.test(file)) continue;
  const path = join(dir, file);
  const original = readFileSync(path);
  if (original.length < 256) continue;
  for (const [ext, decode] of [
    ['br', brotliDecompressSync],
    ['gz', gunzipSync],
  ]) {
    if (!decode(readFileSync(path + '.' + ext)).equals(original))
      throw new Error('Invalid ' + ext + ' representation for ' + file);
  }
  checked++;
}
if (!checked) throw new Error('No assets to verify');
console.log('Verified Brotli and gzip for', checked, 'assets');

// Count shared modules only once. Below-threshold files ship uncompressed.
const manifest = JSON.parse(readFileSync(join(dir, '.vite/manifest.json'), 'utf8'));
const files = new Set();
for (const root of ['index.html', 'src/app/App.tsx', 'src/app/pages/Homepage.tsx']) {
  if (!manifest[root]) throw new Error('Missing startup module ' + root);
  for (const file of staticClosure(manifest, root)) if (file.endsWith('.js')) files.add(file);
}
for (const key of [
  'src/utils/contentCategory.ts',
  'src/components/QuickSettingsPanel.tsx',
  'src/components/MobileMoreSheet.tsx',
]) {
  if (!manifest[key] || files.has(manifest[key].file))
    throw new Error('Expected an on-demand Home module: ' + key);
}
let bytes = 0;
for (const file of files) {
  const path = join(dir, file);
  const size = statSync(path).size;
  bytes += size < 256 ? size : statSync(path + '.br').size;
}
console.log('Home static JS (Brotli or original):', bytes, 'bytes across', files.size, 'files');
