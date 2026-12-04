import { existsSync, readFileSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const required = [
  'apps/server/go.mod',
  'apps/server/api/openapi.yaml',
  'apps/server/Dockerfile',
  'apps/web/package.json',
  'apps/web/Dockerfile',
  'deploy/compose/compose.yaml',
];

for (const path of required) {
  if (!existsSync(resolve(root, path))) throw new Error(`missing monorepo path: ${path}`);
}

for (const retired of ['deploy/rc', 'apps/server/deploy/rc']) {
  if (existsSync(resolve(root, retired))) throw new Error(`the self-hosting stack lives at deploy/compose, not ${retired}`);
}

const buildScript = readFileSync(resolve(root, 'deploy/compose/build-local-images.sh'), 'utf8');
for (const retired of ['VELVET_WEB_REPO', '../velvet-web']) {
  if (buildScript.includes(retired)) throw new Error(`retired cross-repository seam: ${retired}`);
}

// Release paths pin third-party service images and GitHub Actions so a moved tag cannot change a
// release. Every default must name the same tag@digest that compose.yaml pins.
const servicePinPaths = [
  'apps/server/compose.yaml',
  'deploy/compose/compose.yaml',
  'deploy/compose/build-local-images.sh',
  'apps/server/scripts/create-offline-bundle.sh',
  '.github/workflows/release-container.yml',
];
const serviceImages = ['VELVET_POSTGRES_IMAGE', 'VELVET_VALKEY_IMAGE', 'VELVET_INIT_IMAGE'];
const pinnedImage = /^[^@\s:]+(?:\/[^@\s:]+)*:[^@\s/]+@sha256:[a-f0-9]{64}$/;
const servicePins = new Map();
for (const path of servicePinPaths) {
  const text = readFileSync(resolve(root, path), 'utf8');
  const references = [
    ...[...text.matchAll(/\$\{(VELVET_[A-Z]+_IMAGE):-([^}]+)\}/g)].map(([, name, ref]) => [name, ref]),
    ...[...text.matchAll(/^\s+(VELVET_[A-Z]+_IMAGE): (\S+)$/gm)].map(([, name, ref]) => [name, ref]),
  ].filter(([name]) => serviceImages.includes(name));
  for (const name of serviceImages) {
    const found = references.filter(([candidate]) => candidate === name);
    if (found.length === 0) throw new Error(`${path} does not pin ${name}`);
    for (const [, reference] of found) {
      if (!pinnedImage.test(reference)) {
        throw new Error(`${path}: ${name} ${reference} is not pinned as name:tag@sha256:<digest>`);
      }
      const expected = servicePins.get(name) ?? reference;
      servicePins.set(name, expected);
      if (reference !== expected) throw new Error(`${path}: ${name} ${reference} differs from ${expected}`);
    }
  }
}
const releaseWorkflow = readFileSync(resolve(root, '.github/workflows/release-container.yml'), 'utf8');
for (const [line, action] of releaseWorkflow.matchAll(/^\s*(?:-\s+)?uses:\s*(\S+).*$/gm)) {
  if (!/@[a-f0-9]{40}$/.test(action) || !/#\s*v\d+\.\d+\.\d+\s*$/.test(line)) {
    throw new Error(`release workflow action is not pinned by commit with a version comment: ${line.trim()}`);
  }
}
if (/docker pull (?:postgres|valkey|alpine)/.test(releaseWorkflow)) {
  throw new Error('release workflow pulls a service image by a mutable tag');
}

const authors = new Set(
  execFileSync('git', ['log', '--format=%ae', 'HEAD'], { cwd: root, encoding: 'utf8' })
    .trim()
    .split(/\r?\n/)
    .filter(Boolean)
);
// Outside contributors whose pull requests a maintainer landed; each needs a signed CLA.
const contributorAuthors = new Set(['679864+zenjabba@users.noreply.github.com']);
const unexpectedAuthors = [...authors].filter(
  (email) => email !== 'velvet-project@users.noreply.github.com' && !contributorAuthors.has(email)
);
if (!authors.has('velvet-project@users.noreply.github.com') || unexpectedAuthors.length > 0) {
  throw new Error(`unexpected commit identity: ${unexpectedAuthors.join(', ') || [...authors].join(', ')}`);
}

const committers = new Set(
  execFileSync('git', ['log', '--format=%ce', 'HEAD'], { cwd: root, encoding: 'utf8' })
    .trim()
    .split(/\r?\n/)
    .filter(Boolean)
);
if (committers.size !== 1 || !committers.has('velvet-project@users.noreply.github.com')) {
  throw new Error(`unexpected committer identity: ${[...committers].join(', ')}`);
}

const taggers = execFileSync(
  'git',
  ['for-each-ref', '--format=%(taggeremail)', 'refs/tags'],
  { cwd: root, encoding: 'utf8' }
)
  .trim()
  .split(/\r?\n/)
  .map((value) => value.replace(/^<|>$/g, ''))
  .filter(Boolean);
if (taggers.some((email) => email !== 'velvet-project@users.noreply.github.com')) {
  throw new Error(`unexpected tagger identity: ${[...new Set(taggers)].join(', ')}`);
}

const git = (args) => execFileSync('git', args, { cwd: root, encoding: 'utf8', maxBuffer: 1 << 28 });

// Service commits carry no AI attribution; contributors disclose tools as CONTRIBUTING.md asks.
const attribution = /^(co-authored-by|assisted-by|generated-by):|\bgenerated (with|by)\b/im;
for (const record of git(['log', '--format=%H%x00%ae%x00%B%x01', 'HEAD']).split('\x01')) {
  const [commit, email, message] = record.trim().split('\0');
  if (email === 'velvet-project@users.noreply.github.com' && attribution.test(message)) {
    throw new Error(`${commit.slice(0, 12)}: service commit message carries AI attribution or a tool name`);
  }
}

// Design notes, plans and agent transcripts stay out of the repository.
const tracked = git(['ls-files', '-z']).split('\0').filter(Boolean);
const designPath = /(^|\/)(design|\.superpowers|docs\/superpowers)\//;
const designFiles = tracked.filter((path) => designPath.test(path));
if (designFiles.length > 0) throw new Error(`design documents are tracked: ${designFiles.join(', ')}`);

// git grep -E: macOS regex has no \b, so boundaries are spelled out.
const grep = (pattern) => {
  try {
    return git(['grep', '-IlE', pattern, '--', '.', ':!**/package-lock.json', ':!scripts/verify-monorepo.mjs']).trim();
  } catch (error) {
    if (error.status === 1) return '';
    throw error;
  }
};
// Private tailnet host names never appear in tracked files.
const hostFiles = grep(String.raw`[a-z0-9-]\.ts\.net([^a-z0-9.-]|$)`);
if (hostFiles) throw new Error(`a tracked file names a tailnet host:\n${hostFiles}`);

// Container volumes hold customer data; nothing in the repository prunes them.
const pruneFiles = grep(String.raw`(system|volume) prune|prune .*--volumes`);
if (pruneFiles) throw new Error(`a tracked file prunes containers or volumes:\n${pruneFiles}`);

console.log('Monorepo layout, deployment seam, service identity and guardrails are valid.');
