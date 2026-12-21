import assert from 'node:assert/strict';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { github, reconcile } from './check.mjs';
import { agreement, openRecords, signature } from './records.mjs';

const sha = 'b'.repeat(40);
const user = { id: 32, login: 'example', type: 'User' };
const coauthor = { id: 33, login: 'another', type: 'User' };
const actor = user => ({ user: { databaseId: user.id }, name: user.login, email: user.login + '@example.org' });
const comment = (author, capacity = 'individual') => ({
  author: { login: author.login, databaseId: author.id },
  url: 'https://github.com/Velvet-Project/velvet/pull/10#issuecomment-' + author.id,
  body: signature(capacity, sha), createdAt: '2026-12-10T00:00:00Z', lastEditedAt: null, isMinimized: false,
});
const page = nodes => ({ nodes, totalCount: nodes.length, pageInfo: { hasNextPage: false } });

test('the published signing examples match the reviewed revision and both accepted statements', () => {
  const guide = readFileSync(new URL('../../CONTRIBUTING.md', import.meta.url), 'utf8');
  assert.ok(guide.includes(agreement));
  const example = guide.match(/^   (I sign .+COMMIT_ID\.)$/m)?.[1].replace('COMMIT_ID', sha);
  assert.equal(example, signature('individual', sha));
  const [, from, to] = guide.match(/replace `([^`]+)` with `([^`]+)`/) ?? [];
  assert.equal(example.replace(from, to), signature('organization', sha));
});

function fixture(t) {
  const dir = mkdtempSync(join(tmpdir(), 'velvet-cla-'));
  const store = openRecords(dir);
  t.after(() => { store.close(); rmSync(dir, { recursive: true }); });
  const f = {
    pulls: [{ number: 10, head: { sha }, user, labels: [{ name: 'invited' }] }],
    comments: [comment(user)], authors: [actor(user)], head: sha, statuses: [],
    terms: readFileSync(new URL('../../CLA.md', import.meta.url)),
  };
  const api = async (path, request) => {
    if (path.endsWith('/contents/CLA.md?ref=main'))
      return { encoding: 'base64', content: f.terms.toString('base64') };
    if (path.endsWith('/pulls?state=open&per_page=100&page=1')) return f.pulls;
    if (path.endsWith('/permission')) return { user, role_name: 'read' };
    if (path.startsWith('/search/')) return { items: [], incomplete_results: false };
    if (path.endsWith('/commits/' + sha)) return f.restCommit;
    if (path === '/graphql') {
      const commits = page([{ commit: { oid: sha, authors: page(f.authors) } }]);
      if (f.truncated) commits.nodes[0].commit.authors.totalCount++;
      const pullRequest = { state: 'OPEN', headRefOid: f.head, author: { databaseId: f.pulls[0].user.id }, commits,
        comments: page(f.comments) };
      return { data: { repository: { pullRequest } } };
    }
    if (path.endsWith('/statuses?per_page=100')) return f.statuses;
    if (path.endsWith('/statuses/' + sha)) {
      const status = { ...request, creator: { login: 'velvet-project-ci[bot]' } };
      f.statuses.unshift(status);
      return status;
    }
    throw new Error('Unexpected API call');
  };
  return Object.assign(f, { store, run: (publish = true) => reconcile({ api, store, publish }) });
}

test('a dry run cannot enroll anyone or publish a status', async t => {
  const f = fixture(t);
  assert.equal((await f.run(false)).signature, 1);
  assert.equal(f.store.lookup(user.id), 'missing');
  assert.deepEqual(f.statuses, []);
});

function renovate(t) {
  const f = fixture(t);
  f.pulls[0].user = { id: 29139614, login: 'renovate[bot]', type: 'Bot' };
  f.pulls[0].head = { sha, repo: { id: 1476115315 }, ref: 'renovate/image-digests' };
  f.pulls[0].labels = [];
  f.authors = [{ user: null, email: 'velvet-project@users.noreply.github.com' }];
  f.restCommit = { sha, author: { id: 314874404 }, committer: { id: 314874404 }, parents: [{}] };
  return f;
}

test('project Renovate updates get an automation status without a signature', async t => {
  const f = renovate(t);
  assert.equal((await f.run()).automation, 1);
  assert.equal(f.statuses[0].state, 'success');
  assert.match(f.statuses[0].description, /Renovate/);
  assert.equal(f.store.lookup(user.id), 'missing');
  assert.equal(f.store.lookup(29139614), 'missing');
});

test('a lookalike, fork, mixed authorship or outside commit cannot inherit the bot result', async t => {
  for (const change of [
    f => f.pulls[0].user.id++,
    f => f.pulls[0].user.type = 'User',
    f => f.pulls[0].head.repo.id++,
    f => f.pulls[0].head.ref = 'other',
    f => f.authors.push(actor(coauthor)),
    f => f.restCommit.author.id++,
    f => f.restCommit.committer.id++,
    f => f.restCommit.parents.push({}),
    f => f.restCommit.sha = 'd'.repeat(40),
    f => f.pulls.push({ ...f.pulls[0], number: 11, user }),
  ]) {
    const f = renovate(t);
    change(f);
    await f.run();
    assert.notEqual(f.statuses[0].state, 'success');
  }
});

test('one comment per contributor, with private details kept out of the status', async t => {
  const f = fixture(t);
  f.authors.push(actor(coauthor));
  assert.equal((await f.run()).signature, 1);
  assert.equal(f.statuses[0].state, 'failure');
  f.comments.push(comment(coauthor));
  assert.equal((await f.run()).success, 1);
  assert.equal(f.statuses[0].state, 'success');
  assert.doesNotMatch(JSON.stringify(f.statuses), /example|another|issuecomment|@/);
  f.comments = [];
  f.pulls[0].number++;
  assert.equal((await f.run()).posted, 0);
  assert.equal(f.statuses.length, 2);
});

test('quoted, edited, hidden, unrelated and wrong-version signatures do not enroll', async t => {
  const f = fixture(t);
  const c = comment(user);
  f.comments = [
    { ...c, body: '> ' + c.body },
    { ...c, lastEditedAt: c.createdAt },
    { ...c, isMinimized: true },
    { ...c, url: c.url.replace('/10#', '/11#') },
    { ...c, body: c.body.replace('v1.0', 'v0.9') },
    { ...c, body: c.body.replace(sha, 'd'.repeat(40)) },
    { ...c, body: c.body.replace(', including commercial relicensing', '') },
    comment(coauthor),
  ];
  assert.equal((await f.run()).signature, 1);
  assert.equal(f.store.lookup(user.id), 'missing');
  assert.equal(f.store.lookup(coauthor.id), 'missing');
});

test('an employer contribution waits for a private approval', async t => {
  const f = fixture(t);
  f.comments = [comment(user, 'organization')];
  assert.equal((await f.run()).signature, 1);
  assert.equal(f.store.lookup(user.id), 'pending');
  f.store.approve(user.id, 'permission-7');
  assert.equal((await f.run()).success, 1);
});

test('a later organization declaration takes precedence over a personal grant', async t => {
  const f = fixture(t);
  assert.equal((await f.run()).success, 1);
  f.comments.push({ ...comment(user, 'organization'), url: f.comments[0].url + '9' });
  assert.equal((await f.run()).signature, 1);
  assert.equal(f.store.lookup(user.id), 'pending');
  assert.equal(f.statuses[0].state, 'failure');
});

test('a second PR on the same SHA cannot override a missing invitation', async t => {
  const f = fixture(t);
  f.pulls.push({ ...f.pulls[0], number: 11, labels: [] });
  assert.equal((await f.run()).invitation, 1);
  assert.equal(f.statuses.length, 1);
  assert.equal(f.statuses[0].state, 'failure');
  f.pulls.pop();
  assert.equal((await f.run()).success, 1);
  f.pulls[0].labels = [];
  assert.equal((await f.run()).invitation, 1);
});

test('unlinked authors, a stale head and truncated responses need manual review', async t => {
  const f = fixture(t);
  f.head = 'a'.repeat(40);
  assert.equal((await f.run()).error, 1);
  f.head = sha;
  f.truncated = true;
  assert.equal((await f.run()).error, 1);
  f.truncated = false;
  f.authors.push({ user: null });
  assert.equal((await f.run()).error, 1);
  assert.equal(f.store.lookup(user.id), 'missing');
  assert.equal(f.statuses[0].state, 'error');
});

test('a changed CLA on main stops enrollment and publishing', async t => {
  const f = fixture(t);
  f.terms = Buffer.from('version 2');
  await assert.rejects(f.run(), /reviewed text/);
  assert.equal(f.store.lookup(user.id), 'missing');
  assert.deepEqual(f.statuses, []);
});

test('reject personal tokens, partial GraphQL results and redirects', async () => {
  assert.throws(() => github('personal'), /installation/);
  const api = github('ghs_synthetic', async (url, init) => {
    assert.equal(url, 'https://api.github.com/graphql');
    assert.equal(init.redirect, 'error');
    return Response.json({ errors: ['partial'], data: {} });
  });
  await assert.rejects(api('/graphql', {}), /Incomplete/);
});
