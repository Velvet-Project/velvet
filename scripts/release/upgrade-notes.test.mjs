import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { after, test } from 'node:test';
import { fileURLToPath } from 'node:url';

// Runs upgrade-notes.sh against a scratch repository holding one release tag.
const script = join(dirname(fileURLToPath(import.meta.url)), 'upgrade-notes.sh');
const scratch = mkdtempSync(join(tmpdir(), 'velvet-upgrade-notes-'));
after(() => rmSync(scratch, { recursive: true, force: true }));

let repos = 0;
function notes(tagArgs) {
  const repo = join(scratch, String(repos++));
  const git = (...args) =>
    execFileSync('git', ['-C', repo, '-c', 'user.name=t', '-c', 'user.email=t@example.invalid', ...args], {
      stdio: 'pipe',
    });
  execFileSync('git', ['init', '-q', repo]);
  git('commit', '-q', '--allow-empty', '-m', 'Commit subject', '-m', 'Commit body is not release notes.');
  git('tag', ...tagArgs, 'v1.0.0');
  const run = spawnSync('sh', [script, 'v1.0.0'], { cwd: repo, encoding: 'utf8' });
  assert.equal(run.status, 0, run.stderr);
  return run.stdout;
}

test('the tag message after its first line is the upgrade notes', () => {
  assert.equal(
    notes(['-a', '-m', 'Velvet v1.0.0', '-m', 'Plugins move to new IDs.\nData carries over.']),
    '## Upgrade notes\n\nPlugins move to new IDs.\nData carries over.\n'
  );
});

test('a tag message of one line has no upgrade notes', () => {
  assert.equal(notes(['-a', '-m', 'Velvet v1.0.0']), '');
});

test('a lightweight tag has no upgrade notes, whatever its commit says', () => {
  assert.equal(notes([]), '');
});

test('a missing tag fails', () => {
  const repo = join(scratch, String(repos++));
  execFileSync('git', ['init', '-q', repo]);
  const run = spawnSync('sh', [script, 'v9.9.9'], { cwd: repo, encoding: 'utf8' });
  assert.notEqual(run.status, 0);
});
