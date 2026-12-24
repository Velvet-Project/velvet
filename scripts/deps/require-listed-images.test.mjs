import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { chmodSync, copyFileSync, cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { after, test } from 'node:test';
import { fileURLToPath } from 'node:url';

import { parsePinnedList } from './third-party-images.mjs';

// Runs the real release and bundle scripts (deploy/compose/build-local-images.sh and
// apps/server/scripts/create-offline-bundle.sh) in a scratch repository with Docker stubbed, so
// these tests prove that what they pull or save is exactly a listed image whatever the environment
// says: the static check only reads the scripts' defaults.
const here = dirname(fileURLToPath(import.meta.url));
const root = resolve(here, '../..');
const scratch = mkdtempSync(join(tmpdir(), 'velvet-require-listed-'));
after(() => rmSync(scratch, { recursive: true, force: true }));

const listed = parsePinnedList(readFileSync(join(here, 'third-party-images.txt'), 'utf8')).images;
const listedFor = (name) => listed.find((image) => image.startsWith(`${name}:`));
const postgres = listedFor('postgres');
const valkey = listedFor('valkey/valkey');
const initImage = listedFor('debian');

// The stub Docker logs each call and succeeds, except `image save` (build-local-images.sh then
// needs a real archive), which fails, so a run that got past the check stops there.
const stubDocker = `#!/bin/sh
printf 'docker %s\\n' "$*" >>"$STUB_LOG"
case "$1 $2" in
"image save") exit 1 ;;
esac
exit 0
`;
const stubScan = `#!/bin/sh\nprintf 'scan-images %s\\n' "$*" >>"$STUB_LOG"\n`;
const git = (cwd, ...args) => {
  const result = spawnSync('git', ['-c', 'core.hooksPath=/dev/null', '-c', 'commit.gpgsign=false', ...args], {
    cwd,
    encoding: 'utf8',
    env: { ...process.env, GIT_AUTHOR_NAME: 'test', GIT_AUTHOR_EMAIL: 'test@example.invalid', GIT_COMMITTER_NAME: 'test', GIT_COMMITTER_EMAIL: 'test@example.invalid' },
  });
  assert.equal(result.status, 0, result.stderr);
};

let fixtures = 0;
// repository lays out a committed repository holding what the two scripts read, with the real list
// reader, list and exceptions files and a stubbed release gate, beside a committed velvet-plugins.
function repository() {
  const top = join(scratch, String(fixtures++));
  const dir = join(top, 'velvet');
  const write = (path, contents, mode) => {
    mkdirSync(dirname(join(dir, path)), { recursive: true });
    writeFileSync(join(dir, path), contents);
    if (mode) chmodSync(join(dir, path), mode);
  };
  const copy = (path) => {
    mkdirSync(dirname(join(dir, path)), { recursive: true });
    copyFileSync(join(root, path), join(dir, path));
  };
  for (const path of [
    'deploy/compose/build-local-images.sh',
    'apps/server/scripts/create-offline-bundle.sh',
    'scripts/deps/require-listed-images.sh',
    'scripts/deps/third-party-list.sh',
    'scripts/deps/third-party-images.txt',
  ]) copy(path);
  cpSync(join(here, 'trivyignore'), join(dir, 'scripts/deps/trivyignore'), { recursive: true });
  write('scripts/deps/scan-images.sh', stubScan);
  for (const path of ['apps/server/Dockerfile', 'apps/web/Dockerfile']) write(path, '');
  for (const path of ['compose.yaml', 'compose.offline.yaml', 'compose.rootless.yaml', '.env.example', 'docs/deployment.md']) {
    write(`apps/server/${path}`, '');
  }
  write('.gitignore', 'stub.log\nbin/\ntmp/\nbundle/\n');
  write('bin/docker', stubDocker, 0o755);
  mkdirSync(join(dir, 'tmp'));
  git(dir, 'init', '-q');
  git(dir, 'add', '-A');
  git(dir, 'commit', '-qm', 'fixture');
  const plugins = join(top, 'velvet-plugins');
  mkdirSync(plugins);
  writeFileSync(join(plugins, 'package.json'), '{}');
  git(plugins, 'init', '-q');
  git(plugins, 'add', '-A');
  git(plugins, 'commit', '-qm', 'fixture');
  return dir;
}

function run(dir, script, args, env = {}) {
  const log = join(dir, 'stub.log');
  rmSync(log, { force: true });
  const base = { ...process.env };
  for (const name of ['VELVET_POSTGRES_IMAGE', 'VELVET_VALKEY_IMAGE', 'VELVET_INIT_IMAGE']) delete base[name];
  const result = spawnSync('sh', [script, ...args], {
    cwd: script.startsWith('./scripts/') ? join(dir, 'apps/server') : dir,
    encoding: 'utf8',
    env: {
      ...base,
      PATH: `${join(dir, 'bin')}:${process.env.PATH}`,
      STUB_LOG: log,
      TMPDIR: join(dir, 'tmp'),
      VELVET_TARGET_PLATFORM: 'linux/amd64',
      ...env,
    },
  });
  const calls = existsSync(log) ? readFileSync(log, 'utf8').trim().split('\n') : [];
  return { status: result.status, stderr: result.stderr, calls };
}

const build = (dir, env) => run(dir, 'deploy/compose/build-local-images.sh', [], env);
const bundle = (dir, env) => run(dir, './scripts/create-offline-bundle.sh', ['velvet-server:x', join(dir, 'bundle')], env);

const refused = {
  'a bare tag, as an old .env exported into the shell would set': 'postgres:17-alpine',
  'an unlisted digest': 'postgres:17-alpine@sha256:' + '0'.repeat(64),
  'a tagless digest': 'postgres@' + postgres.split('@')[1],
};

test('the real list names the three service images these scripts default to', () => {
  assert.ok(postgres && valkey && initImage, listed.join(', '));
});

test('build-local-images.sh refuses a service image that is not exactly listed, before it builds or pulls', () => {
  const dir = repository();
  for (const [name, image] of Object.entries(refused)) {
    const result = build(dir, { VELVET_POSTGRES_IMAGE: image });
    assert.equal(result.status, 2, `${name}: ${result.stderr}`);
    assert.match(result.stderr, /require-listed-images: VELVET_POSTGRES_IMAGE is '.*', which is not exactly a reference in scripts\/deps\/third-party-images\.txt/, name);
    assert.match(result.stderr, /nothing was pulled or saved/, name);
    assert.deepEqual(result.calls, [], `${name}: Docker never ran`);
  }
  const init = build(dir, { VELVET_INIT_IMAGE: 'alpine:3.24' });
  assert.equal(init.status, 2, init.stderr);
  assert.match(init.stderr, /VELVET_INIT_IMAGE is 'alpine:3\.24'/);
});

test('build-local-images.sh pulls the listed digests, set or defaulted', () => {
  const dir = repository();
  for (const env of [{}, { VELVET_POSTGRES_IMAGE: postgres, VELVET_VALKEY_IMAGE: valkey, VELVET_INIT_IMAGE: initImage }]) {
    const result = build(dir, env);
    // The stub's `image save` fails: everything up to it ran.
    assert.equal(result.status, 1, result.stderr);
    assert.doesNotMatch(result.stderr, /require-listed-images/);
    const pulls = result.calls.filter((call) => call.startsWith('docker pull '));
    assert.deepEqual(pulls, [postgres, valkey, initImage].map((image) => `docker pull --platform linux/amd64 ${image}`));
  }
});

test('create-offline-bundle.sh refuses a service image that is not exactly listed, before it inspects, tags or saves', () => {
  const dir = repository();
  for (const [name, image] of Object.entries(refused)) {
    const result = bundle(dir, { VELVET_VALKEY_IMAGE: image.replace(/^postgres/, 'valkey/valkey') });
    assert.equal(result.status, 2, `${name}: ${result.stderr}`);
    assert.match(result.stderr, /require-listed-images: VELVET_VALKEY_IMAGE is '.*', which is not exactly a reference/, name);
    assert.deepEqual(result.calls, [], `${name}: Docker never ran`);
  }
});

test('create-offline-bundle.sh saves the listed digests\' tags, set or defaulted', () => {
  const dir = repository();
  for (const env of [{}, { VELVET_POSTGRES_IMAGE: postgres, VELVET_VALKEY_IMAGE: valkey, VELVET_INIT_IMAGE: initImage }]) {
    const result = bundle(dir, env);
    assert.doesNotMatch(result.stderr, /require-listed-images/);
    const tag = (image) => image.replace(/@.*/, '');
    assert.ok(
      result.calls.includes(`docker save --platform linux/amd64 --output ${join(dir, 'bundle')}/images.tar velvet-server:x ${[postgres, valkey, initImage].map(tag).join(' ')}`),
      result.calls.join('\n'),
    );
  }
});

test('require-listed-images.sh refuses a malformed list and bad arguments with exit 2', () => {
  const dir = repository();
  const script = 'scripts/deps/require-listed-images.sh';
  assert.equal(run(dir, script, []).status, 2);
  assert.equal(run(dir, script, ['VELVET_POSTGRES_IMAGE']).status, 2);
  assert.equal(run(dir, script, ['VELVET_POSTGRES_IMAGE', postgres]).status, 0);
  writeFileSync(join(dir, 'scripts/deps/third-party-images.txt'), `${postgres}\npostgres:17-alpine\n`);
  const malformed = run(dir, script, ['VELVET_POSTGRES_IMAGE', postgres]);
  assert.equal(malformed.status, 2);
  assert.match(malformed.stderr, /'postgres:17-alpine' is not name:tag@sha256:<64 hex>; nothing was pulled or saved/);
  rmSync(join(dir, 'scripts/deps/third-party-images.txt'));
  assert.equal(run(dir, script, ['VELVET_POSTGRES_IMAGE', postgres]).status, 2, 'no list');
});

// A listed image must also fill its own role: a listed Valkey in the Postgres variable, or the Web
// development Valkey 7 in the release Valkey variable, is refused; the release images pass.
test('a listed image in the wrong role is refused', () => {
  const guard = (...args) => spawnSync('sh', [join(here, 'require-listed-images.sh'), ...args], { encoding: 'utf8' });
  const valkey8 = listed.find((image) => image.startsWith('valkey/valkey:8-alpine@'));
  const valkey7 = listed.find((image) => image.startsWith('valkey/valkey:7-alpine@'));
  assert.ok(valkey8 && valkey7, 'the list holds both Valkey pins');
  const ok = guard('VELVET_POSTGRES_IMAGE', postgres, 'VELVET_VALKEY_IMAGE', valkey8, 'VELVET_INIT_IMAGE', initImage);
  assert.equal(ok.status, 0, ok.stderr);
  for (const [label, reference] of [
    ['VELVET_POSTGRES_IMAGE', valkey8],
    ['VELVET_VALKEY_IMAGE', valkey7],
    ['VELVET_INIT_IMAGE', postgres],
  ]) {
    const refused = guard(label, reference);
    assert.equal(refused.status, 2, `${label}=${reference}: ${refused.stderr}`);
    assert.match(refused.stderr, /not a .* image/);
  }
  // A label without a role (the hardware conformance Compose check) needs only membership.
  assert.equal(guard('compose-service-image', valkey7).status, 0);
});
