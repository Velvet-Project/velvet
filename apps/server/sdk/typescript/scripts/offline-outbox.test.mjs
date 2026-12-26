import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { IDBFactory } from 'fake-indexeddb';
import { AccountSyncOutbox, AccountSyncTransportError, IndexedDBOfflineStorage } from '../dist/index.js';
const factory = new IDBFactory();
const storage = new IndexedDBOfflineStorage('outbox-fixture', factory);
const scope = { server: 'https://velvet.example', environment: 'production', account: 'account-a' };
const policy = JSON.parse(await readFile(new URL('../../../api/fixtures/offline-cache-policy.json', import.meta.url), 'utf8'));
const authority = { policy, serverStorage: true };
// Core reports the account's clear generations in every account-sync answer.
const G = Object.fromEntries(['resume', 'scene_favorites', 'entity_favorites.performers', 'entity_favorites.studios', 'entity_favorites.tags', 'playlists', 'history', 'settings', 'recommendation_feedback', 'release_following'].map(key => [key, 0]));
const rev = digit => 'v1:' + 'a'.repeat(32) + ':' + digit.repeat(64);
const favorite = { kind: 'scene_favorite', libraryId: 'library-a', id: 'scene-a' };
try {
  const outbox = new AccountSyncOutbox(scope, storage);
  const firstID = await outbox.enqueue(favorite, { favorite: true }, rev('1'), authority, 1000, 0);
  await outbox.enqueue(favorite, { favorite: false }, rev('1'), authority, 1001, 0);
  const deviceOnly = { ...authority, serverStorage: false };
  for (const operation of [
    () => outbox.pending(deviceOnly, 1001),
    () => outbox.retry(firstID, deviceOnly, 1001),
    () => outbox.resolve(firstID, 'useServer', deviceOnly, 1001),
    () => outbox.discard(firstID, deviceOnly, 1001),
  ]) await assert.rejects(operation, error => error.code === 'denied', 'device-only home must not read or mutate the server journal');
  assert.equal((await outbox.pending(authority, 1001)).length, 2, 'denied journal operations changed pending server intent');

  const requests = [];
  await outbox.flush(async input => { requests.push(input); throw new AccountSyncTransportError('network'); }, () => authority, () => 1002);
  const restarted = new AccountSyncOutbox(scope, storage);
  const waiting = await restarted.pending(authority, 1003);
  assert.equal(waiting[0].id, firstID);
  assert.equal(waiting[0].state, 'pending');
  assert.equal(waiting[0].attempts, 1);
  await restarted.flush(async input => { requests.push(input); return { status: 'applied', clearGenerations: G, revision: rev('2') }; }, () => authority, () => 1003);
  assert.equal(requests.length, 1, 'restart must preserve retry backoff');
  await restarted.retry(firstID, authority, 1004);
  assert.equal(await restarted.flush(async input => { requests.push(input); return { status: 'applied', clearGenerations: G, revision: rev('2') }; }, () => authority, () => 1004, 1), 1);
  const children = await restarted.pending(authority, 1005);
  assert.equal(children[0].expectedRevision, rev('2'));
  assert.equal(children[0].predecessor, null);
  await restarted.flush(async input => { requests.push(input); return { status: 'applied', clearGenerations: G, revision: rev('3') }; }, () => authority, () => 1005);
  assert.equal(requests[0].operationId, requests[1].operationId, 'unknown write outcome must retry the original identity');
  assert.deepEqual(requests.map(input => input.value), [{ favorite: true }, { favorite: true }, { favorite: false }]);
  assert.equal(requests[2].expectedRevision, rev('2'));
  assert.deepEqual(await restarted.pending(authority, 1006), []);

  const settings = { kind: 'setting', id: 'visual' };
  const conflicting = await restarted.enqueue(settings, { value: { theme: 'dark' } }, rev('1'), authority, 2000, 0);
  await restarted.flush(async () => ({ status: 'conflict', clearGenerations: G, revision: rev('4'), value: { value: { theme: 'light' } } }), () => authority, () => 2001);
  let calls = 0;
  await restarted.flush(async () => { calls++; return { status: 'applied', clearGenerations: G, revision: rev('5') }; }, () => authority, () => 2002);
  assert.equal(calls, 0, 'conflicting intent cannot silently rebase');
  await restarted.resolve(conflicting, 'keepLocal', authority, 2003);
  await restarted.flush(async input => {
    assert.notEqual(input.operationId, conflicting);
    assert.equal(input.expectedRevision, rev('4'));
    assert.deepEqual(input.value, { value: { theme: 'dark' } });
    return { status: 'applied', clearGenerations: G, revision: rev('5') };
  }, () => authority, () => 2004);
  const resume = { kind: 'resume', id: 'scene-a', libraryId: 'library-a' };
  await restarted.enqueue(resume, { positionMs: 100000, durationMs: 200000 }, rev('1'), authority, 3000, 0);
  await restarted.enqueue(resume, { positionMs: 5000, durationMs: 200000 }, rev('1'), authority, 3001, 0);
  const progress = await restarted.pending(authority, 3002);
  assert.equal(progress.length, 1);
  assert.equal(progress[0].value.positionMs, 5000, 'unsent replay intent must not use maximum position');
  await restarted.clear();

  // A settings field patch is computed over the latest queued intent in the same journal
  // write, and a conflict applies the patch again over the server's document.
  await assert.rejects(() => restarted.enqueuePatch(favorite, { set: { favorite: true } }, authority, 5000, 0),
    error => error.code === 'denied', 'only settings documents take field patches');
  const revN = count => 'v1:' + 'a'.repeat(32) + ':' + count.toString(16).padStart(64, '0');
  const settingsServer = initial => {
    const server = { value: initial, count: 100, sent: [] };
    server.revision = () => revN(server.count);
    server.document = () => (server.value ? { value: server.value, updatedAt: '2026-01-02T00:00:00Z' } : null);
    server.read = async () => ({ status: 'read', clearGenerations: G, revision: server.revision(), value: server.document() });
    server.write = value => { server.value = value; server.count++; };
    server.apply = async input => {
      server.sent.push(input);
      if (input.expectedRevision !== server.revision()) return { status: 'conflict', clearGenerations: G, revision: server.revision(), value: server.document() };
      server.write(input.value.value);
      return { status: 'applied', clearGenerations: G, revision: server.revision() };
    };
    return server;
  };

  // With no known document the patch is still kept. Flush holds it until a read succeeds;
  // the read applies it over the document read, and it is sent as an ordinary write.
  let server = settingsServer({ theme: 'dark', size: 'small' });
  const unbased = await restarted.enqueuePatch(settings, { set: { blur: true } }, authority, 5000, 0);
  let queued = await restarted.pending(authority, 5000);
  assert.equal(queued[0].id, unbased.id);
  assert.equal(queued[0].sequence, unbased.sequence, 'enqueuePatch reports the sequence it assigned');
  assert.equal(queued[0].unbased, true, 'a patch with no known document is kept, unbased');
  assert.equal(queued[0].expectedRevision, null, 'an unbased patch names no revision');
  assert.deepEqual(await restarted.awaitingRead(authority, 5000), [settings]);
  await restarted.flush(server.apply, () => authority, () => 5001);
  assert.equal(server.sent.length, 0, 'an unbased patch is not sent before a read');
  await assert.rejects(() => restarted.refresh(settings, async () => { throw new AccountSyncTransportError('network'); }, () => authority, () => 5001));
  assert.equal((await restarted.pending(authority, 5001))[0].unbased, true, 'a failed read leaves the patch queued');
  await restarted.refresh(settings, server.read, () => authority, () => 5001);
  queued = await restarted.pending(authority, 5001);
  assert.equal(queued[0].unbased, undefined);
  assert.equal(queued[0].expectedRevision, server.revision(), 'a read bases the patch on the revision it read');
  await restarted.flush(server.apply, () => authority, () => 5001);
  assert.deepEqual(server.value, { theme: 'dark', size: 'small', blur: true }, 'an unbased patch keeps the server fields it did not set');
  assert.equal(server.sent.length, 1, 'a based patch is one ordinary write');

  // An applied patch leaves its value known under the receipt's revision: the next patch
  // needs no read, and a read sent before the apply cannot replace it.
  let releaseLateRead;
  const lateRead = restarted.refresh(settings, () => new Promise(resolve => { releaseLateRead = resolve; }), () => authority, () => 5002);
  while (!releaseLateRead) await new Promise(resolve => setImmediate(resolve));
  await restarted.enqueuePatch(settings, { set: { size: 'large' } }, authority, 5003, 0);
  queued = await restarted.pending(authority, 5003);
  assert.equal(queued[0].expectedRevision, server.revision(), 'an applied patch keeps its document known');
  assert.equal(queued[0].unbased, undefined);
  await restarted.flush(server.apply, () => authority, () => 5004);
  releaseLateRead({ status: 'read', clearGenerations: G, revision: revN(1), value: { value: { theme: 'stale' }, updatedAt: '2026-01-01T00:00:00Z' } });
  assert.equal(await lateRead, null, 'a read whose ticket was taken answers nothing');
  assert.deepEqual((await restarted.snapshot(settings, authority, 5004)).value, { value: { theme: 'dark', size: 'large', blur: true } },
    'an older read must not replace an applied patch');
  assert.equal(server.sent.length, 2);

  // Two chained patches rebase over a conflicting server document.
  await restarted.refresh(settings, server.read, () => authority, () => 5005);
  const blurPatch = await restarted.enqueuePatch(settings, { set: { blur: false } }, authority, 5006, 0);
  await restarted.enqueuePatch(settings, { set: { size: 'medium' } }, authority, 5007, 0);
  assert.deepEqual((await restarted.pending(authority, 5008)).map(entry => entry.value),
    [{ value: { theme: 'dark', size: 'large', blur: false } }, { value: { theme: 'dark', size: 'medium', blur: false } }]);
  server.write({ theme: 'light', size: 'small', player: 'native' });
  server.sent = [];
  await restarted.flush(server.apply, () => authority, () => 5009);
  assert.deepEqual(server.value, { theme: 'light', size: 'medium', player: 'native', blur: false },
    'a conflicted patch must keep the server fields it did not change');
  assert.equal(server.sent.length, 3);
  assert.notEqual(server.sent[1].operationId, blurPatch.id, 'a rebased patch is new intent');
  assert.deepEqual(await restarted.pending(authority, 5010), []);

  // An only-missing patch never replaces a field, and queues nothing when none is missing.
  assert.equal(await restarted.enqueuePatch(settings, { set: { theme: 'dark' }, onlyMissing: true }, authority, 5011, 0), null);
  await restarted.enqueuePatch(settings, { set: { theme: 'dark', extra: 1 }, onlyMissing: true }, authority, 5012, 0);
  assert.deepEqual((await restarted.pending(authority, 5013))[0].value,
    { value: { theme: 'light', size: 'medium', player: 'native', blur: false, extra: 1 } }, 'an only-missing patch never replaces a field');
  await restarted.clear();

  // A patch is sent at most eight times; then it stays a visible conflict and is not resent.
  server = settingsServer({ theme: 'dark' });
  await restarted.refresh(settings, server.read, () => authority, () => 6000);
  const contested = await restarted.enqueuePatch(settings, { set: { size: 'small' } }, authority, 6001, 0);
  await restarted.enqueuePatch(settings, { set: { blur: true } }, authority, 6002, 0);
  const busy = async input => { server.write({ theme: 'other-' + server.count }); return server.apply(input); };
  await restarted.flush(busy, () => authority, () => 6003);
  assert.equal(server.sent.length, 8, 'a contested patch is sent exactly eight times');
  queued = await restarted.pending(authority, 6004);
  assert.equal(queued[0].state, 'conflict');
  await restarted.flush(busy, () => authority, () => 6005);
  assert.equal(server.sent.length, 8, 'a visible conflict is not resent');

  // Using the server's version drops only the conflicted change; a later patch stays,
  // applied over the server's document.
  await restarted.resolve(queued[0].id, 'useServer', authority, 6006);
  queued = await restarted.pending(authority, 6007);
  assert.equal(queued.length, 1, 'a later independent patch survives useServer');
  assert.equal(queued[0].predecessor, null);
  assert.equal(queued[0].expectedRevision, server.revision());
  assert.deepEqual(queued[0].value, { value: { ...server.value, blur: true } });
  await restarted.flush(server.apply, () => authority, () => 6008);
  assert.equal(server.value.blur, true);
  assert.equal(server.value.size, undefined, 'the server version replaced the conflicted change');
  assert.notEqual(contested, null);

  // Discarding a patch keeps later patches, applied over what came before it.
  await restarted.refresh(settings, server.read, () => authority, () => 6009);
  const discarded = await restarted.enqueuePatch(settings, { set: { size: 'huge' } }, authority, 6010, 0);
  await restarted.enqueuePatch(settings, { set: { player: 'native' } }, authority, 6011, 0);
  await restarted.discard(discarded.id, authority, 6012);
  queued = await restarted.pending(authority, 6013);
  assert.equal(queued.length, 1, 'a later independent patch survives discard');
  assert.equal(queued[0].expectedRevision, server.revision());
  assert.deepEqual(queued[0].value, { value: { ...server.value, player: 'native' } });
  await restarted.clear();

  // Discarding a patch that was already sent: it may have reached the server, so a later
  // patch is kept unbased and waits for a read.
  server = settingsServer({ theme: 'dark' });
  await restarted.refresh(settings, server.read, () => authority, () => 7000);
  const attempted = await restarted.enqueuePatch(settings, { set: { size: 'huge' } }, authority, 7001, 0);
  await restarted.enqueuePatch(settings, { set: { player: 'native' } }, authority, 7002, 0);
  await restarted.flush(async () => { throw new AccountSyncTransportError('network'); }, () => authority, () => 7003);
  assert.equal((await restarted.pending(authority, 7004))[0].attempts, 1);
  await restarted.discard(attempted.id, authority, 7004);
  queued = await restarted.pending(authority, 7005);
  assert.equal(queued.length, 1);
  assert.equal(queued[0].unbased, true, 'a patch after a discarded sent write waits for a read');
  await restarted.flush(server.apply, () => authority, () => 7006);
  assert.equal(server.sent.length, 0);
  await restarted.refresh(settings, server.read, () => authority, () => 7007);
  await restarted.flush(server.apply, () => authority, () => 7008);
  assert.deepEqual(server.value, { theme: 'dark', player: 'native' });
  await restarted.clear();

  // Keeping the local version of a conflicted patch starts a fresh run of eight sends.
  server = settingsServer({ theme: 'dark' });
  await restarted.refresh(settings, server.read, () => authority, () => 8000);
  await restarted.enqueuePatch(settings, { set: { size: 'small' } }, authority, 8001, 0);
  const contend = async input => { server.write({ theme: 'other-' + server.count }); return server.apply(input); };
  await restarted.flush(contend, () => authority, () => 8002);
  assert.equal(server.sent.length, 8);
  const [kept] = await restarted.pending(authority, 8003);
  await restarted.resolve(kept.id, 'keepLocal', authority, 8003);
  await restarted.flush(contend, () => authority, () => 8004);
  assert.equal(server.sent.length, 16, 'keeping the local version allows eight more sends');
  assert.equal((await restarted.pending(authority, 8005))[0].state, 'conflict');
  await restarted.clear();

  // List membership edits from two owners (two tabs) that read the same journal at once:
  // each storage read yields, so both journal writes start from the same revision and one
  // must be computed again over the other's edit.
  server = settingsServer({ theme: 'dark', excluded: { tags: [{ id: 'a', name: 'A' }] } });
  const yielding = {
    read: async (...args) => { const record = await storage.read(...args); await new Promise(resolve => setImmediate(resolve)); return record; },
    replace: (...args) => storage.replace(...args),
    payload: (...args) => storage.payload(...args),
  };
  const tabA = new AccountSyncOutbox(scope, yielding);
  const tabB = new AccountSyncOutbox(scope, yielding);
  await tabA.refresh(settings, server.read, () => authority, () => 9000);
  await Promise.all([
    tabA.enqueuePatch(settings, { set: {}, members: [{ field: 'excluded', list: 'tags', add: { id: 'b', name: 'B' } }] }, authority, 9001, 0),
    tabB.enqueuePatch(settings, { set: {}, members: [{ field: 'excluded', list: 'tags', add: { id: 'c', name: 'C' } }] }, authority, 9001, 0),
  ]);
  await tabA.flush(server.apply, () => authority, () => 9002);
  assert.deepEqual(server.value.excluded.tags.map(tag => tag.id), ['a', 'b', 'c'], 'two tabs adding to one list keep both additions');

  // A membership edit queued over a stale document is applied again over the server's on a
  // conflict: it never brings back an item removed elsewhere nor drops one added elsewhere.
  await tabA.enqueuePatch(settings, { set: {}, members: [{ field: 'excluded', list: 'tags', remove: 'a' }] }, authority, 9003, 0);
  server.write({ ...server.value, excluded: { tags: [{ id: 'b', name: 'B' }, { id: 'c', name: 'C' }, { id: 'd', name: 'D' }] } });
  await tabA.flush(server.apply, () => authority, () => 9004);
  assert.deepEqual(server.value.excluded.tags.map(tag => tag.id), ['b', 'c', 'd'], 'a stale remove keeps remote additions');
  await restarted.clear();

  // A membership edit with no known document waits for a read, then applies over it.
  server = settingsServer({ excluded: { tags: [{ id: 'z', name: 'Z' }] } });
  await restarted.enqueuePatch(settings, { set: {}, members: [{ field: 'excluded', list: 'tags', add: { id: 'y', name: 'Y' } }] }, authority, 9100, 0);
  assert.equal((await restarted.pending(authority, 9100))[0].unbased, true);
  await restarted.refresh(settings, server.read, () => authority, () => 9101);
  await restarted.flush(server.apply, () => authority, () => 9102);
  assert.deepEqual(server.value.excluded.tags.map(tag => tag.id), ['z', 'y']);
  await assert.rejects(() => restarted.enqueuePatch(settings, { set: {}, members: [{ field: 'excluded', list: 'tags' }] }, authority, 9103, 0),
    error => error.code === 'denied', 'a membership edit adds or removes');
  await assert.rejects(() => restarted.enqueuePatch(settings, { set: { excluded: { tags: [] } }, members: [{ field: 'excluded', list: 'tags', remove: 'z' }] }, authority, 9103, 0),
    error => error.code === 'denied', 'a field set by a patch cannot also take membership edits');
  // A whole value is never queued between field patches of the same document.
  await restarted.enqueuePatch(settings, { set: { theme: 'dark' } }, authority, 9104, 0);
  await assert.rejects(() => restarted.enqueue(settings, { value: { theme: 'whole' } }, null, authority, 9105, 0),
    error => error.code === 'invalid', 'a whole value cannot follow a queued field patch');
  await restarted.clear();

  // A retirement while a send's claim (or a read's ticket) is being written stops it before
  // any request starts: it can never go out with whatever session comes next.
  {
    let retireOnSending = null;
    const watching = {
      read: (...args) => storage.read(...args),
      replace: async (...args) => {
        const written = await storage.replace(...args);
        if (retireOnSending && new TextDecoder().decode(args[3]).includes('"state":"sending"')) { retireOnSending.retire(); retireOnSending = null; }
        return written;
      },
      payload: (...args) => storage.payload(...args),
    };
    const owner = new AccountSyncOutbox(scope, watching);
    await owner.refresh(settings, settingsServer({ theme: 'dark' }).read, () => authority, () => 9200);
    await owner.enqueuePatch(settings, { set: { blur: true } }, authority, 9201, 0);
    retireOnSending = owner;
    const sent = [];
    await assert.rejects(() => owner.flush(async (input, signal) => { sent.push(signal.aborted); return { status: 'applied', clearGenerations: G, revision: rev('9') }; },
      () => authority, () => 9202), error => error.code === 'closed');
    assert.deepEqual(sent, [], 'a send claimed before retirement must not start');

    // The account's authority can end while the claim is written (the session that owned it
    // is gone): the send must not start with whatever session comes next.
    const revoking = new AccountSyncOutbox(scope, storage);
    await revoking.clear();
    await revoking.refresh(settings, settingsServer({ theme: 'dark' }).read, () => authority, () => 9210);
    await revoking.enqueuePatch(settings, { set: { blur: true } }, authority, 9211, 0);
    let revoked = false;
    const claimWatch = new AccountSyncOutbox(scope, { ...watching, replace: async (...args) => {
      const written = await storage.replace(...args);
      if (new TextDecoder().decode(args[3]).includes('"state":"sending"')) revoked = true;
      return written;
    } });
    const revokedSends = [];
    await assert.rejects(() => claimWatch.flush(async () => { revokedSends.push(true); return { status: 'applied', clearGenerations: G, revision: rev('9') }; },
      () => { if (revoked) throw new AccountSyncTransportError('permission'); return authority; }, () => 9212),
      error => error.code === 'permission');
    assert.deepEqual(revokedSends, [], 'a send whose authority ended during its claim must not start');

    const reader = new AccountSyncOutbox(scope, { ...watching, replace: async (...args) => { const written = await storage.replace(...args); reader.retire(); return written; } });
    let reads = 0;
    await assert.rejects(() => reader.refresh(settings, async () => { reads++; return { status: 'read', clearGenerations: G, revision: rev('9'), value: null }; },
      () => authority, () => 9203), error => error.code === 'closed');
    assert.equal(reads, 0, 'a read ticketed before retirement must not start');
  }
  const fresh = new AccountSyncOutbox(scope, storage);
  await fresh.clear();

  // A field patch is refused while a whole value of the document is queued.
  await fresh.enqueue(settings, { value: { theme: 'whole' } }, rev('9'), authority, 9300, 0);
  await assert.rejects(() => fresh.enqueuePatch(settings, { set: { blur: true } }, authority, 9301, 0),
    error => error.code === 'invalid', 'a field patch cannot follow a queued whole value');
  await fresh.clear();

  // A stored patch this version cannot apply is quarantined, not fatal to every writer: it
  // keeps its stored patch, is never sent (even mid-lease) or retried, and the patches queued
  // after it proceed over what it followed.
  const quarantineServer = settingsServer({ theme: 'dark' });
  await fresh.refresh(settings, quarantineServer.read, () => authority, () => 9400);
  await fresh.enqueuePatch(settings, { set: { blur: true } }, authority, 9401, 0);
  await fresh.enqueuePatch(settings, { set: { size: 'large' } }, authority, 9401, 0);
  {
    const name = JSON.stringify([scope.server, scope.environment, scope.account]);
    const stored = await storage.read(name, 'outbox');
    const document = JSON.parse(new TextDecoder().decode(stored.data));
    document.entries[0].patch = { set: {}, members: [{ field: 'excluded', list: 'tags', bogus: true }] };
    document.entries[0].state = 'sending'; document.entries[0].leaseOwner = document.entries[0].id; document.entries[0].leaseUntil = 1;
    assert.ok(await storage.replace(name, 'outbox', stored.revision, new TextEncoder().encode(JSON.stringify(document)), new Map(), new Set()));
  }
  const [quarantined, following] = await fresh.pending(authority, 9402);
  assert.equal(quarantined.quarantined, true, 'an unusable stored patch is quarantined');
  assert.equal(quarantined.state, 'blocked');
  assert.equal(quarantined.failure, 'invalid');
  assert.deepEqual(quarantined.patch.members, [{ field: 'excluded', list: 'tags', bogus: true }], 'the stored patch is kept as it was');
  assert.equal(quarantined.leaseOwner, null, 'a quarantined change holds no sending lease');
  assert.equal(following.predecessor, null, 'a later patch no longer waits on the quarantined one');
  await assert.rejects(() => fresh.retry(quarantined.id, authority, 9403), error => error.code === 'invalid', 'a quarantined change cannot be retried');
  quarantineServer.sent = [];
  await fresh.flush(quarantineServer.apply, () => authority, () => 9403);
  assert.deepEqual(quarantineServer.sent.map(input => input.value), [{ value: { theme: 'dark', size: 'large' } }],
    'only the later patch is sent, over what the quarantined one followed');
  assert.equal((await fresh.pending(authority, 9404)).length, 1);
  await fresh.discard(quarantined.id, authority, 9404);
  assert.deepEqual(await fresh.pending(authority, 9405), []);
  await fresh.clear();

  // Quarantine keeps every valid change moving: two unappliable patches then a valid one,
  // a discarded quarantined change something still pointed at, and the expiry sweep.
  {
    const name = JSON.stringify([scope.server, scope.environment, scope.account]);
    const rewrite = async edit => {
      const stored = await storage.read(name, 'outbox');
      const document = JSON.parse(new TextDecoder().decode(stored.data));
      edit(document);
      assert.ok(await storage.replace(name, 'outbox', stored.revision, new TextEncoder().encode(JSON.stringify(document)), new Map(), new Set()));
    };
    const bogus = { set: {}, members: [{ field: 'excluded', list: 'tags', bogus: true }] };
    let server = settingsServer({ theme: 'dark' });
    await fresh.refresh(settings, server.read, () => authority, () => 9500);
    for (const set of [{ a: 1 }, { b: 2 }, { size: 'large' }]) await fresh.enqueuePatch(settings, { set }, authority, 9501, 0);
    await rewrite(document => { document.entries[0].patch = bogus; document.entries[1].patch = bogus; });
    let [first, second, valid] = await fresh.pending(authority, 9502);
    assert.ok(first.quarantined && second.quarantined);
    assert.equal(valid.predecessor, null, 'a valid change after two quarantined ones follows neither');
    await fresh.flush(server.apply, () => authority, () => 9503);
    assert.deepEqual(server.value, { theme: 'dark', size: 'large' }, 'the valid change is sent');
    await fresh.clear();

    // A quarantined change something still points at (as an earlier version left it).
    server = settingsServer({ theme: 'dark' });
    await fresh.refresh(settings, server.read, () => authority, () => 9600);
    await fresh.enqueuePatch(settings, { set: { a: 1 } }, authority, 9601, 0);
    await fresh.enqueuePatch(settings, { set: { size: 'small' } }, authority, 9601, 0);
    await rewrite(document => {
      Object.assign(document.entries[0], { patch: bogus, quarantined: true, state: 'blocked', failure: 'invalid', predecessor: null, expectedRevision: null });
    });
    [first] = await fresh.pending(authority, 9602);
    await fresh.discard(first.id, authority, 9602);
    const left = await fresh.pending(authority, 9603);
    assert.equal(left.length, 1);
    assert.equal(left[0].predecessor, null, 'discarding a quarantined change retargets what pointed at it');
    await fresh.flush(server.apply, () => authority, () => 9603);
    assert.equal(server.value.size, 'small');
    await fresh.clear();

    // The seven-day sweep leaves a quarantined change quarantined, and an expired one an earlier
    // version left is read as quarantined (blocked), not as corruption.
    await fresh.refresh(settings, settingsServer({ theme: 'dark' }).read, () => authority, () => 9700);
    await fresh.enqueuePatch(settings, { set: { a: 1 } }, authority, 9700, 0);
    await rewrite(document => { document.entries[0].patch = bogus; });
    const lasting = { ...authority, policy: { ...authority.policy, expiresAt: '2100-01-01T00:00:00Z' } };
    await fresh.flush(async () => ({ status: 'applied', clearGenerations: G, revision: rev('9') }), () => lasting, () => 9700 + 8 * 86_400_000);
    assert.equal((await fresh.pending(lasting, 9701 + 8 * 86_400_000))[0].state, 'blocked');
    await rewrite(document => { document.entries[0].state = 'expired'; });
    assert.equal((await fresh.pending(lasting, 9702 + 8 * 86_400_000))[0].state, 'blocked');
    await fresh.clear();

    // A journal already stored chained through a quarantined change, or to a removed one, is
    // repaired by a bare load, whatever load quarantined it.
    for (const breakChain of [
      document => Object.assign(document.entries[0], { patch: bogus, quarantined: true, state: 'blocked', failure: 'invalid', predecessor: null, expectedRevision: null }),
      document => { document.entries.splice(0, 1); },
    ]) {
      server = settingsServer({ theme: 'dark' });
      await fresh.refresh(settings, server.read, () => authority, () => 9800);
      await fresh.enqueuePatch(settings, { set: { a: 1 } }, authority, 9801, 0);
      await fresh.enqueuePatch(settings, { set: { size: 'large' } }, authority, 9801, 0);
      await rewrite(breakChain);
      const repaired = (await fresh.pending(authority, 9802)).find(entry => !entry.quarantined);
      assert.equal(repaired.predecessor, null, 'a bare load repairs a broken chain');
      await fresh.flush(server.apply, () => authority, () => 9803);
      assert.equal(server.value.size, 'large', 'the repaired change is sent');
      await fresh.clear();
    }

    // Whole values are rechained too. One whose parent is quarantined or gone becomes the
    // chain's base over the known revision; with no revision known it waits for a read.
    for (const [breakChain, known] of [
      [document => Object.assign(document.entries[0], { patch: bogus, quarantined: true, state: 'blocked', failure: 'invalid', predecessor: null, expectedRevision: null }), true],
      [document => { document.entries.splice(0, 1); }, true],
      [document => { document.entries.splice(0, 1); document.observations = []; }, false],
    ]) {
      server = settingsServer({ theme: 'dark' });
      await fresh.refresh(settings, server.read, () => authority, () => 9900);
      await fresh.enqueue(settings, { value: { theme: 'one' } }, null, authority, 9901, 0);
      await fresh.enqueue(settings, { value: { theme: 'two' } }, null, authority, 9901, 0);
      await rewrite(breakChain);
      const repaired = (await fresh.pending(authority, 9902)).find(entry => !entry.quarantined);
      assert.equal(repaired.predecessor, null, 'a bare load rechains a whole-value follower');
      if (known) assert.equal(repaired.expectedRevision, server.revision(), 'it is based on the known revision');
      else {
        assert.equal(repaired.unbased, true, 'with no known revision it waits for a read');
        assert.deepEqual(await fresh.awaitingRead(authority, 9902), [settings]);
        await fresh.refresh(settings, server.read, () => authority, () => 9902);
      }
      await fresh.flush(server.apply, () => authority, () => 9903);
      assert.equal(server.value.theme, 'two', 'the rechained whole value is sent');
      assert.deepEqual(await fresh.pending(authority, 9904), (await fresh.pending(authority, 9904)).filter(entry => entry.quarantined));
      await fresh.clear();
    }
  }

  // Two independent owners must claim one operation only while its lease is live.
  const other = new AccountSyncOutbox(scope, storage);
  await restarted.enqueue(favorite, { favorite: true }, rev('1'), authority, 4000, 0);
  let release;
  let liveNow = 4001;
  const held = restarted.flush(() => new Promise(resolve => { release = resolve; }), () => authority, () => liveNow);
  while (!release) await new Promise(resolve => setImmediate(resolve));
  liveNow = 4002;
  assert.equal(await other.flush(async () => { throw new Error('live lease was sent twice'); }, () => authority, () => liveNow), 0);
  release({ status: 'applied', clearGenerations: G, revision: rev('2') });
  await held;
  assert.deepEqual(await other.pending(authority, 4003), []);

  // A slow failed attempt must not overwrite a later attempt that reclaimed its
  // expired lease, even when both flushes belong to the same retained SDK owner.
  await restarted.enqueue(favorite, { favorite: true }, rev('1'), authority, 5000, 0);
  let rejectOld, resolveNew;
  let now = 5001;
  const oldAttempt = restarted.flush(() => new Promise((_, reject) => { rejectOld = reject; }), () => authority, () => now, 1);
  while (!rejectOld) await new Promise(resolve => setImmediate(resolve));
  now = 35002;
  const newAttempt = restarted.flush(() => new Promise(resolve => { resolveNew = resolve; }), () => authority, () => now, 1);
  while (!resolveNew) await new Promise(resolve => setImmediate(resolve));
  rejectOld(new AccountSyncTransportError('network')); await oldAttempt;
  resolveNew({ status: 'applied', clearGenerations: G, revision: rev('2') }); await newAttempt;
  assert.deepEqual(await restarted.pending(authority, now), [], 'obsolete lease completion replaced the newer acknowledgment');

  await assert.rejects(restarted.enqueue(favorite, { favorite: true }, rev('1'), { ...authority, policy: { ...policy, expiresAt: 'invalid-date' } }, 36000, 0), error => error.code === 'denied');
  for (const revision of [undefined, null, '1', 1.5, -1, Infinity])
    await assert.rejects(restarted.enqueue(favorite, { favorite: true }, rev('1'), { ...authority, policy: { ...policy, revision } }, 36000, 0), error => error.code === 'denied', `revision ${revision}`);
  // A wall-clock snapshot taken before an asynchronous read is not a clock
  // rollback merely because a newer operation commits before that read resumes.
  let releaseRead;
  let firstRead = true;
  const delayedStorage = {
    async read(...args) {
      const record = await storage.read(...args);
      if (firstRead) { firstRead = false; await new Promise(resolve => { releaseRead = resolve; }); }
      return record;
    },
    replace: (...args) => storage.replace(...args),
    payload: (...args) => storage.payload(...args),
  };
  const temporalScope = { ...scope, account: 'concurrent-times' };
  const older = new AccountSyncOutbox(temporalScope, delayedStorage);
  const newer = new AccountSyncOutbox(temporalScope, storage);
  const olderWrite = older.enqueue(favorite, { favorite: true }, rev('1'), authority, 1000, 0);
  while (!releaseRead) await new Promise(resolve => setImmediate(resolve));
  await newer.enqueue({ ...favorite, id: 'scene-b' }, { favorite: true }, rev('1'), authority, 1001, 0);
  releaseRead(); await olderWrite;
  assert.equal((await newer.pending(authority, 1002)).length, 2);
  // The SDK retains observations and fences passive reads across owners. Apps
  // can edit after restart without reconstructing revision bookkeeping.
  const snapshotScope = { ...scope, account: 'snapshot-account' };
  const snapshots = new AccountSyncOutbox(snapshotScope, storage);
  const visual = { kind: 'setting', id: 'visual' };
  await snapshots.refresh(visual, async () => ({ status: 'read', clearGenerations: G, revision: rev('1'), value: { value: { theme: 'light' } } }), () => authority, () => 1000);
  const offlineEditor = new AccountSyncOutbox(snapshotScope, storage);
  assert.deepEqual((await offlineEditor.snapshot(visual, authority, 1001)).value, { value: { theme: 'light' } });
  await offlineEditor.enqueue(visual, { value: { theme: 'dark' } }, null, authority, 1002, 0);
  assert.deepEqual((await snapshots.snapshot(visual, authority, 1003)).localValue, { value: { theme: 'dark' } });
  let finishStaleRead;
  const staleRead = snapshots.refresh(visual, () => new Promise(resolve => { finishStaleRead = resolve; }), () => authority, () => 1004);
  while (!finishStaleRead) await new Promise(resolve => setImmediate(resolve));
  await offlineEditor.flush(async input => {
    assert.equal(input.expectedRevision, rev('1'));
    return { status: 'applied', clearGenerations: G, revision: rev('2') };
  }, () => authority, () => 1005);
  finishStaleRead({ status: 'read', clearGenerations: G, revision: rev('1'), value: { value: { theme: 'light' } } });
  await staleRead;
  const committed = await snapshots.snapshot(visual, authority, 1006);
  assert.equal(committed.revision, rev('2'), 'late passive read replaced acknowledged revision');
  assert.equal(committed.valueKnown, false, 'a receipt does not contain canonical server timestamps');
  assert.equal(committed.hasLocalIntent, false);
  await snapshots.enqueue(visual, null, null, authority, 1007, 0);
  await snapshots.flush(async input => {
    assert.equal(input.expectedRevision, rev('2')); assert.equal(input.value, null);
    return { status: 'conflict', clearGenerations: G, revision: rev('3'), value: { value: { theme: 'blue' } } };
  }, () => authority, () => 1008);
  const conflicted = (await snapshots.pending(authority, 1009))[0];
  await snapshots.resolve(conflicted.id, 'useServer', authority, 1010);
  const accepted = await snapshots.snapshot(visual, authority, 1011);
  assert.deepEqual(accepted.value, { value: { theme: 'blue' } });
  assert.equal(accepted.valueKnown, true); assert.equal(accepted.hasLocalIntent, false);
  let firstRefresh;
  const obsolete = snapshots.refresh(visual, () => new Promise(resolve => { firstRefresh = resolve; }), () => authority, () => 1012);
  while (!firstRefresh) await new Promise(resolve => setImmediate(resolve));
  await offlineEditor.refresh(visual, async () => ({ status: 'read', clearGenerations: G, revision: rev('4'), value: null }), () => authority, () => 1013);
  firstRefresh({ status: 'read', clearGenerations: G, revision: rev('3'), value: { value: { theme: 'blue' } } }); await obsolete;
  assert.equal((await snapshots.snapshot(visual, authority, 1014)).revision, rev('4'));
  await assert.rejects(snapshots.enqueue({ kind: 'history', id: 'unobserved-scene' }, null, null, authority, 1015, 0), error => error.code === 'unobserved');
  // Expired operations stay visible until deliberately discarded. Discarding
  // a predecessor must remove its dependents as well.
  const expiryAuthority = { ...authority, policy: { ...policy, expiresAt: '1970-01-10T00:00:00Z' } };
  const expiredID = await snapshots.enqueue(visual, { value: {} }, null, expiryAuthority, 2000, 0);
  await snapshots.enqueue(visual, null, null, expiryAuthority, 2001, 0);
  await snapshots.flush(async () => { throw new Error('expired write was sent'); }, () => expiryAuthority, () => 7*86400000+2002);
  assert.equal((await snapshots.pending(expiryAuthority, 7*86400000+2003))[0].state, 'expired');
  await snapshots.discard(expiredID, expiryAuthority, 7*86400000+2004);
  assert.deepEqual(await snapshots.pending(expiryAuthority, 7*86400000+2005), []);
  const bounded = new AccountSyncOutbox({ ...scope, account: 'snapshot-budget' }, storage);
  const largeValue = { title: 'x'.repeat(250000) };
  const pinnedTarget = { kind: 'history', id: 'pinned' };
  await bounded.refresh(pinnedTarget, async () => ({ status: 'read', clearGenerations: G, revision: rev('1'), value: largeValue }), () => authority, () => 1000);
  await bounded.enqueue(pinnedTarget, { title: 'pending' }, null, authority, 1001, 0);
  for (let index=0; index<36; index++) {
    await bounded.refresh({ kind: 'history', id: `row-${index}` }, async () => ({ status: 'read', clearGenerations: G, revision: rev('1'), value: largeValue }), () => authority, () => 1002+index);
  }
  assert.equal((await bounded.snapshot(pinnedTarget, authority, 1100)).hasLocalIntent, true, 'budget eviction discarded pending intent');
  assert.equal(await bounded.snapshot({ kind: 'history', id: 'row-0' }, authority, 1100), null, 'old disposable observations did not yield to the byte budget');
  assert.equal((await bounded.snapshot({ kind: 'history', id: 'row-35' }, authority, 1100)).valueKnown, true);
  await snapshots.close();
  await assert.rejects(offlineEditor.snapshot(visual, authority, 2002), error => error.code === 'closed');
  const device = { ...authority, serverStorage: false };
  await assert.rejects(restarted.enqueue(favorite, { favorite: true }, rev('1'), device, 36000, 0), error => error.code === 'denied');
  const isolated = new AccountSyncOutbox({ ...scope, account: 'account-b' }, storage);
  assert.deepEqual(await isolated.pending(authority, 36000), []);
  await restarted.close();
  await assert.rejects(new AccountSyncOutbox(scope, storage).pending(authority, 36001), error => error.code === 'closed');
  await assert.rejects(restarted.pending(authority, 36001), error => error.code === 'closed');
} finally { await storage.close(); }
console.log('account outbox: durable ordering/backoff, immutable retry IDs, explicit conflicts, replay intent, leases and isolation passed');
