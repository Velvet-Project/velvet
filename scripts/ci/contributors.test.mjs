import assert from 'node:assert/strict';
import { test } from 'node:test';
import { assess, historyRef, isLandedDependencySquash, landedAuthors } from './contributors.mjs';

const author = { id: 25, login: 'octocat', type: 'User' };
const pr = { number: 12, user: author, labels: [], state: 'open' };
const search = items => ({ incomplete_results: false, items });
const merged = { user: author, pull_request: { merged_at: '2026-11-30T00:00:00Z' } };
const never = () => { throw new Error('unexpected API call'); };

test('the maintainer-landed contribution counts by GitHub ID, not a reusable login', async () => {
  assert.ok(landedAuthors.has('679864+zenjabba@users.noreply.github.com'));
  assert.equal(await assess({ ...pr, user: { ...author, id: 679864, login: 'renamed' } }, never), true);
  assert.equal(await assess({ ...pr, user: { ...author, login: 'zenjabba' } },
    async path => path.startsWith('/search/') ? search([]) : { role_name: 'read', user: author }), false);
});

test('triage or higher and invitations qualify without a search', async () => {
  for (const role_name of ['triage', 'write', 'maintain', 'admin']) {
    assert.equal(await assess(pr, async path => {
      assert.equal(path, '/repos/Velvet-Project/velvet/collaborators/octocat/permission');
      return { role_name, user: author };
    }), true);
  }
  assert.equal(await assess({ ...pr, labels: [{ name: 'invited' }] }, never), true);
  assert.equal(await assess({ ...pr, user: { ...author, type: 'Bot' } }, never), false);
});

test('outside authors need a merged PR with the matching numeric identity', async () => {
  const check = items => assess({ ...pr, author_association: 'MEMBER', title: 'invited', body: 'invited' }, async path => {
    if (!path.startsWith('/search/')) return { role_name: 'read', user: author };
    const query = new URL(path, 'https://api.github.com').searchParams.get('q');
    assert.equal(query, 'org:Velvet-Project is:pr is:merged author:octocat');
    return search(items);
  });
  assert.equal(await check([]), false);
  assert.equal(await check([{ ...merged, user: { id: 29 } }]), false);
  assert.equal(await check([{ user: author, pull_request: {} }]), false);
  assert.equal(await check([merged]), true);
});

test('an incomplete or failed lookup is not an eligibility decision', async () => {
  await assert.rejects(assess(pr, async () => ({ incomplete_results: true, items: [merged] })), /incomplete/i);
  await assert.rejects(assess(pr, async () => { throw new Error('offline'); }), /offline/);
  await assert.rejects(assess({ ...pr, user: null }, never), /author/i);
});

test('only pull request CI may audit landed identities at a validated base', () => {
  const sha = 'a'.repeat(40);
  for (const name of ['push', 'workflow_dispatch', undefined]) {
    assert.equal(historyRef({ GITHUB_EVENT_NAME: name, VELVET_CI_PULL_REQUEST_BASE: sha }), 'HEAD');
  }
  const prEnv = { GITHUB_EVENT_NAME: 'pull_request' };
  for (const base of [undefined, '', 'HEAD~3', '--all', 'a'.repeat(39)]) {
    assert.throws(() => historyRef({ ...prEnv, VELVET_CI_PULL_REQUEST_BASE: base }), /base/);
  }
  assert.equal(historyRef({ ...prEnv, VELVET_CI_PULL_REQUEST_BASE: sha }), sha);
});

test('the five dependency squashes are recognized only by full object and both identities', () => {
  const bot = '29139614+renovate[bot]@users.noreply.github.com';
  const github = 'noreply@github.com';
  const oid = '0f1c4be8c4afa274bd6806f8c5988d9c2790efb7';
  assert.equal(isLandedDependencySquash(oid, bot, github), true);
  assert.equal(isLandedDependencySquash(oid.slice(0, 12), bot, github), false);
  assert.equal(isLandedDependencySquash('a'.repeat(40), bot, github), false);
  assert.equal(isLandedDependencySquash(oid, 'someone@example.com', github), false);
  assert.equal(isLandedDependencySquash(oid, bot, 'someone@example.com'), false);
  assert.equal(landedAuthors.has(bot), false);
  assert.equal(landedAuthors.has(github), false);
});
