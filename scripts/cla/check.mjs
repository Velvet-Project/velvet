import { assess, repo, validId } from '../ci/contributors.mjs';
import { assent, signature, verifyAgreement, version } from './records.mjs';

const project = `/repos/${repo}`;
const context = 'Velvet / Contributions';
const bot = 'velvet-project-ci[bot]';
const details = `https://github.com/${repo}/blob/main/CONTRIBUTING.md#licensing-of-contributions`;

// Only the trusted operator runs this code. Never check out a PR, follow
// contributor-supplied URLs or run with the installation token in fork CI.
export function github(token, fetcher = fetch) {
  if (!token?.startsWith('ghs_')) throw new Error('Expected a GitHub App installation token');
  return async (path, body) => {
    const response = await fetcher('https://api.github.com' + path, {
      method: body ? 'POST' : 'GET',
      headers: { authorization: `Bearer ${token}`, accept: 'application/vnd.github+json', 'content-type': 'application/json' },
      body: body ? JSON.stringify(body) : undefined,
      redirect: 'error', signal: AbortSignal.timeout(15000),
    });
    if (!response.ok) throw new Error(`GitHub API returned ${response.status}`);
    const result = await response.json();
    if (result.errors?.length) throw new Error('Incomplete GitHub API response');
    return result;
  };
}

const fields = {
  commits: 'commit { oid authors(first:20) { totalCount nodes { name email user { databaseId } } } }',
  comments: 'author { ... on User { databaseId login } } createdAt lastEditedAt isMinimized url body',
};

async function readAll(api, pr, field) {
  const query = `query($number:Int!, $after:String) {
    repository(owner:"Velvet-Project", name:"velvet") {
      pullRequest(number:$number) {
        state headRefOid author { ... on User { databaseId } ... on Bot { databaseId } }
        ${field}(first:50, after:$after) {
          totalCount pageInfo { hasNextPage endCursor } nodes { ${fields[field]} }
        }
      }
    }
  }`;
  const items = [];
  let after = null;
  for (;;) {
    const result = await api('/graphql', { query, variables: { number: pr.number, after } });
    const live = result.data.repository.pullRequest;
    if (live.state !== 'OPEN' || live.headRefOid !== pr.head.sha || live.author?.databaseId !== pr.user.id)
      throw new Error('Pull request changed or needs manual review');
    const { nodes, pageInfo, totalCount } = live[field];
    items.push(...nodes);
    if (!pageInfo.hasNextPage) {
      if (items.length !== totalCount) throw new Error('Incomplete pull request data');
      return items;
    }
    if (!nodes.length || !pageInfo.endCursor || items.length >= totalCount) throw new Error('Invalid page');
    after = pageInfo.endCursor;
  }
}

// Only an original, standalone comment by a GitHub-linked author can
// designate the commit from which to record that signer's contact details.
function acceptance(comment, pr, commits) {
  const { author, createdAt, lastEditedAt, isMinimized, url, body } = comment;
  const id = author?.databaseId;
  const prefix = `https://github.com/${repo}/pull/${pr.number}#issuecomment-`;
  if (lastEditedAt !== null || isMinimized !== false || !validId(id) || !body?.startsWith(assent) ||
      !url?.startsWith(prefix) || !/^[1-9]\d*$/.test(url.slice(prefix.length))) return;
  const commit = body.match(/ ([0-9a-f]{40})\.$/)?.[1];
  const authors = commits.get(commit);
  if (!authors) return;
  const matches = authors.filter(actor => actor.user?.databaseId === id);
  if (matches.length !== 1) return;
  for (const capacity of ['individual', 'organization']) {
    if (body === signature(capacity, commit)) {
      return { id, login: author.login, createdAt, proof: url, commit, capacity,
        name: matches[0].name, email: matches[0].email, accepted: body };
    }
  }
}

// Commits are unsigned, so this can only reject. It never proves who wrote one.
async function requireProjectCommit(api, { oid, authors }) {
  if (authors.totalCount !== 1 || authors.nodes.length !== 1 ||
      authors.nodes[0].email !== 'velvet-project@users.noreply.github.com')
    throw new Error('Mixed or unexpected automation authors');
  // GraphQL leaves the project noreply actor unlinked. Verify both
  // account IDs through GitHub's commit endpoint as well.
  const commit = await api(`${project}/commits/${oid}`);
  if (commit.sha !== oid || commit.parents.length !== 1 ||
      commit.author?.id !== 314874404 || commit.committer?.id !== 314874404)
    throw new Error('Unexpected automation commit');
}

async function review(api, store, pr, publish) {
  // The project's own App. Any mismatch is an error, never the signature path:
  // the App cannot sign, and no label may make its PR eligible.
  if (pr.user?.id === 342822912) {
    // Another base branch could already hold an outside commit that the PR does not list.
    if (pr.user.type !== 'Bot' || pr.user.login !== bot || pr.head.repo?.id !== 1476115315 ||
        pr.base?.repo?.id !== 1476115315 || pr.base.ref !== 'main')
      throw new Error('Unexpected App pull request');
    const rows = await readAll(api, pr, 'commits');
    const oids = new Set(rows.map(({ commit }) => commit.oid));
    if (oids.size !== rows.length || !oids.has(pr.head.sha)) throw new Error('Incomplete commit list');
    for (const { commit } of rows) await requireProjectCommit(api, commit);
    return { invited: true, ids: [], automation: true, app: true };
  }
  // renovate.json uses the project Git author. Restrict automation to the
  // installed bot's own branches and a single project-authored update.
  if (pr.user?.type === 'Bot' && pr.user.id === 29139614 && pr.user.login === 'renovate[bot]' &&
      pr.head.repo?.id === 1476115315 && pr.head.ref?.startsWith('renovate/')) {
    const rows = await readAll(api, pr, 'commits');
    const commit = rows[0]?.commit;
    if (rows.length !== 1 || commit.oid !== pr.head.sha) throw new Error('Unexpected automation commits');
    await requireProjectCommit(api, commit);
    return { invited: true, ids: [], automation: true };
  }
  if (!await assess(pr, api)) return { invited: false, ids: [] };
  const ids = new Set([pr.user.id]);
  const commits = new Map();
  for (const { commit } of await readAll(api, pr, 'commits')) {
    const { oid, authors } = commit;
    if (commits.has(oid) || !authors.nodes.length || authors.nodes.length !== authors.totalCount)
      throw new Error('Incomplete author list');
    commits.set(oid, authors.nodes);
    for (const author of authors.nodes) ids.add(author.user?.databaseId);
  }
  if (!commits.has(pr.head.sha) || ![...ids].every(validId)) throw new Error('Unlinked author or missing head');
  // A prior personal signature cannot clear a later employer declaration.
  if (publish) {
    for (const comment of await readAll(api, pr, 'comments')) {
      const record = acceptance(comment, pr, commits);
      if (record) store.sign(record);
    }
  }
  return { invited: true, ids };
}

const descriptions = {
  success: `Contributor eligibility and CLA v${version} confirmed.`,
  automation: 'Project Renovate update. No external contributor signature required.',
  app: 'Velvet Project app pull request. No external contributor signature required.',
  invitation: 'Maintainer invitation required. See the contribution guide.',
  signature: `CLA v${version} required. See the contribution guide.`,
  error: 'Verification incomplete. Maintainer review required.',
};

async function post(api, sha, outcome) {
  const state = ['automation', 'app'].includes(outcome) ? 'success' : ['success', 'error'].includes(outcome) ? outcome : 'failure';
  const payload = { state, context, description: descriptions[outcome], target_url: details };
  const recent = await api(`${project}/commits/${sha}/statuses?per_page=100`);
  const last = recent.find(s => s.context === context);
  if (last?.creator?.login === bot && Object.keys(payload).every(k => last[k] === payload[k])) return false;
  const status = await api(`${project}/statuses/${sha}`, payload);
  if (status.creator?.login !== bot || status.state !== state) throw new Error('Unexpected status response');
  return true;
}

export async function reconcile({ api, store, publish = false }) {
  verifyAgreement();
  const remote = await api(`${project}/contents/CLA.md?ref=main`);
  if (remote.encoding !== 'base64') throw new Error('Cannot confirm agreement on main');
  verifyAgreement(Buffer.from(remote.content, 'base64'));

  // A status belongs to a SHA. Combine all PRs sharing that head so that
  // an eligible PR can never overwrite a failing one with a green status.
  const groups = new Map();
  for (let page = 1; ; page++) {
    const pulls = await api(`${project}/pulls?state=open&per_page=100&page=${page}`);
    if (!Array.isArray(pulls)) throw new Error('Missing PR list');
    for (const pr of pulls) {
      const sha = pr.head.sha;
      if (!/^[a-f0-9]{40}$/.test(sha) || !validId(pr.number)) throw new Error('Invalid PR');
      if (!groups.has(sha)) groups.set(sha, []);
      groups.get(sha).push(pr);
    }
    if (pulls.length < 100) break;
  }
  const results = { success: 0, automation: 0, app: 0, invitation: 0, signature: 0, error: 0, posted: 0 };
  const reviews = new Map();
  for (const [sha, pulls] of groups) {
    const checks = [];
    for (const pr of pulls) {
      try {
        checks.push(await review(api, store, pr, publish));
      } catch {
        // Do not expose GitHub responses, authors or database errors in CI.
        checks.push(null);
      }
    }
    reviews.set(sha, checks);
  }
  for (const [sha, checks] of reviews) {
    let outcome = 'success';
    if (checks.includes(null)) outcome = 'error';
    else if (checks.some(check => !check.invited)) outcome = 'invitation';
    else if (checks.every(check => check.automation)) outcome = checks.some(check => check.app) ? 'app' : 'automation';
    else if (checks.some(check => [...check.ids].some(id => store.lookup(id) !== 'signed'))) outcome = 'signature';
    if (publish && await post(api, sha, outcome)) results.posted++;
    results[outcome]++;
  }
  return results;
}
