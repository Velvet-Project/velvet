import assert from 'node:assert/strict';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { after, test } from 'node:test';
import { fileURLToPath } from 'node:url';

import {
  checkedFiles,
  ciToolImages,
  compareImages,
  discoverComposeFiles,
  dockerfileBases,
  exceptionFileProblems,
  excludedComposeFiles,
  fileReferences,
  isBase,
  looksLikeImage,
  majorOf,
  parsePinnedList,
  thirdPartyImageProblems,
} from './third-party-images.mjs';

// The release vulnerability gate scans the third-party images the releases ship from one pinned
// list (third-party-images.txt). These tests hold that list to what the shipped Compose files,
// their example env files, the bundle and release scripts and the release workflow actually
// reference, so an image cannot be added, re-tagged or re-pinned anywhere without the list, and so
// the scan, following.
const here = dirname(fileURLToPath(import.meta.url));
const root = resolve(here, '../..');
const read = (path) => readFileSync(resolve(here, path), 'utf8');
const digest = (c) => '@sha256:' + c.repeat(64);
const postgres = 'postgres:17-alpine' + digest('a');
const valkey = 'valkey/valkey:8-alpine' + digest('b');
const scratch = mkdtempSync(join(tmpdir(), 'velvet-third-party-'));
after(() => rmSync(scratch, { recursive: true, force: true }));

// problemsFor runs one file through the check against a list holding only Postgres: what it names
// that is not that Postgres, or that cannot be resolved, is a problem (and the file need not name
// Postgres).
function problemsFor(text, kind, file = `fixture.${kind}`) {
  const { images, problems } = fileReferences(text, { kind, file });
  const compared = compareImages([postgres], new Map(images.map((image) => [image, new Set([file])])));
  return [...problems, ...compared.filter((line) => !line.endsWith('nothing references it; remove it'))];
}

test('the pinned list matches every third-party image the releases reference', () => {
  assert.deepEqual(thirdPartyImageProblems(root), []);
  const listed = parsePinnedList(read('third-party-images.txt')).images;
  for (const name of ['postgres:17-trixie@', 'valkey/valkey:', 'debian:13-slim@']) {
    assert.ok(listed.some((image) => image.startsWith(name)), `${name} is listed`);
  }
});

test('the list takes tag-and-digest references, once each, with their recorded major version', () => {
  const { images, entries, problems } = parsePinnedList(`# a comment\n\n${postgres}  # major 17\n${valkey} # major 8\n`);
  assert.deepEqual(images, [postgres, valkey]);
  assert.deepEqual(entries.map((entry) => entry.major), ['17', '8']);
  assert.deepEqual(problems, []);
  const bad = {
    'a moving tag': 'postgres:17-alpine # major 17',
    'a digest without a tag': 'postgres' + digest('a') + ' # major 17',
    'a short digest': 'postgres:17-alpine@sha256:abc # major 17',
    'no recorded major': postgres,
    'a major bump': 'postgres:18-alpine' + digest('a') + ' # major 17',
    'a recorded major the tag lacks': 'alpine:3.24' + digest('c') + ' # major 4',
  };
  for (const [name, line] of Object.entries(bad)) {
    assert.equal(parsePinnedList(line + '\n').problems.length, 1, name);
  }
  assert.match(parsePinnedList(bad['a major bump']).problems[0], /major 18 but the list records major 17/);
  assert.equal(parsePinnedList(`${postgres} # major 17\n${postgres} # major 17\n`).problems.length, 1, 'a duplicate');
});

test('the list records each listed image\'s major version, and a bump must change it', () => {
  for (const { image, major } of parsePinnedList(read('third-party-images.txt')).entries) {
    if (major === 'base') continue;
    assert.equal(image.split('/').at(-1).match(/:(\d+)/)[1], major, image);
  }
});

test('velvet-base is listed with `# base`, read from the Dockerfile, and only it takes the marker', () => {
  const base = 'ghcr.io/velvet-project/velvet-base:2026.12.01' + digest('d');
  const { entries, problems } = parsePinnedList(`${base}  # base\n`);
  assert.deepEqual(problems, []);
  assert.deepEqual(entries, [{ image: base, major: 'base' }]);
  assert.equal(parsePinnedList(`${base}  # major 2026\n`).problems.length, 1, 'a base with a major');
  assert.equal(parsePinnedList(`${postgres}  # base\n`).problems.length, 1, 'another image marked base');
  assert.deepEqual(
    dockerfileBases(`FROM golang:1.27 AS build\nFROM ${base} AS velvet-base\nfrom --platform=$BUILDPLATFORM ${base}\nFROM velvet-base AS runtime\n`),
    [base, base],
  );
  // Unlike our other images, a reference to it elsewhere must be listed too.
  assert.ok(isBase(base) && !isBase('ghcr.io/velvet-project/velvet-server:v1'));
  const problems2 = problemsFor(`    container: ${base}\n`, 'workflow');
  assert.ok(problems2.some((line) => line.startsWith(`${base} (`) && /not in/.test(line)), JSON.stringify(problems2));
  const listed = parsePinnedList(read('third-party-images.txt')).entries.filter((entry) => entry.major === 'base');
  assert.equal(listed.length, 1, 'one velvet-base in the list');
  assert.deepEqual(dockerfileBases(readFileSync(join(root, 'apps/server/Dockerfile'), 'utf8')), [listed[0].image]);
});

test('the major version is read from the tag, never from a registry host\'s port', () => {
  assert.equal(majorOf('registry.example:5000/team/postgres:17-alpine' + digest('a')), '17');
  assert.equal(majorOf('registry.example:5000/postgres'), undefined);
  assert.equal(majorOf('alpine:3.24' + digest('c')), '3');
  assert.equal(majorOf('valkey/valkey:8-alpine'), '8');
});

// The reference shapes a release could name an image by: each must reach the list.
test('every reference shape names an image the list must hold', () => {
  // The exact reference, so a misread word (redis:7' with its closing quote) does not pass.
  const unlisted = (problems, image) => problems.some((line) => line.startsWith(`${image} (`) && /not in|not pinned/.test(line));
  const cases = {
    'docker pull': ['script', 'docker pull node:26-alpine', 'node:26-alpine'],
    'docker image pull': ['script', 'docker image pull --platform linux/amd64 node:26-alpine', 'node:26-alpine'],
    'docker run after options': ['script', 'docker run --rm -v "$PWD:/w" --entrypoint /bin/sh -e A=b alpine:3.22 -c true', 'alpine:3.22'],
    'docker run with a short-flag cluster': ['script', 'docker run -it --network=none busybox:1.36 sh', 'busybox:1.36'],
    'docker create': ['script', 'docker create --name x redis:7', 'redis:7'],
    'docker container run': ['script', 'docker container run --rm redis:7', 'redis:7'],
    'docker run in a trap': ['workflow', `      - run: trap 'docker run --rm -v "$PWD:/w" alpine:3.24 rm -rf /w' EXIT`, 'alpine:3.24'],
    'a variable a docker run runs': ['script', 'helper=busybox\ndocker run --rm "$helper" true', 'busybox'],
    'an assignment with no IMAGE in its name': ['script', 'INIT=alpine:3.22', 'alpine:3.22'],
    'an *IMAGE* assignment': ['script', 'export VELVET_HELPER_IMAGE=busybox', 'busybox'],
    'an image= option': ['workflow', '          driver-opts: image=moby/buildkit:v0.35.0', 'moby/buildkit:v0.35.0'],
    'a ${VAR:-default}': ['script', 'echo "${HELPER:-busybox:1.36}"', 'busybox:1.36'],
    'a ${VAR-default}': ['script', 'helper=${HELPER-busybox:1.36}', 'busybox:1.36'],
    'a nested default': ['script', 'x=${A:-${B:-busybox:1.36}}', 'busybox:1.36'],
    'an env file': ['env', 'VELVET_POSTGRES_IMAGE=postgres:17-alpine', 'postgres:17-alpine'],
    'a Compose image': ['compose', 'services:\n  cache:\n    image: redis:7', 'redis:7'],
    'a Compose default': ['compose', 'services:\n  db:\n    image: "${DB_IMAGE:-postgres:16}"', 'postgres:16'],
    'workflow-level env': ['workflow', `env:\n  VELVET_POSTGRES_IMAGE: ${postgres}\n  VELVET_VALKEY_IMAGE: ${valkey}\njobs: {}`, valkey],
    'job-level env': [
      'workflow',
      ['jobs:', '  proof:', '    env:', '      VELVET_CACHE_IMAGE: redis:7', '    steps:', '      - run: docker pull "$VELVET_CACHE_IMAGE"'].join('\n'),
      'redis:7',
    ],
    'step-level env': [
      'workflow',
      ['jobs:', '  proof:', '    steps:', '      - env:', '          HELPER: busybox:1.36', '        run: |', '          docker run --rm "$HELPER" true'].join('\n'),
      'busybox:1.36',
    ],
    'a run block': ['workflow', ['    steps:', '      - run: |', '          set -e', '          docker pull redis:7'].join('\n'), 'redis:7'],
    'a job container': ['workflow', ['  proof:', '    container:', '      image: ubuntu:24.04'].join('\n'), 'ubuntu:24.04'],
    'a continued command': ['script', 'docker run --rm \\\n\t--network none \\\n\tredis:7 true', 'redis:7'],
    // Quoted images, and docker commands inside quoted strings.
    'a single-quoted image': ['script', "docker pull 'redis:7'", 'redis:7'],
    'a double-quoted image': ['script', 'docker run --rm "redis:7" true', 'redis:7'],
    'a command in sh -c single quotes': ['script', "sh -c 'docker pull redis:7'", 'redis:7'],
    'a command in sh -c double quotes': ['script', 'sh -c "docker run --rm redis:7 true"', 'redis:7'],
    // Attached option values, --opt=value and a bare -- before the image.
    'attached short option values': ['script', 'docker run -p5432:5432 -u0 -w/tmp redis:7 true', 'redis:7'],
    'a short flag cluster ending in a valued option': ['script', 'docker run -itv "$PWD:/w" redis:7 sh', 'redis:7'],
    '--opt=value options': ['script', 'docker run --user=0 --network=none redis:7', 'redis:7'],
    'a bare -- ending the options': ['script', 'docker run --rm -- redis:7 true', 'redis:7'],
    // ${VAR:+alt} and ${VAR+alt} resolve their alternate.
    'a ${VAR:+alt}': ['script', 'docker run --rm "${HELPER:+busybox:1.36}"', 'busybox:1.36'],
    'a ${VAR+alt}': ['script', 'helper=${HELPER+redis:7}', 'redis:7'],
    'an *IMAGE ${VAR:+alt}': ['compose', '    image: "${CACHE_IMAGE:+redis:7}"', 'redis:7'],
    // Workflow forms.
    'a job container as a string': ['workflow', ['jobs:', '  proof:', '    container: ubuntu:24.04'].join('\n'), 'ubuntu:24.04'],
    'a job container with no tag': ['workflow', ['jobs:', '  proof:', '    container: ubuntu'].join('\n'), 'ubuntu'],
    'a job container as a flow mapping': ['workflow', ['jobs:', '  proof:', '    container: { image: ubuntu:24.04, options: --init }'].join('\n'), 'ubuntu:24.04'],
    'a service as a flow mapping': ['workflow', ['    services:', '      db: { image: "redis:7" }'].join('\n'), 'redis:7'],
    'a docker:// action': ['workflow', '      - uses: docker://alpine:3.22', 'alpine:3.22'],
    'a quoted docker:// action': ['workflow', "      - uses: 'docker://ghcr.io/x/tool:1.2'", 'ghcr.io/x/tool:1.2'],
    'a hyphenated key': ['workflow', '        with:\n          builder-image: ghcr.io/x/builder:2', 'ghcr.io/x/builder:2'],
    'a digest under any key': ['workflow', '          cache-db: redis:7' + digest('f'), 'redis:7' + digest('f')],
    'an image as a list item': ['workflow', '        images:\n          - redis:7', 'redis:7'],
    'a Compose value under another key': ['compose', 'x-tools:\n  helper-ref: busybox:1.36', 'busybox:1.36'],
  };
  for (const [name, [kind, text, image]] of Object.entries(cases)) {
    assert.ok(unlisted(problemsFor(text, kind), image), `${name}: ${JSON.stringify(problemsFor(text, kind))}`);
  }
});

// The checker is an early warning, not a shell parser: what it cannot follow fails.
test('a docker invocation the check cannot follow is a problem, not a skip', () => {
  const cases = {
    'a backtick image': ['docker run --rm `cat image.txt` true', /image computed by a command substitution/],
    'a $(...) image': ['docker pull "$(pick_image)"', /image computed by a command substitution/],
    'a backtick in an image variable': ['helper_image=`pick`\ndocker run "$helper_image"', /image computed by a command substitution/],
    'no image after the options': ['docker run --rm --network none', /unparsed docker invocation, no image found/],
    'an option missing its value': ['docker pull --platform', /unparsed docker invocation/],
    'nothing after --': ['docker run --rm --', /unparsed docker invocation/],
  };
  for (const [name, [text, problem]] of Object.entries(cases)) {
    const problems = problemsFor(text, 'script');
    assert.ok(problems.some((line) => problem.test(line)), `${name}: ${JSON.stringify(problems)}`);
  }
});

test('a variable with no default is a problem unless the operator or a known caller supplies it', () => {
  assert.match(problemsFor('docker run --rm "$HELPER_IMAGE" true', 'script').join(), /\$HELPER_IMAGE has no default/);
  assert.match(problemsFor('image=$1\ndocker run "$image"', 'script').join(), /argument \$1, and nothing says who passes it/);
  assert.match(problemsFor('image=${REGISTRY}/postgres:17', 'script').join(), /cannot resolve/);
  assert.deepEqual(problemsFor('    image: "${VELVET_PGVECTOR_IMAGE:?Set it}"', 'compose'), [], '${VAR:?...}: the operator must supply it');
  assert.deepEqual(problemsFor('docker run "$VELVET_SERVER_IMAGE"', 'script'), [], 'an operator-supplied variable');
  assert.deepEqual(
    problemsFor('image=$1\ndocker run "$image"', 'script', 'apps/server/scripts/run-offline-release-conformance.sh'),
    [],
    'a script whose caller passes its image',
  );
});

test('what is not an image is not read as one', () => {
  const none = [
    ['compose', '      VELVET_BOOTSTRAP_DEVICE_TOKEN_SCOPES: server:admin'],
    ['compose', '      VELVET_SERVER_URL: ${VELVET_SERVER_URL:-http://host.docker.internal:8080}'],
    ['compose', '      VELVET_METADATA_IMAGE_DIR: ${VELVET_METADATA_IMAGE_DIR:-/data/velvet/images}'],
    ['compose', "      - '${APP_PORT:-13000}:3000'"],
    ['compose', '    command: npm install "$${PACKAGE:-@velvet-project/plugin}@latest"'],
    ['env', 'VELVET_METADATA_IMAGE_IMPORTS=false\nVELVET_PEOPLE_INFERENCE_IMAGE=\nDSN=localhost:5432'],
    ['script', 'echo "VELVET_POSTGRES_IMAGE=$POSTGRES_IMAGE"\nPOSTGRES_IMAGE_ID=$(repo_digest "$POSTGRES_IMAGE")'],
    ['script', 'docker run --network container:velvet-x --pid container:velvet-y velvet-server:x'],
    ['script', 'docker compose -f compose.yaml run --rm plugin-prep'],
    ['script', '# docker pull redis:7\necho done # docker run busybox:1.36'],
    ['workflow', '          VELVET_SERVER_IMAGE: velvet-server:${{ env.RELEASE_VERSION }}'],
    // Our own published images, by release tag.
    ['compose', '    image: "${VELVET_SERVER_IMAGE:-ghcr.io/velvet-project/velvet-server:${VELVET_VERSION:-v0.2.0-beta.1}}"'],
    // Values under any key that only look like name:value.
    ['compose', 'services:\n  db:\n    ports:\n      - "5432:5432"\n      - 127.0.0.1:6379:6379\n    volumes:\n      - data:/var/lib/postgresql/data\n      - ./a:/b:ro'],
    ['workflow', '      - uses: actions/checkout@' + 'd'.repeat(40) + ' # v6.1.0\n        with:\n          platform: linux/amd64\n          scope: server:admin'],
    ['workflow', '    runs-on: ubuntu-latest\n    environment: name:prod\n        with:\n          key: deps-${{ hashFiles(\'go.sum\') }}\n          url: http://localhost:8080'],
    ['workflow', '    services:\n      db: { image: "velvet-server:test" }\n    container: velvet-tools:x'],
    ['script', 'docker run --rm ${FLAG:+--privileged} velvet-server:x'],
    ['script', "docker run --rm -p5432:5432 -u0 -w/tmp velvet-server:x\nsh -c 'docker run --rm -- velvet-web:x true'"],
  ];
  for (const [kind, text] of none) assert.deepEqual(problemsFor(text, kind), [], text);
  for (const value of ['127.0.0.1:5432', 'localhost:5432', 'host.docker.internal:8080', 'server:admin', 'sha256:' + 'a'.repeat(64)]) {
    assert.equal(looksLikeImage(value), false, value);
  }
  for (const value of ['alpine:3.22', 'node:26-alpine', 'redis:latest', 'debian:trixie-slim' + digest('a'), 'ghcr.io/x/y:edge']) {
    assert.equal(looksLikeImage(value), true, value);
  }
});

test('a new, unpinned, re-pinned or dropped image is a problem; CI tooling only in its own files', () => {
  const references = (entries) => new Map(entries.map(([image, file]) => [image, new Set([file])]));
  assert.deepEqual(compareImages([postgres], references([[postgres, 'compose.yaml']])), []);
  const newer = 'postgres:17-alpine' + digest('d');
  const tool = 'postgres:18.7-trixie' + digest('e');
  const cases = {
    'a new image': [[postgres], [[postgres, 'a'], [valkey, 'compose.yaml']], /valkey\/valkey:8-alpine.* is not in/],
    'an unpinned image': [[postgres], [[postgres, 'a'], ['redis:7', 'compose.yaml']], /redis:7.* is not pinned by digest/],
    'a re-pinned image': [[postgres], [[newer, 'compose.yaml']], /not in .*third-party-images\.txt/],
    'a dropped image': [[postgres, valkey], [[postgres, 'a']], /valkey\/valkey:8-alpine.* nothing references it/],
    'CI tooling outside its files': [[postgres], [[postgres, 'a'], [tool, 'apps/server/compose.yaml']], /postgres:18\.7-trixie.* is not in/],
  };
  for (const [name, [listed, refs, problem]] of Object.entries(cases)) {
    const problems = compareImages(listed, references(refs));
    assert.ok(problems.some((line) => problem.test(line)), `${name}: ${problems.join('; ')}`);
  }
  assert.deepEqual(compareImages([postgres], references([[postgres, 'a'], [tool, '.github/workflows/release-container.yml']])), []);
  for (const [image, { reason, files }] of Object.entries(ciToolImages)) {
    assert.ok(reason && files.length, image);
    assert.ok(!image.includes('@'), `${image}: matched on name and tag; the reference itself must still be pinned`);
  }
});

// fixtureRoot writes a small repository: the list, the exceptions files and the files given.
function fixtureRoot(files) {
  const dir = mkdtempSync(join(scratch, 'repo-'));
  const all = {
    'scripts/deps/third-party-images.txt': `${postgres}  # major 17\n`,
    'scripts/deps/trivyignore/postgres.yaml': 'vulnerabilities: []\n',
    ...files,
  };
  for (const [path, contents] of Object.entries(all)) {
    mkdirSync(dirname(join(dir, path)), { recursive: true });
    writeFileSync(join(dir, path), contents);
  }
  return dir;
}
const fixtureChecked = { compose: ['deploy'], env: [], script: ['deploy/build.sh'], workflow: ['.github/workflows/release.yml'] };
const compose = `services:\n  db:\n    image: "\${DB_IMAGE:-${postgres}}"\n`;

test('a fixture repository the list matches passes', () => {
  const dir = fixtureRoot({
    'deploy/compose.yaml': compose,
    'deploy/build.sh': `docker pull "\${DB_IMAGE:-${postgres}}"\n`,
    '.github/workflows/release.yml': `env:\n  DB_IMAGE: ${postgres}\njobs:\n  a:\n    steps:\n      - run: sh deploy/build.sh\n`,
    'node_modules/pkg/compose.yaml': 'services:\n  x:\n    image: redis:7\n',
    'refs/other/docker-compose.yml': 'services:\n  x:\n    image: redis:7\n',
    'apps/server/testdata/compose.yaml': 'services:\n  x:\n    image: redis:7\n',
  });
  assert.deepEqual(thirdPartyImageProblems(dir, fixtureChecked), []);
});

test('a Compose file the check neither reads nor excludes fails it', () => {
  const dir = fixtureRoot({
    'deploy/compose.yaml': compose,
    'deploy/build.sh': '',
    '.github/workflows/release.yml': '',
    'apps/new/docker-compose.dev.yml': 'services:\n  cache:\n    image: redis:7\n',
  });
  assert.deepEqual(thirdPartyImageProblems(dir, fixtureChecked), [
    'apps/new/docker-compose.dev.yml is a Compose file the check neither reads (checkedFiles.compose) nor excludes with a reason (excludedComposeFiles)',
  ]);
});

test('a script the release path runs that the check does not read fails it', () => {
  const dir = fixtureRoot({
    'deploy/compose.yaml': compose,
    'deploy/build.sh': 'sh scripts/helper.sh\n',
    'scripts/helper.sh': 'docker run --rm redis:7\n',
    '.github/workflows/release.yml': '      - run: ./scripts/other.sh\n',
    'scripts/other.sh': '',
  });
  const problems = thirdPartyImageProblems(dir, fixtureChecked);
  assert.ok(problems.some((line) => /deploy\/build\.sh runs scripts\/helper\.sh/.test(line)), problems.join('\n'));
  assert.ok(problems.some((line) => /release\.yml runs scripts\/other\.sh/.test(line)), problems.join('\n'));
});

test('a Compose file a script or workflow passes with -f, or one a Compose file extends, must be read', () => {
  const dir = fixtureRoot({
    'deploy/compose.yaml': compose + '  extra:\n    extends: { file: ../shared/base.yaml, service: base }\n',
    'deploy/compose.override.yaml': 'services:\n  other:\n    extends:\n      service: base\n      file: ../shared/block.yml\n',
    'shared/base.yaml': 'services:\n  base:\n    image: redis:7\n',
    'shared/block.yml': 'services:\n  base:\n    command: "true"\n',
    'deploy/build.sh': [
      'docker compose -f deploy/compose.yaml -f overlays/extra.yaml up -d',
      'docker compose --file=missing.yaml config',
      'docker-compose -f "$COMPOSE_FILE" up',
    ].join('\n'),
    'overlays/extra.yaml': 'services:\n  cache:\n    image: redis:7\n',
    '.github/workflows/release.yml': '      - run: docker compose --file deploy/compose.yaml config --quiet\n',
  });
  const problems = thirdPartyImageProblems(dir, fixtureChecked);
  const expect = [
    /deploy\/compose\.yaml: names the Compose file shared\/base\.yaml, which the check neither reads/,
    /deploy\/compose\.override\.yaml: names the Compose file shared\/block\.yml, which the check neither reads/,
    /deploy\/build\.sh: names the Compose file overlays\/extra\.yaml, which the check neither reads/,
    /deploy\/build\.sh: names the Compose file missing\.yaml, which does not exist/,
    /deploy\/build\.sh: names the Compose file \$COMPOSE_FILE, which the check cannot follow/,
  ];
  for (const pattern of expect) assert.ok(problems.some((line) => pattern.test(line)), `${pattern}: ${problems.join('\n')}`);
  assert.ok(!problems.some((line) => /release\.yml: names/.test(line)), 'a read Compose file passes');
  assert.equal(problems.length, expect.length, problems.join('\n'));
});

test('an example overlay at any depth under a read Compose directory is read', () => {
  const dir = fixtureRoot({
    'deploy/compose.yaml': compose,
    'deploy/overlays/gpu/accelerator.example.yaml': 'services:\n  helper:\n    image: busybox:1.36\n',
    'deploy/build.sh': '',
    '.github/workflows/release.yml': '',
  });
  const problems = thirdPartyImageProblems(dir, fixtureChecked);
  assert.ok(problems.some((line) => /^busybox:1\.36 \(deploy\/overlays\/gpu\/accelerator\.example\.yaml\) is not pinned/.test(line)), problems.join('\n'));
});

test('a sourced script is a called script, and its assignments are the caller\'s', () => {
  const caller = [
    'script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)',
    '. "$script_dir/lib.sh"',
    '. ./deploy/dot.sh',
    'source more.sh',
    'docker pull "$HELPER_IMAGE"',
  ].join('\n');
  const files = {
    'deploy/compose.yaml': compose,
    'deploy/build.sh': caller,
    'deploy/lib.sh': `HELPER_IMAGE=${postgres}\n`,
    'deploy/dot.sh': '',
    'deploy/more.sh': '',
    '.github/workflows/release.yml': '',
  };
  const unread = thirdPartyImageProblems(fixtureRoot(files), fixtureChecked);
  for (const script of ['deploy/lib.sh', 'deploy/dot.sh', 'deploy/more.sh']) {
    assert.ok(unread.some((line) => line.startsWith(`deploy/build.sh runs ${script}, which the check neither reads`)), `${script}: ${unread.join('\n')}`);
  }
  assert.ok(!unread.some((line) => /HELPER_IMAGE has no default/.test(line)), 'the sourced assignment resolves the caller\'s variable');

  const read = { ...fixtureChecked, script: ['deploy/build.sh', 'deploy/lib.sh', 'deploy/dot.sh', 'deploy/more.sh'] };
  assert.deepEqual(thirdPartyImageProblems(fixtureRoot(files), read), []);
  const unlisted = thirdPartyImageProblems(fixtureRoot({ ...files, 'deploy/lib.sh': 'HELPER_IMAGE=redis:7\n' }), read);
  assert.ok(unlisted.some((line) => /^redis:7 \(deploy\/build\.sh, deploy\/lib\.sh\) is not pinned/.test(line)), unlisted.join('\n'));

  const exotic = thirdPartyImageProblems(fixtureRoot({ ...files, 'deploy/build.sh': '. "$config_file"\n' }), read);
  assert.ok(exotic.some((line) => /deploy\/build\.sh: sources "\$config_file", which the check cannot follow/.test(line)), exotic.join('\n'));
});

test('an excluded Compose file is not held to the list but must still pin every image', () => {
  const [excluded] = Object.keys(excludedComposeFiles);
  const files = { 'deploy/compose.yaml': compose, 'deploy/build.sh': '', '.github/workflows/release.yml': '' };
  const pinnedNode = `services:\n  prep:\n    image: node:26-alpine${digest('9')}\n`;
  assert.deepEqual(thirdPartyImageProblems(fixtureRoot({ ...files, [excluded]: pinnedNode }), fixtureChecked), []);
  const unpinned = thirdPartyImageProblems(fixtureRoot({ ...files, [excluded]: 'services:\n  prep:\n    image: node:26-alpine\n' }), fixtureChecked);
  assert.deepEqual(unpinned, [`node:26-alpine (${excluded}, excluded from the gate) is not pinned by digest: pin name:tag@sha256:<digest>`]);
});

test('every Compose file in the repository is read or excluded with a reason', () => {
  const discovered = discoverComposeFiles(root);
  for (const file of ['deploy/compose/compose.yaml', 'apps/server/compose.yaml', 'apps/server/demo/compose.yaml', 'apps/web/docker-compose.yml']) {
    assert.ok(discovered.includes(file), `${file} is discovered`);
  }
  assert.ok(!discovered.some((file) => file.startsWith('refs/') || file.includes('node_modules/')));
  for (const [file, reason] of Object.entries(excludedComposeFiles)) {
    assert.ok(existsSync(join(root, file)), `${file}: an exclusion for a file that no longer exists`);
    assert.ok(reason.length > 40, `${file}: say why`);
  }
});

test('plugin prep uses the web build image and keeps registry tokens out of its command', () => {
  const webBase = read('../../apps/web/Dockerfile').match(/^FROM (node:26-trixie-slim@sha256:[a-f0-9]{64}) AS base$/m);
  assert.ok(webBase, 'expected a pinned Debian Node image for the web build');
  const example = read('../../apps/web/docker-compose.plugins.example.yml');
  const prep = example.match(/^  plugin-prep:\n +image: (\S+)$/m);
  assert.equal(prep?.[1], webBase[1], 'prepare plugins using the same Debian Node image as the web build');
  // Compose interpolates the entire command block, including shell comments.
  const command = example.match(/^    command: >\n((?: {6}.*\n|\n)+)/m);
  assert.ok(command, 'expected the plugin preparation command');
  assert.doesNotMatch(command[1], /GITHUB_PACKAGE_TOKEN/);
});

test('the example env files and every release-path script are read', () => {
  for (const file of ['apps/server/.env.example', 'apps/server/demo/.env.example', 'deploy/compose/.env.example']) {
    assert.ok(checkedFiles.env.includes(file), file);
  }
  for (const file of ['deploy/compose/build-local-images.sh', 'apps/server/scripts/create-offline-bundle.sh', 'apps/server/scripts/socket-postgres.sh']) {
    assert.ok(checkedFiles.script.includes(file), file);
  }
  assert.ok(checkedFiles.workflow.includes('.github/workflows/release-container.yml'));
  // .env.example overrides the Compose defaults, so it pins the very same digests.
  const listed = parsePinnedList(read('third-party-images.txt')).images;
  for (const file of ['../../apps/server/.env.example', '../../apps/server/demo/.env.example']) {
    const images = [...read(file).matchAll(/^VELVET_(?:DEMO_)?(?:POSTGRES|VALKEY|INIT)_IMAGE=(.+)$/gm)].map(([, image]) => image);
    assert.ok(images.length >= 2, file);
    for (const image of images) assert.ok(listed.includes(image), `${file}: ${image} is a listed digest`);
  }
});

test('each listed image has its own exceptions file, and each file a listed image', () => {
  const dir = fixtureRoot({ 'scripts/deps/trivyignore/redis.yaml': 'vulnerabilities: []\n' });
  assert.deepEqual(exceptionFileProblems(dir, [postgres, valkey]), [
    'scripts/deps/trivyignore/valkey/valkey.yaml is missing: every listed image has its own exceptions file (`vulnerabilities: []` for none)',
    'scripts/deps/trivyignore/redis.yaml is not the exceptions file of any image in scripts/deps/third-party-images.txt; remove it',
  ]);
});

test('hosted Renovate and the local report follow all image pins in the shipped env examples', () => {
  for (const config of ['../../renovate.json', 'renovate/config.json']) {
    const { customManagers } = JSON.parse(read(config));
    const managersFor = (file) => customManagers.filter((manager) =>
      manager.datasourceTemplate === 'docker' &&
      manager.managerFilePatterns.some((pattern) => new RegExp(pattern.slice(1, -1)).test(file)),
    );
    for (const base of ['apps/server/', 'apps/server/demo/']) {
      assert.equal(managersFor(base + '.env').length, 0, config);
      const file = base + '.env.example';
      const text = readFileSync(join(root, file), 'utf8');
      const expected = [...text.matchAll(/^[A-Z_]+_IMAGE=(\S+@sha256:[a-f0-9]{64})$/gm)].map((m) => m[1]);
      assert.ok(expected.length, file);
      const found = managersFor(file).flatMap((manager) =>
        manager.matchStrings.flatMap((pattern) => [...text.matchAll(new RegExp(pattern, 'g'))].map(({ groups }) =>
          `${groups.depName}:${groups.currentValue}@${groups.currentDigest}`)),
      );
      assert.deepEqual(found.sort(), expected.sort(), `${config} reads ${file}`);
    }
  }
});

test('the dependency report looks up every line of the pinned list', () => {
  const config = JSON.parse(read('renovate/config.json'));
  const managers = config.customManagers.filter((manager) =>
    manager.managerFilePatterns.some((pattern) => new RegExp(pattern.slice(1, -1)).test('scripts/deps/third-party-images.txt')),
  );
  assert.ok(managers.length, 'a custom manager reads the list');
  const text = read('third-party-images.txt');
  const found = managers.flatMap((manager) =>
    manager.matchStrings.flatMap((source) => [...text.matchAll(new RegExp(source, 'g'))].map((match) => match.groups)),
  );
  const listed = parsePinnedList(text).images;
  assert.ok(listed.length >= 3);
  for (const image of listed) {
    const [, depName, currentValue, currentDigest] = image.match(/^(.+):([^:@]+)@(sha256:[a-f0-9]{64})$/);
    assert.ok(
      found.some((groups) => groups.depName === depName && groups.currentValue === currentValue && groups.currentDigest === currentDigest),
      `Renovate reads ${image} as ${depName} ${currentValue} ${currentDigest}`,
    );
  }
});
