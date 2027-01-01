export const repo = 'Velvet-Project/velvet';
export const validId = id => Number.isSafeInteger(id) && id > 0;

// A maintainer landed these contributions without a merged GitHub PR.
// This recognizes prior work only. It never establishes a license grant.
const landed = new Map([[679864, 'zenjabba']]);
export const landedAuthors = new Set(Array.from(landed,
  ([id, login]) => `${id}+${login}@users.noreply.github.com`));

// GitHub squashed Renovate PRs #88–92 using its own committer. This records
// only the five reviewed objects. It grants neither account contributor status.
const dependencySquashes = new Set([
  '8020d6c6a93dbe37517f388f4cb777a437c5f5fa', // #88
  '4bfcd8f64112f5604f12e0192c5eb80404853f4e', // #89
  'c38e16439222b9d04e74dade8f1ee8095ae56576', // #90
  '2cd1f9193b4167628606ae7820e5f65e9f48cdf6', // #91
  '0f1c4be8c4afa274bd6806f8c5988d9c2790efb7', // #92
]);

export function isLandedDependencySquash(oid, author, committer) {
  return dependencySquashes.has(oid) &&
    author === '29139614+renovate[bot]@users.noreply.github.com' &&
    committer === 'noreply@github.com';
}

// The committer rule is for landed history. Outside contributors must use
// their own identities on proposed commits. Pushes still audit all of HEAD.
export function historyRef(env) {
  if (env.GITHUB_EVENT_NAME !== 'pull_request') return 'HEAD';
  const sha = env.VELVET_CI_PULL_REQUEST_BASE;
  if (!/^[0-9a-f]{40}$/.test(sha ?? '')) throw new Error('Missing or invalid pull request base');
  return sha;
}

export async function assess(pr, api) {
  const user = pr.user;
  if (!validId(user?.id) || !user.login) throw new Error('Missing PR author');
  if (landed.has(user.id) || pr.labels.some(label => label.name === 'invited')) return true;
  if (user.type !== 'User') return false;
  const permission = await api(`/repos/${repo}/collaborators/${encodeURIComponent(user.login)}/permission`);
  if (permission.user?.id !== user.id) throw new Error('Incomplete permission lookup');
  if (['triage', 'write', 'maintain', 'admin'].includes(permission.role_name)) return true;
  const query = `org:Velvet-Project is:pr is:merged author:${user.login}`;
  const result = await api(`/search/issues?q=${encodeURIComponent(query)}&per_page=10`);
  if (result.incomplete_results !== false) throw new Error('Incomplete contribution search');
  return result.items.some(item => item.user?.id === user.id && item.pull_request?.merged_at);
}
