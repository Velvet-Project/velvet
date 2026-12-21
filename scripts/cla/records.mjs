import { createHash } from 'node:crypto';
import { lstatSync, readFileSync, realpathSync } from 'node:fs';
import { isAbsolute, join, sep } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { fileURLToPath } from 'node:url';
import { repo, validId } from '../ci/contributors.mjs';

export const version = '1.0';
export const revision = 'e93d2a1bf4610deb74683b6ebbd67d48aad952f8';
export const digest = 'f4ebfc3c18d72f965c0407bc7f67e2446efaa8cc3af460c3c3625f95fe84cadc';
export const agreement = `https://github.com/${repo}/blob/${revision}/CLA.md`;
export const assent = `I sign the Velvet Individual Contributor License Agreement v${version} with Velvet Project LLC, including commercial relicensing`;
export function signature(capacity, commit) {
  const role = capacity === 'individual' ? 'on my own behalf' : 'on behalf of an organization';
  return `${assent}, ${role}. Use my name and email from commit ${commit}.`;
}

const root = realpathSync(fileURLToPath(new URL('../../', import.meta.url)));
export function verifyAgreement(bytes = readFileSync(join(root, 'CLA.md'))) {
  if (createHash('sha256').update(bytes).digest('hex') !== digest) throw new Error('CLA revision differs from reviewed text');
}

// No directory creation or fallback inside the checkout. The operator provisions
// a private directory and backs it up separately from the application.
export function openRecords(dir, { readOnly = false } = {}) {
  if (!dir || !isAbsolute(dir)) throw new Error('Set CLA_DATA_DIR to an absolute path');
  const path = realpathSync(dir);
  const info = lstatSync(path);
  if (!info.isDirectory() || info.uid !== process.getuid() || (info.mode & 0o077) || path === root || path.startsWith(root + sep))
    throw new Error('Use a private directory outside the checkout (0700)');
  const file = join(path, 'signatures.sqlite');
  const stat = lstatSync(file, { throwIfNoEntry: false });
  if (!stat && readOnly) return { lookup: () => 'missing', close() {} };
  if (stat && (!stat.isFile() || stat.uid !== info.uid || (stat.mode & 0o077))) throw new Error('Unsafe signature file');
  const mask = process.umask(0o077);
  let db;
  try {
    db = new DatabaseSync(file, { readOnly, timeout: 5000 });
  } finally {
    process.umask(mask);
  }
  if (!readOnly) db.exec(`
    CREATE TABLE IF NOT EXISTS signatures (
      account INTEGER NOT NULL, digest TEXT NOT NULL, version TEXT NOT NULL,
      revision TEXT NOT NULL, login TEXT NOT NULL, name TEXT NOT NULL, email TEXT NOT NULL,
      accepted TEXT NOT NULL, signed_at TEXT NOT NULL, proof TEXT NOT NULL UNIQUE, commit_oid TEXT NOT NULL,
      capacity TEXT NOT NULL CHECK (capacity IN ('individual','organization')),
      reference TEXT, approved_at TEXT,
      PRIMARY KEY (account,digest,capacity)
    ) STRICT;
  `);
  const status = db.prepare(`
    SELECT CASE WHEN capacity='individual' OR reference IS NOT NULL THEN 'signed' ELSE 'pending' END AS result,
      capacity, commit_oid, accepted
    FROM signatures
    WHERE account=? AND digest=? AND revision=? AND version=?
    ORDER BY (capacity='organization') DESC
  `);
  const lookup = id => {
    const row = status.get(id, digest, revision, version);
    if (!row) return 'missing';
    if (row.accepted !== signature(row.capacity, row.commit_oid)) throw new Error('Signature text mismatch');
    return row.result;
  };
  return {
    lookup,
    sign({ id, login, proof, createdAt, commit, name, email, capacity, accepted }) {
      if (!validId(id) || !login || !proof || !Number.isFinite(Date.parse(createdAt)) ||
          !/^[0-9a-f]{40}$/.test(commit) || accepted !== signature(capacity, commit) ||
          !['individual','organization'].includes(capacity) ||
          !name || name.length > 160 || !name.trim() || /[\x00-\x1f\x7f]/.test(name) ||
          !email || email.length > 254 || !/^[^@\s\x00-\x1f\x7f]+@[^@\s\x00-\x1f\x7f]+\.[^@\s\x00-\x1f\x7f]+$/.test(email))
        throw new Error('Invalid acceptance');
      db.prepare(`INSERT INTO signatures
        (account,digest,version,revision,login,name,email,accepted,signed_at,proof,commit_oid,capacity)
        VALUES (?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(account,digest,capacity) DO NOTHING`)
        .run(id, digest, version, revision, login, name.trim(), email, accepted, createdAt, proof, commit, capacity);
      return lookup(id);
    },
    approve(id, reference) {
      if (!validId(id) || lookup(id) !== 'pending' || !/^[A-Za-z0-9_-]{1,80}$/.test(reference ?? ''))
        throw new Error('Expected a pending account and a private evidence reference');
      db.prepare(`UPDATE signatures SET reference=?, approved_at=?
        WHERE account=? AND digest=? AND capacity='organization' AND reference IS NULL`)
        .run(reference, new Date().toISOString(), id, digest);
    },
    close: () => db.close(),
  };
}
