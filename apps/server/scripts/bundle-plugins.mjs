#!/usr/bin/env node
// Builds the plugins that ship inside the server image into bundled-plugins/:
// one .vpkg envelope per plugin plus an index.json in the source index schema,
// recommended packages are offered by first-run setup; optional packages stay unselected. The
// server reads this directory from VELVET_BUNDLED_PLUGINS_DIR as the read-only
// `bundled` plugin source, with no network access.
//
// Packaging, the envelope format and index rendering come from the given
// velvet-plugins checkout, so bundled packages are byte-for-byte what its
// release tooling would build from the same commit.
//
// usage: node scripts/bundle-plugins.mjs <velvet-plugins-dir> [--out DIR]
//          [--min-server-version X.Y.Z] [--released-at RFC3339] [--changelog TEXT]
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const serverRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

// The bundled plugins: velvet-plugins directory and the stable ID it must carry.
const bundled = [
  ['user-data', 'app.velvetproject.user-data'],
  ['metadata-javdb', 'app.velvetproject.metadata.javdb'],
  ['metadata-local-nfo', 'app.velvetproject.metadata.local-nfo'],
  ['metadata-tmdb', 'app.velvetproject.metadata.tmdb'],
  ['metadata-stashbox', 'app.velvetproject.metadata.stashbox'],
  ['metadata-timestamp-trade', 'app.velvetproject.metadata.timestamp-trade'],
  ['metadata-babepedia', 'app.velvetproject.metadata.babepedia'],
  ['metadata-boobpedia', 'app.velvetproject.metadata.boobpedia'],
  ['metadata-whisparr', 'app.velvetproject.metadata.whisparr'],
  ['metadata-whisparr-instance', 'app.velvetproject.metadata.whisparr-instance'],
  ['metadata-omdb', 'app.velvetproject.metadata.omdb'],
  ['metadata-theporndb', 'app.velvetproject.metadata.theporndb'],
];

function fail(message) {
  console.error(`bundle-plugins: ${message}`);
  process.exit(1);
}

function parseArgs(argv) {
  const options = {
    out: path.join(serverRoot, 'bundled-plugins'),
    // The bundle ships with the server it was built for, so any server version qualifies.
    minServerVersion: '0.0.0',
    releasedAt: process.env.SOURCE_DATE_EPOCH
      ? new Date(Number(process.env.SOURCE_DATE_EPOCH) * 1000)
      : new Date(),
    changelog: 'Bundled with Velvet Server.',
  };
  const positionals = [];
  for (let index = 0; index < argv.length; index += 1) {
    const arg = argv[index];
    const flags = {
      '--out': 'out',
      '--min-server-version': 'minServerVersion',
      '--released-at': 'releasedAt',
      '--changelog': 'changelog',
    };
    if (flags[arg]) {
      const value = argv[index + 1];
      if (!value || value.startsWith('--')) fail(`missing value for ${arg}`);
      options[flags[arg]] = value;
      index += 1;
      continue;
    }
    if (arg.startsWith('--')) fail(`unknown argument ${arg}`);
    positionals.push(arg);
  }
  if (positionals.length !== 1) {
    fail(
      'usage: node scripts/bundle-plugins.mjs <velvet-plugins-dir> [--out DIR] [--min-server-version X.Y.Z] [--released-at RFC3339] [--changelog TEXT]'
    );
  }
  options.pluginsRoot = path.resolve(positionals[0]);
  options.out = path.resolve(options.out);
  const releasedAt = new Date(options.releasedAt);
  if (Number.isNaN(releasedAt.getTime())) fail('releasedAt is not a valid time');
  options.releasedAt = releasedAt.toISOString().replace(/\.\d{3}Z$/, 'Z');
  return options;
}

function readJson(file) {
  try {
    return JSON.parse(fs.readFileSync(file, 'utf8'));
  } catch (error) {
    fail(`cannot read ${file}: ${error.message}`);
  }
}

async function importTooling(pluginsRoot) {
  const scripts = path.join(pluginsRoot, 'scripts');
  for (const name of ['plugin-package.mjs', 'envelope.mjs', 'source-index.mjs', 'release-record.mjs']) {
    if (!fs.existsSync(path.join(scripts, name))) {
      fail(`${pluginsRoot} is not a velvet-plugins checkout: scripts/${name} is missing`);
    }
  }
  if (!fs.existsSync(path.join(pluginsRoot, 'node_modules', 'ajv'))) {
    fail(`velvet-plugins dependencies are not installed; run npm ci in ${pluginsRoot}`);
  }
  const load = (name) => import(pathToFileURL(path.join(scripts, name)).href);
  const [packaging, envelope, sourceIndex, releaseRecord] = await Promise.all([
    load('plugin-package.mjs'),
    load('envelope.mjs'),
    load('source-index.mjs'),
    load('release-record.mjs'),
  ]);
  return { ...packaging, ...envelope, ...sourceIndex, ...releaseRecord };
}

// The index entry for one built plugin. Permissions and sensitive-data handling
// mirror the packaged manifest, which the server treats as authoritative, so
// the consent first-run setup shows is exactly what the package asks for.
function indexEntry(tooling, { directory, descriptor, manifest, readme, url, sha256, options }) {
  const metadata = tooling.indexMetadataFromDescriptor(descriptor);
  const review = metadata.review && {
    ...metadata.review,
    sensitiveData: metadata.review.sensitiveData === true || manifest.sensitiveData === true,
  };
  return {
    id: manifest.id,
    name: descriptor.name,
    description: tooling.descriptionFromReadme(readme),
    classification: directory === 'user-data' || directory === 'metadata-javdb' ||
      directory === 'metadata-whisparr' || directory === 'metadata-whisparr-instance' ||
      directory === 'metadata-omdb' || descriptor.classification === 'optional' ? 'optional' : 'recommended',
    permissions: [...new Set(manifest.permissions ?? [])].sort(),
    ...(review ? { review } : {}),
    versions: [
      {
        version: manifest.version,
        minServerVersion: options.minServerVersion,
        url,
        sha256,
        releasedAt: options.releasedAt,
        changelog: options.changelog,
      },
    ],
  };
}

async function main() {
  const options = parseArgs(process.argv.slice(2));
  const tooling = await importTooling(options.pluginsRoot);
  const built = [];
  for (const [directory, expectedId] of bundled) {
    const pluginDir = path.join(options.pluginsRoot, 'plugins', directory);
    for (const name of ['plugin.json', 'manifest.json', 'README.md']) {
      if (!fs.existsSync(path.join(pluginDir, name))) {
        fail(`plugins/${directory}/${name} is missing; ${expectedId} is not ready to bundle`);
      }
    }
    const descriptor = readJson(path.join(pluginDir, 'plugin.json'));
    const manifest = readJson(path.join(pluginDir, 'manifest.json'));
    if (descriptor.id !== expectedId || manifest.id !== expectedId) {
      fail(`plugins/${directory} must declare ${expectedId} in plugin.json and manifest.json`);
    }
    // First-party plugins are versioned 0.0.0 until their first release; the
    // bundle ships with the server it was built for, so that version is fine.
    if (manifest.version !== descriptor.version) {
      fail(`plugins/${directory} manifest and descriptor must agree on a version`);
    }
    let envelope;
    try {
      envelope = tooling.buildPluginEnvelope({ directory, manifest, rootDir: options.pluginsRoot });
    } catch (error) {
      fail(`building plugins/${directory} failed: ${error.message}`);
    }
    const verified = tooling.verifyPackageEnvelope(envelope);
    if (verified.manifest.id !== expectedId || verified.manifest.version !== manifest.version) {
      fail(`plugins/${directory} built a package for a different identity or version`);
    }
    const url = tooling.packageAssetName(directory, manifest.version);
    const sha256 = crypto.createHash('sha256').update(envelope).digest('hex');
    const readme = fs.readFileSync(path.join(pluginDir, 'README.md'), 'utf8');
    built.push({
      url,
      envelope,
      entry: indexEntry(tooling, { directory, descriptor, manifest, readme, url, sha256, options }),
    });
  }
  const index = tooling.renderSourceIndex({
    schemaVersion: '1',
    name: 'Bundled with Velvet',
    plugins: built.map(({ entry }) => entry),
  });

  fs.mkdirSync(options.out, { recursive: true });
  for (const name of fs.readdirSync(options.out)) {
    if (name === 'index.json' || name.endsWith('.vpkg')) fs.rmSync(path.join(options.out, name));
  }
  for (const { url, envelope } of built) {
    fs.writeFileSync(path.join(options.out, url), envelope, { mode: 0o644 });
  }
  // The index goes last: a bundle without it offers nothing.
  fs.writeFileSync(path.join(options.out, 'index.json'), index, { mode: 0o644 });
  console.log(`wrote ${options.out}/index.json with ${built.length} package(s)`);
}

await main();
