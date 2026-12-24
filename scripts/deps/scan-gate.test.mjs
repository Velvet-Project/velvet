import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { chmodSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { after, test } from 'node:test';
import { fileURLToPath } from 'node:url';

// Runs the release gate's own scripts (scan-images.sh, trivy-scan.sh and the list reader they
// share) in a scratch copy of scripts/deps, with Trivy, Docker and the exceptions checker stubbed,
// so these tests prove the exit codes and the arguments Trivy gets rather than the scripts' text.
// Neither `make scan-images` nor the release workflow runs these tests: the scripts must refuse a
// bad list themselves.
const here = dirname(fileURLToPath(import.meta.url));
const root = resolve(here, '../..');
const scratch = mkdtempSync(join(tmpdir(), 'velvet-scan-gate-'));
after(() => rmSync(scratch, { recursive: true, force: true }));

const digest = (c) => '@sha256:' + c.repeat(64);
const postgres = 'postgres:17-alpine' + digest('a');
const valkey = 'valkey/valkey:8-alpine' + digest('b');
const alpine = 'alpine:3.24' + digest('c');
const empty = 'vulnerabilities: []\n';
const exceptions = { postgres: empty, 'valkey/valkey': empty, alpine: empty };

// The stub Trivy logs each call; a scan whose arguments contain STUB_FIND finds something (Trivy's
// exit 2 under --exit-code 2), one containing STUB_BREAK fails to scan, and STUB_VERSION is the
// exit status of `trivy --version` (the pinned release could not be fetched).
const stubTrivy = `#!/bin/sh
printf '%s\\n' "$*" >>"$STUB_LOG"
case " $* " in
*" --version "*) exit "\${STUB_VERSION:-0}" ;;
*" --download-db-only "*) exit 0 ;;
esac
case "$*" in
*"\${STUB_FIND:-//}"*) exit 2 ;;
*"\${STUB_BREAK:-//}"*) exit 1 ;;
esac
exit 0
`;
const stubLogger = (name, status) => `#!/bin/sh\nprintf '${name} %s\\n' "$*" >>"$STUB_LOG"\nexit ${status}\n`;

let fixtures = 0;
// gateRoot lays out a repository holding only what the gate reads. list null leaves it out; an
// exceptions value of null leaves that image's file out.
function gateRoot({ list, files = exceptions, real = false }) {
  const dir = join(scratch, String(fixtures++));
  const deps = join(dir, 'scripts/deps');
  mkdirSync(join(deps, 'renovate'), { recursive: true });
  mkdirSync(join(dir, 'bin'));
  for (const file of ['scan-images.sh', 'trivy-scan.sh', 'common.sh', 'third-party-list.sh']) {
    copyFileSync(join(here, file), join(deps, file));
  }
  // common.sh names the tools image by a hash of these.
  for (const file of ['Dockerfile', 'renovate/package.json', 'renovate/package-lock.json']) writeFileSync(join(deps, file), '');
  writeFileSync(join(dir, 'scripts/trivy.sh'), stubTrivy);
  writeFileSync(join(deps, 'check-trivy-ignores.sh'), stubLogger('check-trivy-ignores', 0));
  writeFileSync(join(dir, 'bin/docker'), stubLogger('docker', 1));
  chmodSync(join(dir, 'bin/docker'), 0o755);
  if (real) {
    copyFileSync(join(here, 'third-party-images.txt'), join(deps, 'third-party-images.txt'));
    spawnSync('cp', ['-R', join(here, 'trivyignore'), deps]);
  } else {
    if (list !== null) writeFileSync(join(deps, 'third-party-images.txt'), list);
    for (const [repository, contents] of Object.entries(files)) {
      if (contents === null) continue;
      mkdirSync(dirname(join(deps, 'trivyignore', repository)), { recursive: true });
      writeFileSync(join(deps, 'trivyignore', `${repository}.yaml`), contents);
    }
  }
  return dir;
}

function run(dir, script, args, env = {}) {
  const log = join(dir, 'stub.log');
  const result = spawnSync('sh', [join(dir, 'scripts/deps', script), ...args], {
    cwd: dir,
    encoding: 'utf8',
    env: {
      ...process.env,
      PATH: `${join(dir, 'bin')}:${process.env.PATH}`,
      STUB_LOG: log,
      VELVET_SCAN_EXCEPTIONS_CHECKED: '1',
      VELVET_SCAN_DIRECT: '',
      ...env,
    },
  });
  const calls = existsSync(log) ? readFileSync(log, 'utf8').trim().split('\n') : [];
  return { status: result.status, stderr: result.stderr, stdout: result.stdout, calls };
}

// scans lists [image, ignorefile] for each third-party image Trivy was asked to scan.
const scans = (calls) =>
  calls
    .filter((call) => call.includes('--image-src remote'))
    .map((call) => [call.match(/--platform \S+ (\S+)/)?.[1], call.match(/--ignorefile (\S+)/)?.[1]]);

const good = `# a comment\n\n${postgres}  # major 17\n${valkey}\n${alpine}\n`;

test('a list the gate cannot trust stops both scripts with exit 2 before Trivy or Docker runs', () => {
  const cases = {
    'a moving tag': `${postgres}\npostgres:17-alpine\n`,
    'a short digest': 'postgres:17-alpine@sha256:abc\n',
    'two references on a line': `${postgres} ${valkey}\n`,
    'a glob': `${postgres}\npostgres:*\n`,
    'an uppercase digest': 'alpine:3.24@sha256:' + 'C'.repeat(64) + '\n',
    'a reference listed twice': `${postgres}\n${postgres}\n`,
    // The bundle loads images by tag, and the deps tests' checker refuses this line too.
    'a digest without a tag': `${postgres}\nalpine${digest('c')}\n`,
    'only comments': '# nothing\n\n',
    'an empty file': '',
    'no list at all': null,
  };
  for (const [name, list] of Object.entries(cases)) {
    for (const [script, args] of [
      ['trivy-scan.sh', ['third-party']],
      ['scan-images.sh', ['--third-party']],
      ['scan-images.sh', ['velvet-server:x', 'velvet-web:x']],
    ]) {
      const result = run(gateRoot({ list }), script, args);
      assert.equal(result.status, 2, `${name}, ${script} ${args.join(' ')}: ${result.stderr}`);
      assert.match(result.stderr, /nothing was scanned/, name);
      assert.deepEqual(result.calls, [], `${name}, ${script}: nothing else ran`);
    }
  }
});

test('a listed image without its own exceptions file stops the gate with exit 2', () => {
  const result = run(gateRoot({ list: good, files: { ...exceptions, alpine: null } }), 'trivy-scan.sh', ['third-party']);
  assert.equal(result.status, 2, result.stderr);
  assert.match(result.stderr, /alpine:3\.24@sha256:c+ has no exceptions file scripts\/deps\/trivyignore\/alpine\.yaml/);
  assert.deepEqual(result.calls, []);
});

test('the list reader takes comments, CRLF line ends and a missing final newline', () => {
  const list = `${postgres}\r\n${valkey}  # major 8\n${alpine}`;
  const result = run(gateRoot({ list }), 'trivy-scan.sh', ['third-party']);
  assert.equal(result.status, 0, result.stderr);
  assert.deepEqual(
    scans(result.calls).map(([image]) => image),
    [postgres, valkey, alpine],
  );
});

test('the third-party loop passes on clean scans, fails on a finding and does not pass a scan that broke', () => {
  const clean = run(gateRoot({ list: good }), 'trivy-scan.sh', ['third-party']);
  assert.equal(clean.status, 0, clean.stderr);
  assert.match(clean.stdout, /passed: no fixable HIGH or CRITICAL/);
  assert.equal(scans(clean.calls).length, 3, 'every listed image is scanned');
  for (const call of clean.calls.filter((line) => line.includes('--image-src remote'))) {
    assert.match(call, /--platform linux\/amd64 /, 'the default platform');
    assert.match(call, /--ignore-unfixed --severity HIGH,CRITICAL --exit-code 2/);
  }

  const found = run(gateRoot({ list: good }), 'trivy-scan.sh', ['third-party'], { STUB_FIND: 'valkey/valkey:8' });
  assert.equal(found.status, 1, found.stderr);
  assert.match(found.stderr, /FAILED: fixable HIGH or CRITICAL vulnerabilities in:\n {2}- third-party image valkey\/valkey:8-alpine/);
  assert.equal(scans(found.calls).length, 3, 'a finding does not stop the other scans');

  const broken = run(gateRoot({ list: good }), 'trivy-scan.sh', ['third-party'], { STUB_FIND: 'valkey', STUB_BREAK: 'alpine:' });
  assert.equal(broken.status, 3, 'a target that could not be scanned outranks a finding');
  assert.match(broken.stderr, /DID NOT RUN for:\n {2}- third-party image alpine:3\.24\S* \(linux\/amd64\) \(Trivy exit 1\)/);

  const noTrivy = run(gateRoot({ list: good }), 'trivy-scan.sh', ['third-party'], { STUB_VERSION: '1' });
  assert.equal(noTrivy.status, 3);
  assert.equal(scans(noTrivy.calls).length, 0);

  const arm = run(gateRoot({ list: good }), 'trivy-scan.sh', ['third-party'], { VELVET_SCAN_PLATFORM: 'linux/arm64' });
  assert.ok(arm.calls.filter((line) => line.includes('--image-src remote')).every((line) => line.includes('--platform linux/arm64 ')));
});

test('each third-party image is scanned with only its own exceptions file', () => {
  const result = run(gateRoot({ list: good }), 'trivy-scan.sh', ['third-party']);
  assert.deepEqual(scans(result.calls), [
    [postgres, 'scripts/deps/trivyignore/postgres.yaml'],
    [valkey, 'scripts/deps/trivyignore/valkey/valkey.yaml'],
    [alpine, 'scripts/deps/trivyignore/alpine.yaml'],
  ]);
});

test('the real list passes no Postgres exception to the Valkey or data-init scans', () => {
  const result = run(gateRoot({ real: true }), 'trivy-scan.sh', ['third-party']);
  assert.equal(result.status, 0, result.stderr);
  const postgresIds = new Set(readFileSync(join(here, 'trivyignore/postgres.yaml'), 'utf8').match(/CVE-\d+-\d+/g));
  assert.ok(postgresIds.size > 0, 'the Postgres file has exceptions to leak');
  const scanned = scans(result.calls);
  assert.ok(scanned.some(([image]) => image.startsWith('postgres:')));
  for (const [image, ignorefile] of scanned) {
    const repository = image.replace(/@.*/, '').replace(/:[^/]*$/, '');
    assert.equal(ignorefile, `scripts/deps/trivyignore/${repository}.yaml`, image);
    if (repository === 'postgres') continue;
    // A CVE in both images is allowed only with this file's own statement, not a copied Postgres one.
    const text = readFileSync(join(root, ignorefile), 'utf8');
    const copied = (text.match(/CVE-\d+-\d+|GHSA-[\w-]+/g) ?? []).filter((id) => {
      if (!postgresIds.has(id)) return false;
      const entry = text.slice(text.indexOf(`id: ${id}`)).split(/\n  - id: /)[0];
      return /Postgres/i.test(entry);
    });
    assert.deepEqual(copied, [], `${image} gets none of Postgres's exceptions`);
  }
});

test('scan-images.sh checks every listed image\'s exceptions file before it scans', () => {
  const result = run(gateRoot({ list: `${good}valkey/valkey:7-alpine${digest('d')}\n` }), 'scan-images.sh', ['--third-party'], {
    VELVET_SCAN_DIRECT: '1',
    VELVET_SCAN_EXCEPTIONS_CHECKED: '',
  });
  assert.equal(result.status, 0, result.stderr);
  assert.equal(
    result.calls[0],
    'check-trivy-ignores apps/server/.trivyignore.yaml apps/web/.trivyignore.yaml ' +
      'scripts/deps/trivyignore/alpine.yaml scripts/deps/trivyignore/postgres.yaml scripts/deps/trivyignore/valkey/valkey.yaml',
    'each file once, the two Valkey tags sharing theirs',
  );
  assert.equal(scans(result.calls).length, 4);
});

// The image and archive runs (what build-local-images.sh and the release workflow call) scan the
// list too, for the platform they ship, before anything is pulled, pinned or bundled.
test('the release paths scan for the platform they ship before they pull or bundle', () => {
  const build = readFileSync(join(root, 'deploy/compose/build-local-images.sh'), 'utf8');
  const scanAt = build.indexOf('VELVET_SCAN_PLATFORM="$TARGET_PLATFORM" sh "$REPO_ROOT/scripts/deps/scan-images.sh" "$SERVER_TAG" "$WEB_TAG"');
  assert.ok(scanAt > 0, 'build-local-images.sh scans for the platform it builds');
  assert.ok(scanAt < build.indexOf('docker pull'), 'before it pulls the third-party images');
  assert.ok(scanAt < build.indexOf('> "$SCRIPT_DIR/release.env"'), 'before it writes the release pins');
  const release = readFileSync(join(root, '.github/workflows/release-container.yml'), 'utf8');
  const releaseScan = release.indexOf('VELVET_SCAN_PLATFORM="linux/$(docker version --format \'{{.Server.Arch}}\')" \\\n' +
    '          VELVET_SCAN_DIRECT=1 sh ../../scripts/deps/scan-images.sh --archives');
  assert.ok(releaseScan > 0, 'the release workflow scans for its runner\'s platform');
  assert.ok(releaseScan < release.indexOf('docker pull "$VELVET_POSTGRES_IMAGE"'), 'before it pulls the service images');
  assert.ok(releaseScan < release.indexOf('create-offline-bundle.sh'), 'before it bundles them');
  // Each step that pulls the service images runs the listed-image guard before its first pull.
  const pullSteps = release.split(/\n      - /).filter((step) => step.includes('docker pull "$VELVET_POSTGRES_IMAGE"'));
  assert.ok(pullSteps.length >= 2, 'both release jobs pull the service images');
  for (const step of pullSteps) {
    const guard = step.indexOf('require-listed-images.sh');
    assert.ok(guard > 0 && guard < step.indexOf('docker pull'), 'the pull step guards the images before it pulls them');
  }
  const conformance = readFileSync(join(root, '.github/workflows/transcode-hardware-conformance.yml'), 'utf8');
  const guardAt = conformance.indexOf('require-listed-images.sh compose-service-image');
  assert.ok(guardAt > 0 && guardAt < conformance.indexOf('up -d'), 'hardware conformance guards Compose images before up');
});

// Every mode but rootfs (one unpacked tree) scans the list: run the images and archives modes too.
test('the image and archive runs scan the third-party images as well as ours', () => {
  const dir = gateRoot({ list: good });
  // `docker image save` tarballs, as far as trivy-scan.sh looks: a manifest.json at the top.
  writeFileSync(join(dir, 'manifest.json'), '[]');
  for (const archive of ['server.tar', 'web.tar']) spawnSync('tar', ['-cf', archive, 'manifest.json'], { cwd: dir });
  for (const mode of ['images', 'archives']) {
    const args = mode === 'images' ? ['images', 'velvet-server:x', 'velvet-web:x'] : ['archives', 'server.tar', 'web.tar'];
    const result = run(dir, 'trivy-scan.sh', args);
    assert.equal(result.status, 0, `${mode}: ${result.stderr}`);
    assert.equal(scans(result.calls).length, 3, mode);
    rmSync(join(dir, 'stub.log'), { force: true });
  }
  const rootfs = run(dir, 'trivy-scan.sh', ['rootfs', dir]);
  assert.equal(rootfs.status, 0, rootfs.stderr);
  assert.equal(scans(rootfs.calls).length, 0, 'rootfs scans one unpacked tree');
});
