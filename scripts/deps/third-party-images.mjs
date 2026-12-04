#!/usr/bin/env node
// Holds scripts/deps/third-party-images.txt, the third-party images the release vulnerability gate
// scans (scripts/deps/scan-images.sh), to what the releases actually run: every image the shipped
// Compose files, their example env files, the release and offline bundle scripts (and the scripts
// the release workflow runs on that path) and the release workflow reference.
//
//   node scripts/deps/third-party-images.mjs
//
// Prints every difference and exits 1: an image referenced but not listed (so never scanned), one
// not pinned by tag and digest, a reference it cannot resolve to an image, a listed image nothing
// references, a list line without its recorded major version or with a tag of another major, a
// listed image without its own exceptions file, a Compose file it neither reads nor excludes, and
// a script the release path runs that it neither reads nor excludes. The server image's base
// (ghcr.io/velvet-project/velvet-base, built in its own repository) ships inside every release, so
// it is listed and scanned like a third-party image, recorded as `# base` instead of a major. Run by
// `node --test scripts/deps/` (make check, and CI's monorepo job on every push), so a new or
// re-pinned image cannot land without the list, and so the scan, following it.
//
// No YAML parser is installed where this runs (CI's monorepo job runs plain node, with no npm
// install), so it does not depend on YAML structure at all: it reads every line of a file, so an
// image in any env block (workflow, job or step), run block, container, service or action input is
// found wherever it sits.
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import { dirname, join, posix, relative, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

export const listPath = 'scripts/deps/third-party-images.txt';
export const exceptionsDirectory = 'scripts/deps/trivyignore';

// The files whose images the releases run, relative to the repository root. A Compose entry that
// is a directory reads every Compose file in it (compose*.y*ml, docker-compose*.y*ml and the
// *.example.y*ml overlays), so a new overlay is read without being added here.
export const checkedFiles = {
  compose: ['deploy/compose', 'apps/server', 'apps/server/deploy/compose', 'apps/server/demo', 'apps/web/docker-compose.yml'],
  // The deployment docs tell operators to copy these to .env, which overrides the Compose
  // defaults: an image named here is what actually runs.
  env: ['deploy/compose/.env.example', 'apps/server/.env.example', 'apps/server/demo/.env.example', 'apps/web/.env.example'],
  script: [
    'deploy/compose/build-local-images.sh',
    'apps/server/scripts/create-offline-bundle.sh',
    // What the release workflow runs on the way to the offline bundle.
    'apps/server/scripts/run-offline-release-conformance.sh',
    'apps/server/scripts/run-demo-release-conformance.sh',
    'apps/server/scripts/create-demo-corpus.sh',
    'apps/server/scripts/socket-postgres.sh',
    // Sourced by socket-postgres.sh.
    'apps/server/scripts/postgres-container.sh',
    'apps/server/scripts/egress-trace.sh',
    'apps/server/scripts/docker-host-path.sh',
    'apps/server/scripts/assert-offline-egress-trace.sh',
    // What transcode-hardware-conformance.yml runs.
    'apps/server/scripts/run-transcode-conformance.sh',
  ],
  // Only their FROM lines naming a published Velvet image: the base the shipped image starts from.
  // Build stages (Go, Debian) ship nothing and are held to Debian by TestStepsRunOnlyDebianImages.
  dockerfile: ['apps/server/Dockerfile'],
  workflow: [
    '.github/workflows/release-container.yml',
    // Not a release, but it runs the release deployment and cleans up with its data-init image.
    '.github/workflows/transcode-hardware-conformance.yml',
  ],
};

// Compose files the discovery below finds and that are not read, each with why. Every other one
// must be read (checkedFiles.compose), so a new Compose file cannot ship unchecked. An excluded
// file is not held to the list, but every image it names must still be pinned by digest.
export const excludedComposeFiles = {
  'apps/web/docker-compose.plugins.example.yml':
    'a developer example for working on plugins, run only from a checkout beside the Web\'s ' +
    'development Compose file (apps/web/README.md, "Legacy compatibility Compose"); no release ships ' +
    'it, and its one service is a one-shot npm install. Its image stays pinned by digest.',
};

// Directories the Compose discovery does not descend into, by name, and why.
export const excludedDirectories = {
  '.git': 'Git\'s own data',
  node_modules: 'installed packages',
  refs: 'read-only checkouts of other projects kept for reference, never run or shipped',
  vendor: 'vendored third-party trees',
  testdata: 'test fixtures',
  fixtures: 'test fixtures',
  __fixtures__: 'test fixtures',
  '.tmp': 'local scratch output (gitignored)',
  '.scratch': 'local scratch output (gitignored)',
};

// Scripts the release workflow or a read script runs that are not read themselves, and why. Every
// other script they run must be in checkedFiles.script.
export const uncheckedScripts = {
  'scripts/deps/scan-images.sh':
    'the release gate itself; it runs Trivy and Go in CI\'s pinned Debian images ' +
    '(TestStepsRunOnlyDebianImages) and ships nothing',
  'scripts/deps/assert-same-image.sh': 'compares two image configs; runs no image',
  'scripts/release/channel-tags.sh': 'picks the moving tags from git tags; runs no image',
  'scripts/release/upgrade-notes.sh': 'reads the tag message into the release notes; runs no image',
  'scripts/deps/require-listed-images.sh':
    'holds the references the release and bundle paths resolved to the list; runs no image',
  'apps/server/scripts/test-in-runtime-image.sh':
    'runs the Stash parity goldens inside our own server image, its argument; the release job passes ' +
    'the Debian busybox it installed, and the fallback busybox build uses the pinned Debian image ' +
    '(TestStepsRunOnlyDebianImages); ships nothing',
  'apps/server/scripts/test-postgres.sh':
    'the goldens\' throwaway test database, the same pinned postgres:18.7-trixie as the proofs ' +
    '(ciToolImages); ships nothing',
  'scripts/release/oci-archive.sh': 'reads a scanned OCI archive with tar and jq; runs no image',
};

// Images the release path runs that no release ships: CI's own tooling, each digest-pinned and
// held to Debian by TestStepsRunOnlyDebianImages (apps/server/internal/deployment). Matched on the
// name and tag, and only in the files named, so the shipped Postgres can never pass as one.
export const ciToolImages = {
  'debian:trixie-slim': {
    reason: 'the release job\'s container',
    files: ['.github/workflows/release-container.yml'],
  },
  'moby/buildkit:v0.34.2': {
    reason: 'the BuildKit engine setup-buildx-action starts for the release builds',
    files: ['.github/workflows/release-container.yml'],
  },
  'postgres:18.7-trixie': {
    reason: 'the release proofs\' throwaway test database (socket-postgres.sh), not the shipped PostgreSQL 17',
    files: ['.github/workflows/release-container.yml', 'apps/server/scripts/socket-postgres.sh'],
  },
};

// Variables an image is read from that have no default, because the operator or the caller
// supplies them, and why. `${VAR:?message}` needs no entry (Compose and the shell refuse to run
// without it); any other variable with no default in its file must resolve to a listed image or
// be named here.
export const operatorSuppliedVariables = {
  VELVET_SERVER_IMAGE: 'our own server image (velvet-server:<version>), which the release workflow builds',
};

// Scripts whose image is their first argument, and who passes it: the caller is read too.
export const callerArgumentScripts = {
  'apps/server/scripts/run-offline-release-conformance.sh': 'release-container.yml passes velvet-server:<version>',
  'apps/server/scripts/run-demo-release-conformance.sh': 'release-container.yml passes the velvet-server demo image',
  'apps/server/scripts/create-demo-corpus.sh': 'run-demo-release-conformance.sh passes its own image argument',
  'apps/server/scripts/create-offline-bundle.sh': 'release-container.yml passes velvet-server:<version>; the service images are its defaults',
  'apps/server/scripts/postgres-container.sh':
    'sourced, not run: its create_postgres_container takes the image as its second argument, and ' +
    'socket-postgres.sh passes its own $image, which is read there',
};

const repositoryPart = '[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*';
const repository = `${repositoryPart}(?:/${repositoryPart})*`;
const tagPart = '[A-Za-z0-9_][A-Za-z0-9._-]{0,127}';
const digestPart = 'sha256:[a-f0-9]{64}';
const pinned = new RegExp(`^${repository}:${tagPart}@${digestPart}$`);
const imageShape = new RegExp(`^(${repository})(?::(${tagPart}))?(?:@${digestPart})?$`);
// Our own images: the local and release tags (velvet-server:<version>) and the published ones
// (ghcr.io/velvet-project/velvet-server:<tag>), whatever the tag.
// The base is ours too, but it ships in the server image from its own repository, so it is listed.
export const isBase = (image) => /^ghcr\.io\/velvet-project\/velvet-base[:@]/.test(image);
const ours = (image) => !isBase(image) && /^(?:ghcr\.io\/velvet-project\/)?velvet-[a-z0-9-]+(?::|@|$)/.test(image);

// looksLikeImage tells an image reference from another `name:value` string (a host and port, a
// scope such as server:admin, a digest) held in a variable whose name does not say it is an
// image: it needs a digest, a registry path, or a version tag (one starting with a digit, or
// latest), and a name without a registry path must not be a host (localhost, 127.0.0.1,
// host.docker.internal).
export function looksLikeImage(value) {
  const shape = value.match(imageShape);
  if (!shape) return false;
  const [, name, tag] = shape;
  if (name === 'sha256' || name === 'localhost') return false;
  if (!name.includes('/') && name.includes('.')) return false;
  if (!/^[a-z]/.test(name.split('/').at(-1))) return false;
  return value.includes('@sha256:') || (name.includes('/') && tag !== undefined) || /^(\d|latest$)/.test(tag ?? '');
}

// The tag's leading number, the version the list records for each image. The tag is what follows
// the last `:` after the last `/`, so a registry host's port is never taken for it.
export const majorOf = (image) => image.replace(/@.*/, '').split('/').at(-1).match(/:(\d+)[^:]*$/)?.[1];

// parsePinnedList reads the list: one name:tag@sha256:<digest> reference a line, each followed by
// its recorded major version (`# major 17`), or `# base` for the date-tagged velvet-base, `#`
// comments and blank lines.
export function parsePinnedList(text) {
  const entries = [];
  const problems = [];
  text.split('\n').forEach((raw, index) => {
    const at = `${listPath}:${index + 1}`;
    const line = raw.replace(/#.*/, '').trim();
    if (!line) return;
    const recorded = raw.match(/#\s*major\s+(\d+)\s*$/)?.[1];
    if (!pinned.test(line)) {
      problems.push(`${at}: ${line} is not a name:tag@sha256:<digest> reference`);
    } else if (entries.some((entry) => entry.image === line)) {
      problems.push(`${at}: ${line} is listed twice`);
    } else if (isBase(line) !== /#\s*base\s*$/.test(raw)) {
      problems.push(`${at}: ${line}: \`# base\` marks velvet-base, and only it`);
    } else if (isBase(line)) {
      entries.push({ image: line, major: 'base' });
    } else if (!recorded) {
      problems.push(`${at}: ${line} has no recorded major version; end the line with \`# major ${majorOf(line) ?? 'N'}\``);
    } else if (majorOf(line) !== recorded) {
      problems.push(
        `${at}: ${line} is major ${majorOf(line) ?? '(none)'} but the list records major ${recorded}: ` +
          'a third-party image moves only to a newer patch of the same major version; change the ' +
          'recorded major only as a deliberate, maintainer-approved upgrade',
      );
    } else {
      entries.push({ image: line, major: recorded });
    }
  });
  return { images: entries.map((entry) => entry.image), entries, problems };
}

// exceptionsFileFor names a listed image's own exceptions file, as scripts/deps/third-party-list.sh
// does: scripts/deps/trivyignore/<repository>.yaml.
export const exceptionsFileFor = (image) => `${exceptionsDirectory}/${image.replace(/@.*/, '').replace(/:[^/]*$/, '')}.yaml`;

// prepare drops comments (a line starting with #, or ` #` to the line's end) and joins
// backslash-continued lines, so a command split over lines reads as one.
function prepare(text, kind) {
  let prepared = text
    .split('\n')
    .map((line) => (/^\s*#/.test(line) ? '' : line.replace(/(^|\s)#(?!\{).*$/, '')))
    .join('\n')
    .replace(/\\\n/g, ' ');
  // Compose's `$$` is a literal dollar for the container, not a variable Compose substitutes.
  if (kind === 'compose') prepared = prepared.replace(/\$\$\{[^}\n]*\}|\$\$\w+/g, '');
  return prepared;
}

// readWord reads one shell word at index i: quotes, ${...} and $(...) kept whole. It returns the
// raw word and the index after it.
function readWord(text, i) {
  let word = '';
  let quote = null;
  while (i < text.length) {
    const c = text[i];
    if (quote) {
      if (c === quote) quote = null;
      word += c;
      i++;
      continue;
    }
    if (/[\s;&|<>]/.test(c) || (c === ')' && !word.includes('$('))) break;
    if (c === '"' || c === "'" || c === '`') {
      quote = c;
      word += c;
      i++;
      continue;
    }
    if (c === '$' && (text[i + 1] === '{' || text[i + 1] === '(')) {
      const close = matching(text, i + 1);
      word += text.slice(i, close + 1);
      i = close + 1;
      continue;
    }
    word += c;
    i++;
  }
  return [word, i];
}

// matching finds the bracket closing the one at index open.
function matching(text, open) {
  const pairs = { '{': '}', '(': ')' };
  const stack = [pairs[text[open]]];
  let i = open + 1;
  while (i < text.length && stack.length) {
    if (text[i] === '{' || text[i] === '(') stack.push(pairs[text[i]]);
    else if (text[i] === stack.at(-1)) stack.pop();
    i++;
  }
  return i - 1;
}

const unquote = (value) => {
  const trimmed = value.trim();
  if (/^(["']).*\1$/s.test(trimmed)) return trimmed.slice(1, -1);
  return trimmed.replace(/^"([^"]*)"$/, '$1');
};

// spanEnd is where the shell command around index ends: the quote it sits inside closes (a
// command in `trap '...'` or `sh -c "..."`), or, outside quotes, the line ends.
function spanEnd(text, index) {
  const start = text.lastIndexOf('\n', index - 1) + 1;
  let quote = null;
  for (let i = start; i < index; i++) {
    const c = text[i];
    if (c === '\\' && quote !== "'") i++;
    else if (quote) {
      if (c === quote) quote = null;
    } else if (c === '"' || c === "'" || c === '`') quote = c;
  }
  if (!quote) {
    const newline = text.indexOf('\n', index);
    return newline < 0 ? text.length : newline;
  }
  for (let i = index; i < text.length; i++) {
    if (text[i] === '\\' && quote !== "'") i++;
    else if (text[i] === quote) return i;
  }
  return text.length;
}

// commandWords reads the words of the command starting at index, up to its end (spanEnd) or a
// `;`, `&`, `|` or `)` that ends it.
function commandWords(text, index) {
  const bounded = text.slice(0, spanEnd(text, index));
  const words = [];
  let i = index;
  for (;;) {
    while (i < bounded.length && /[ \t]/.test(bounded[i])) i++;
    if (i >= bounded.length || /[\n;&|)]/.test(bounded[i])) break;
    let word;
    [word, i] = readWord(bounded, i);
    if (!word) break;
    words.push(word);
  }
  return words;
}

const snippet = (text, index) => {
  const line = text.slice(index, spanEnd(text, index)).trim();
  return line.length > 100 ? `${line.slice(0, 100)}...` : line;
};

// expansion splits a value that is exactly one ${...} or $NAME into its name, operator and word.
function expansion(value) {
  const simple = value.match(/^\$([A-Za-z_][A-Za-z0-9_]*|[0-9@*])$/);
  if (simple) return { name: simple[1], operator: '', word: '' };
  if (!value.startsWith('${') || value.startsWith('${{') || matching(value, 1) !== value.length - 1) return null;
  const inner = value.slice(2, -1).match(/^([A-Za-z_][A-Za-z0-9_]*|[0-9])(?:(:?[-?=+])(.*))?$/s);
  if (!inner) return null;
  return { name: inner[1], operator: inner[2] ?? '', word: inner[3] ?? '' };
}

// Every ${VAR...} in a text, braces matched.
function* expansions(text) {
  for (let i = text.indexOf('${'); i >= 0; i = text.indexOf('${', i + 2)) {
    if (text[i + 2] === '{') continue;
    const close = matching(text, i + 1);
    const found = expansion(text.slice(i, close + 1));
    if (found) yield found;
  }
}

// assignments maps each variable a file sets to every value it sets it to: shell and env-file
// `NAME=value` (export, local and readonly too, and several on a line), and YAML `NAME: value`
// (workflow, job and step env, Compose environment).
function assignments(text) {
  const values = new Map();
  const add = (name, value) => {
    if (!values.has(name)) values.set(name, []);
    values.get(name).push(value);
  };
  // Not after a quote: `echo "NAME=$value"` prints, it does not assign.
  for (const match of text.matchAll(/(?:^|[\s;&|(])([A-Za-z_][A-Za-z0-9_]*)=/gm)) {
    const [value] = readWord(text, match.index + match[0].length);
    add(match[1], value);
  }
  for (const match of text.matchAll(/^[ \t-]*([A-Za-z_][A-Za-z0-9_]*):[ \t]+(\S.*)$/gm)) add(match[1], match[2].trim());
  return values;
}

// A docker command's options that take no value; every other option takes one unless written
// --option=value.
const dockerFlags = new Set([
  '--rm', '-d', '--detach', '-i', '--interactive', '-t', '--tty', '--init', '--privileged',
  '--read-only', '-P', '--publish-all', '--oom-kill-disable', '--no-healthcheck', '--sig-proxy',
  '-q', '--quiet', '-a', '--all-tags', '--disable-content-trust', '--help',
]);
const shortFlags = new Set(['d', 'i', 't', 'P', 'q', 'a']);

// optionTakesNext tells whether a docker option's value is the next word: not for a flag, a
// --option=value, a cluster of short flags, or a short option with its value attached (-p5432:5432,
// -u0, -w/tmp, -it).
function optionTakesNext(word) {
  if (word.startsWith('--')) return !word.includes('=') && !dockerFlags.has(word);
  for (let i = 1; i < word.length; i++) {
    if (!shortFlags.has(word[i])) return i === word.length - 1;
  }
  return false;
}

// dockerImages lists the image each `docker pull`, `docker run` and `docker create` names: its
// first argument after the options (or after a bare `--`). An invocation whose image it cannot
// read, or whose image a command substitution computes, is a problem: this is an early warning,
// not a shell parser, so what it cannot follow fails rather than passes.
function dockerImages(text, file, problems) {
  const images = [];
  for (const match of text.matchAll(/\bdocker\s+(?:image\s+pull|container\s+(?:run|create)|pull|run|create)\b/g)) {
    const words = commandWords(text, match.index + match[0].length);
    let image = null;
    for (let i = 0; i < words.length; i++) {
      const word = words[i];
      if (word === '--') {
        image = words[i + 1] ?? null;
        break;
      }
      if (word.startsWith('-') && word.length > 1) {
        if (optionTakesNext(word)) i++;
        continue;
      }
      // ${FLAG:+--privileged}: an option or nothing, so never the image.
      const optional = expansion(unquote(word));
      if (optional?.operator.endsWith('+') && unquote(optional.word).startsWith('-')) continue;
      image = word;
      break;
    }
    if (image === null) problems.add(`${file}: unparsed docker invocation, no image found: ${snippet(text, match.index)}`);
    else if (/`|\$\(/.test(image)) problems.add(`${file}: image computed by a command substitution: ${snippet(text, match.index)}`);
    else images.push(image);
  }
  return images;
}

// composeFileArguments lists the files each `docker compose` (or docker-compose) names with -f or
// --file, raw.
function composeFileArguments(text) {
  const files = [];
  for (const match of text.matchAll(/\bdocker(?:\s+compose|-compose)\b/g)) {
    const words = commandWords(text, match.index + match[0].length);
    for (let i = 0; i < words.length; i++) {
      if (words[i] === '-f' || words[i] === '--file') files.push(words[++i] ?? '');
      else if (words[i].startsWith('--file=')) files.push(words[i].slice('--file='.length));
      else if (/^-f./.test(words[i])) files.push(words[i].slice(2));
    }
  }
  return files.map(unquote);
}

// extendsFiles lists the files a Compose file's `extends:` entries name, in block
// (`extends:` then `file:` indented under it) and flow (`extends: { file: ... }`) form.
function extendsFiles(text) {
  const files = [];
  const lines = text.split('\n');
  lines.forEach((line, index) => {
    const found = line.match(/^([ \t]*)extends:[ \t]*(.*?)[ \t]*$/);
    if (!found) return;
    const [, indent, rest] = found;
    if (rest.startsWith('{')) {
      const file = rest.match(/[{,][ \t]*file:[ \t]*([^,}]+)/)?.[1];
      if (file) files.push(unquote(file));
      return;
    }
    if (rest) return; // extends: <service>, in the same file.
    for (const next of lines.slice(index + 1)) {
      if (next.trim() && next.match(/^[ \t]*/)[0].length <= indent.length) break;
      const file = next.match(/^[ \t]*file:[ \t]*(\S.*?)[ \t]*$/)?.[1];
      if (file) files.push(unquote(file));
    }
  });
  return files;
}

// sourcedWords lists the raw path of each `. path` and `source path` at a command's start.
function sourcedWords(text) {
  const words = [];
  for (const match of text.matchAll(/(?:^|[;&|({]|\b(?:then|do|else))[ \t]*(?:\.|source)[ \t]+(?=\S)/gm)) {
    const [word] = readWord(text, match.index + match[0].length);
    if (word) words.push(word);
  }
  return words;
}

// scriptDirectoryVariables names the variables a file sets to its own directory, from $0
// (script_dir=$(cd "$(dirname "$0")" && pwd), here=$(dirname -- "$0")).
function scriptDirectoryVariables(text) {
  const names = new Set();
  for (const [name, values] of assignments(text)) {
    if (values.some((value) => /dirname[^)]*\$\{?0\b/.test(value))) names.add(name);
  }
  return names;
}

// resolvePath resolves a path word a file names (a sourced script, a Compose file) to a repository
// path: relative to the file's directory when it starts from a variable set to that directory or
// from $(... dirname "$0" ...), otherwise tried against the file's directory, the repository root
// and the server's directory (the release jobs' working directory). It returns null for a path it
// cannot follow, and undefined for one that does not exist.
function resolvePath(root, file, raw, directoryVariables) {
  const word = unquote(raw);
  const here = posix.dirname(file);
  let candidates;
  const variable = word.match(/^\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?\/(.+)$/);
  if (variable) {
    if (!directoryVariables.has(variable[1])) return null;
    candidates = [posix.join(here, variable[2])];
  } else if (word.startsWith('$(')) {
    const close = matching(word, 1);
    const rest = word.slice(close + 1);
    if (!/dirname[^)]*\$\{?0\b/.test(word.slice(0, close + 1)) || !rest.startsWith('/')) return null;
    candidates = [posix.join(here, rest.slice(1))];
  } else if (word.includes('$') || word.includes('`') || word.startsWith('/') || !word) {
    return null;
  } else {
    candidates = [posix.join(here, word), word, posix.join('apps/server', word)];
  }
  return candidates.map((path) => posix.normalize(path)).find((path) => !path.startsWith('..') && existsSync(join(root, path)));
}

// fileReferences lists every image reference in one file: `image:` keys (Compose services,
// workflow containers and services), image variables (a name containing IMAGE, or `image=` in an
// option string) and any variable set to something that looks like an image, every ${VAR:-default}
// default that names an image, and what each docker pull, run and create runs. Each is resolved
// through the file's own variables; what cannot be resolved is a problem, not a skip.
//
// sourced is the text of each script the file sources: their assignments are the caller's too.
export function fileReferences(text, { kind, file = kind, sourced = [] } = {}) {
  const prepared = prepare(text, kind);
  const own = assignments(prepared);
  const variables = new Map([...own].map(([name, values]) => [name, [...values]]));
  for (const other of sourced) {
    for (const [name, values] of assignments(prepare(other, 'script'))) variables.set(name, [...(variables.get(name) ?? []), ...values]);
  }
  const images = new Set();
  const problems = new Set();
  const alternate = (operator) => operator.endsWith('-') || operator.endsWith('=') || operator.endsWith('+');

  const resolveValue = (raw, seen = new Set()) => {
    const value = unquote(raw);
    if (!value || ours(value)) return;
    const found = expansion(value);
    if (found) {
      const { name, operator, word } = found;
      if (operator.endsWith('?')) return; // ${VAR:?message}: the operator must supply it.
      if (/^[0-9@*]$/.test(name)) {
        if (!callerArgumentScripts[file]) problems.add(`${file}: runs the image in its argument ${value}, and nothing says who passes it`);
        return;
      }
      if (alternate(operator)) resolveValue(word, seen);
      // ${VAR:+alt} and ${VAR+alt} are the alternate or nothing, never VAR's own value.
      if (operator.endsWith('+')) return;
      const set = variables.get(name) ?? [];
      if (!seen.has(name)) for (const assigned of set) resolveValue(assigned, new Set([...seen, name]));
      if (!set.length && !alternate(operator) && !operatorSuppliedVariables[name]) {
        problems.add(`${file}: ${value} has no default and is not an operator-supplied variable (operatorSuppliedVariables)`);
      }
      return;
    }
    // A value a command computes from other variables, say `$(bundle_reference "$source")`:
    // checked through those variables.
    const command = value.match(/^\$\((.*)\)$/s);
    if (command && /\$[A-Za-z_{]/.test(command[1])) {
      for (const [inner] of command[1].matchAll(/\$\{[^}]*\}|\$[A-Za-z_][A-Za-z0-9_]*|\$[0-9]/g)) resolveValue(inner, seen);
      return;
    }
    if (value.includes('`') || value.startsWith('$(')) {
      problems.add(`${file}: image computed by a command substitution: ${value}`);
      return;
    }
    if (value.includes('$')) {
      problems.add(`${file}: cannot resolve the image reference ${value}`);
      return;
    }
    images.add(value);
  };

  for (const [, raw] of prepared.matchAll(/^[ \t-]*image:[ \t]*(\S.*?)[ \t]*$/gm)) resolveValue(raw);
  if (kind === 'compose' || kind === 'workflow') {
    // A job's `container: <image>` and `container: { image: <image> }`, any flow mapping's image,
    // and a step's `uses: docker://<image>`.
    for (const [, raw] of prepared.matchAll(/^[ \t-]*container:[ \t]*([^{\s].*?)[ \t]*$/gm)) resolveValue(raw);
    for (const [, raw] of prepared.matchAll(/[{,][ \t]*image:[ \t]*([^,}\n]+?)[ \t]*(?=[,}])/g)) resolveValue(raw);
    for (const [, raw] of prepared.matchAll(/^[ \t-]*uses:[ \t]*['"]?docker:\/\/([^'"\s]+)/gm)) resolveValue(raw);
    // Any other value, under any key (hyphenated too) or as a list item, that looks like an image.
    for (const [, raw] of prepared.matchAll(/^[ \t-]*(?:[A-Za-z0-9_][A-Za-z0-9_.-]*:[ \t]+)?(\S.*?)[ \t]*$/gm)) {
      if (looksLikeImage(unquote(raw))) resolveValue(raw);
    }
  }
  for (const [name, values] of own) {
    for (const value of values) {
      const plain = unquote(value);
      // An image variable (one named *IMAGE, or image=) whatever it holds; any other variable
      // only when it holds what looks like an image.
      if (/image$/i.test(name) || looksLikeImage(plain)) resolveValue(value, new Set([name]));
    }
  }
  for (const { name, operator, word } of expansions(prepared)) {
    if (alternate(operator) && (/image$/i.test(name) || looksLikeImage(unquote(word)))) resolveValue(word);
  }
  for (const word of dockerImages(prepared, file, problems)) resolveValue(word);
  return {
    images: [...images],
    problems: [...problems],
    composeFiles: kind === 'compose' ? extendsFiles(prepared) : composeFileArguments(prepared),
    directoryVariables: scriptDirectoryVariables(prepared),
  };
}

// composeFilesIn lists the Compose files a checkedFiles.compose entry names: the file, or a
// directory's Compose files and every *.example.y*ml overlay under it, at any depth.
function composeFilesIn(root, entry) {
  if (!existsSync(join(root, entry))) return [];
  if (!statSync(join(root, entry)).isDirectory()) return [entry];
  const direct = readdirSync(join(root, entry))
    .filter((name) => isComposeFile(name))
    .map((name) => posix.join(entry, name));
  const examples = walkFiles(root, entry).filter((path) => /\.example\.ya?ml$/.test(path));
  return [...new Set([...direct, ...examples])].filter((path) => !excludedComposeFiles[path]).sort();
}

// walkFiles lists every file under directory, skipping excludedDirectories.
function walkFiles(root, directory) {
  const found = [];
  for (const entry of readdirSync(join(root, directory), { withFileTypes: true })) {
    const path = posix.join(directory, entry.name);
    if (entry.isDirectory()) {
      if (!excludedDirectories[entry.name]) found.push(...walkFiles(root, path));
    } else {
      found.push(path);
    }
  }
  return found;
}

export const isComposeFile = (name) => /^(docker-)?compose[^/]*\.ya?ml$/.test(name);

// discoverComposeFiles walks the repository for Compose files, skipping excludedDirectories.
export function discoverComposeFiles(root, directory = '') {
  const found = [];
  for (const entry of readdirSync(join(root, directory), { withFileTypes: true })) {
    const path = posix.join(directory, entry.name);
    if (entry.isDirectory()) {
      if (!excludedDirectories[entry.name]) found.push(...discoverComposeFiles(root, path));
    } else if (isComposeFile(entry.name)) {
      found.push(path);
    }
  }
  return found.sort();
}

// sourcedScripts lists the scripts a file sources (`. "$script_dir/x.sh"`, `. ./x.sh`,
// `source x.sh`), and a problem for each it cannot follow to a repository file.
export function sourcedScripts(root, file, text) {
  const prepared = prepare(text, 'script');
  const directoryVariables = scriptDirectoryVariables(prepared);
  const sourced = new Set();
  const problems = [];
  for (const word of sourcedWords(prepared)) {
    const path = resolvePath(root, file, word, directoryVariables);
    if (path) sourced.add(path);
    else problems.push(`${file}: sources ${word}, which the check cannot follow to a file in the repository`);
  }
  return { sourced: [...sourced].filter((path) => path !== file), problems };
}

// calledScripts lists the repository scripts a file runs or sources, resolved from the repository
// root, the server's directory (the release jobs' working directory) or the file's own.
export function calledScripts(root, file, text) {
  const called = new Set();
  // A leading $VAR/ (say "$REPO_ROOT/scripts/x.sh") is dropped and the rest tried against each base.
  for (const [, path] of prepare(text, 'script').matchAll(/(?:\$\{?\w+\}?\/)?((?:\.{1,2}\/)*(?:[\w.-]+\/)*scripts\/[\w./-]+\.sh)\b/g)) {
    for (const base of ['', 'apps/server', posix.dirname(file)]) {
      const candidate = posix.normalize(posix.join(base, path));
      if (!candidate.startsWith('..') && existsSync(join(root, candidate))) {
        called.add(candidate);
        break;
      }
    }
  }
  for (const path of sourcedScripts(root, file, text).sourced) called.add(path);
  return [...called].filter((path) => path !== file);
}

// dockerfileBases lists the published Velvet images a Dockerfile's stages start FROM.
export function dockerfileBases(text) {
  return [...text.matchAll(/^FROM[ \t]+(?:--platform=\S+[ \t]+)?(ghcr\.io\/velvet-project\/\S+)/gim)].map((match) => match[1]);
}

// referencedImages maps each third-party image the releases reference to the files naming it, and
// collects every reference it could not resolve and every file it should have read but did not.
// checked is checkedFiles, or a fixture's own in the tests.
export function referencedImages(root, checked = checkedFiles) {
  const references = new Map();
  const problems = [];
  const add = (file, images) => {
    for (const image of images) {
      if (!references.has(image)) references.set(image, new Set());
      references.get(image).add(file);
    }
  };
  const text = (file) => readFileSync(join(root, file), 'utf8');
  // Every script a file sources, and every script those source, folded into the file.
  const sourcedTexts = (file) => {
    const seen = new Set([file]);
    const queue = [file];
    while (queue.length) {
      const current = queue.shift();
      const { sourced, problems: sourceProblems } = sourcedScripts(root, current, text(current));
      problems.push(...sourceProblems);
      for (const path of sourced) {
        if (!seen.has(path)) {
          seen.add(path);
          queue.push(path);
        }
      }
    }
    return [...seen].filter((path) => path !== file).map(text);
  };
  const named = [];
  const read = (file, kind) => {
    const found = fileReferences(text(file), { kind, file, sourced: kind === 'script' || kind === 'workflow' ? sourcedTexts(file) : [] });
    add(file, found.images);
    problems.push(...found.problems);
    for (const raw of found.composeFiles) named.push({ file, raw, directoryVariables: found.directoryVariables });
  };
  for (const entry of Object.values(checked).flat()) {
    if (!existsSync(join(root, entry))) problems.push(`${entry} is in checkedFiles but does not exist; read what replaced it`);
  }
  const compose = checked.compose.flatMap((entry) => composeFilesIn(root, entry));
  for (const file of compose) read(file, 'compose');
  for (const [kind, files] of [['env', checked.env], ['script', checked.script], ['workflow', checked.workflow]]) {
    for (const file of files.filter((entry) => existsSync(join(root, entry)))) read(file, kind);
  }
  for (const file of (checked.dockerfile ?? []).filter((entry) => existsSync(join(root, entry)))) {
    add(file, dockerfileBases(text(file)));
  }

  for (const file of discoverComposeFiles(root)) {
    if (!compose.includes(file) && !excludedComposeFiles[file]) {
      problems.push(`${file} is a Compose file the check neither reads (checkedFiles.compose) nor excludes with a reason (excludedComposeFiles)`);
    }
  }
  // A Compose file a read script or workflow passes to `docker compose -f`, or a read Compose file
  // extends, must be read or excluded too.
  for (const { file, raw, directoryVariables } of named) {
    const path = resolvePath(root, file, raw, directoryVariables);
    if (path === null) problems.push(`${file}: names the Compose file ${raw || '(none)'}, which the check cannot follow`);
    else if (path === undefined) problems.push(`${file}: names the Compose file ${raw}, which does not exist`);
    else if (!compose.includes(path) && !excludedComposeFiles[path]) {
      problems.push(`${file}: names the Compose file ${path}, which the check neither reads (checkedFiles.compose) nor excludes with a reason (excludedComposeFiles)`);
    }
  }
  // An excluded Compose file is not held to the list, but its images are still pinned by digest.
  for (const file of Object.keys(excludedComposeFiles).filter((entry) => existsSync(join(root, entry)))) {
    const found = fileReferences(text(file), { kind: 'compose', file });
    problems.push(...found.problems);
    for (const image of found.images) {
      if (!pinned.test(image)) problems.push(`${image} (${file}, excluded from the gate) is not pinned by digest: pin name:tag@sha256:<digest>`);
    }
  }
  for (const file of [...checked.workflow, ...checked.script].filter((entry) => existsSync(join(root, entry)))) {
    for (const script of calledScripts(root, file, readFileSync(join(root, file), 'utf8'))) {
      if (!checked.script.includes(script) && !uncheckedScripts[script]) {
        problems.push(`${file} runs ${script}, which the check neither reads (checkedFiles.script) nor excludes with a reason (uncheckedScripts)`);
      }
    }
  }
  return { references, problems };
}

// compareImages reports every difference between the list and the references.
export function compareImages(listed, references) {
  const problems = [];
  const files = (image) => [...references.get(image)].sort();
  for (const image of [...references.keys()].sort()) {
    const tool = ciToolImages[image.replace(/@.*/, '')];
    if (!pinned.test(image)) {
      problems.push(`${image} (${files(image).join(', ')}) is not pinned by digest: pin name:tag@sha256:<digest> and list it in ${listPath}`);
    } else if (tool && files(image).every((file) => tool.files.includes(file))) {
      continue;
    } else if (!listed.includes(image)) {
      problems.push(`${image} (${files(image).join(', ')}) is not in ${listPath}, so the release gate does not scan it`);
    }
  }
  for (const image of listed) {
    if (!references.has(image)) problems.push(`${image} is in ${listPath} but nothing references it; remove it`);
  }
  return problems;
}

// exceptionFileProblems holds each listed image to its own exceptions file, and each file to a
// listed image.
export function exceptionFileProblems(root, listed) {
  const problems = [];
  const wanted = new Set(listed.map(exceptionsFileFor));
  for (const file of wanted) {
    if (!existsSync(join(root, file))) problems.push(`${file} is missing: every listed image has its own exceptions file (\`vulnerabilities: []\` for none)`);
  }
  const walk = (directory) =>
    existsSync(join(root, directory))
      ? readdirSync(join(root, directory), { withFileTypes: true }).flatMap((entry) =>
          entry.isDirectory() ? walk(posix.join(directory, entry.name)) : [posix.join(directory, entry.name)],
        )
      : [];
  for (const file of walk(exceptionsDirectory)) {
    if (!wanted.has(file)) problems.push(`${file} is not the exceptions file of any image in ${listPath}; remove it`);
  }
  return problems;
}

export function thirdPartyImageProblems(root, checked = checkedFiles) {
  const { images, problems } = parsePinnedList(readFileSync(join(root, listPath), 'utf8'));
  const { references, problems: referenceProblems } = referencedImages(root, checked);
  return [...problems, ...referenceProblems, ...compareImages(images, references), ...exceptionFileProblems(root, images)];
}

const invokedPath = process.argv[1] ? pathToFileURL(resolve(process.argv[1])).href : '';
if (import.meta.url === invokedPath) {
  const root = resolve(dirname(fileURLToPath(import.meta.url)), '../..');
  const problems = thirdPartyImageProblems(root);
  for (const problem of problems) console.error(`third-party-images: ${problem}`);
  if (problems.length) process.exit(1);
  console.log(`third-party-images: ${listPath} matches what the releases reference (${relative(process.cwd(), root) || '.'})`);
}
