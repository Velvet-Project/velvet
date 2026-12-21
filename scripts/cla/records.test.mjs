import assert from 'node:assert/strict';
import { test } from 'node:test';
import { chmodSync, mkdtempSync, readdirSync, rmSync, statSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { openRecords, revision, signature, verifyAgreement } from './records.mjs';

const commit = 'a'.repeat(40);
const actor = { id: 42, login: 'octocat', proof: 'test-proof', commit, createdAt: '2026-12-01T12:00:00Z' };
const fields = { name: 'Example User', email: 'user@example.org', capacity: 'individual', accepted: signature('individual', commit) };
function fixture(t) {
  const dir = mkdtempSync(join(tmpdir(), 'cla-test-'));
  const store = openRecords(dir);
  t.after(() => { store.close(); rmSync(dir, { recursive: true }); });
  return { dir, store };
}

test('only the reviewed bytes can be accepted, and only into private storage', t => {
  verifyAgreement();
  assert.throws(() => verifyAgreement('Different terms'));
  assert.throws(() => openRecords('.'));
  const { dir } = fixture(t);
  assert.equal(statSync(join(dir, 'signatures.sqlite')).mode & 0o077, 0);
  chmodSync(dir, 0o755);
  assert.throws(() => openRecords(dir));
});

test('the first read-only check leaves private storage empty', t => {
  const dir = mkdtempSync(join(tmpdir(), 'cla-empty-'));
  t.after(() => rmSync(dir, { recursive: true }));
  const store = openRecords(dir, { readOnly: true });
  assert.equal(store.lookup(42), 'missing');
  store.close();
  assert.deepEqual(readdirSync(dir), []);
});

test('requires explicit acceptance and contact details, records once per account and agreement', t => {
  const { dir, store } = fixture(t);
  for (const bad of [{ name: ' ' }, { email: 'x' }, { capacity: null }, { accepted: '' }, { accepted: 'v1' }])
    assert.throws(() => store.sign({ ...actor, ...fields, ...bad }));
  assert.equal(store.lookup(42), 'missing');
  assert.equal(store.sign({ ...actor, ...fields }), 'signed');
  assert.equal(store.sign({ ...actor, ...fields, login: 'renamed', name: 'Other' }), 'signed');
  assert.throws(() => store.sign({ ...actor, ...fields, id: 43 }));
  const reader = openRecords(dir, { readOnly: true });
  assert.equal(reader.lookup(42), 'signed');
  assert.equal(reader.lookup(43), 'missing');
  reader.close();
  const db = new DatabaseSync(join(dir, 'signatures.sqlite'));
  const rows = db.prepare('SELECT * FROM signatures').all();
  assert.equal(rows.length, 1);
  assert.equal(rows[0].revision, revision);
  assert.equal(rows[0].accepted, fields.accepted);
  assert.equal(rows[0].name, fields.name);
  assert.equal(rows[0].email, fields.email);
  assert.equal(rows[0].signed_at, actor.createdAt);
  assert.equal(rows[0].commit_oid, commit);
  db.exec("UPDATE signatures SET accepted='different terms'");
  assert.throws(() => store.lookup(42), /mismatch/);
  db.exec("UPDATE signatures SET digest='old'");
  assert.equal(store.lookup(42), 'missing');
  db.close();
});

test('re-signing cannot bypass organization review', t => {
  const { store } = fixture(t);
  assert.equal(store.sign({ ...actor, ...fields, capacity: 'organization', accepted: signature('organization', commit) }), 'pending');
  assert.throws(() => store.sign({ ...actor, ...fields }), /UNIQUE/);
  assert.equal(store.sign({ ...actor, ...fields, proof: 'second-comment' }), 'pending');
  assert.throws(() => store.approve(42, ''));
  assert.throws(() => store.approve(43, 'legal-2'));
  store.approve(42, 'legal-2');
  assert.equal(store.lookup(42), 'signed');
});
