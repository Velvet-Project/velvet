export const repo = 'Velvet-Project/velvet';
export const validId = id => Number.isSafeInteger(id) && id > 0;

// A maintainer landed these contributions without a merged GitHub PR.
// This recognizes prior work only. It never establishes a license grant.
const landed = new Map([[679864, 'zenjabba']]);
export const landedAuthors = new Set(Array.from(landed,
  ([id, login]) => `${id}+${login}@users.noreply.github.com`));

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
