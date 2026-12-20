import { Store } from 'express-session';
import { randomUUID } from 'node:crypto';

const unavailable = (operation) =>
  new Error(`Session store unavailable: could not ${operation} the session`);

/**
 * Session store backed by an injected key/value adapter.
 * Persisted generations fence every loaded-session write against logout on any replica.
 * The adapter must compare the generation and update/expire atomically. Generic cache writes
 * cannot provide this contract; an adapter without it fails closed.
 *
 * The Valkey adapter (redis.js) is best-effort for caches: while disconnected, `set`/`del`/`touch`
 * resolve `false` and `get` resolves `null`. Sessions must not treat that as success, so a
 * `false` result is reported to express-session as an error, and reads use `getStrict` (when the
 * adapter has one) so an unreachable store is not mistaken for a missing session.
 */
class KeyValueSessionStore extends Store {
  constructor(options = {}) {
    super(options);
    this.prefix = options.prefix || 'sess:';
    this.ttl = options.ttl || 86400; // 24 hours default
    this.store = options.store;
    this.protection = options.protection;
    this.invalidSessions = new WeakSet();

    if (!this.store) {
      throw new Error('KeyValueSessionStore requires a storage adapter');
    }
  }

  /**
   * Get session by ID
   */
  get(sid, callback) {
    const key = this.prefix + sid;

    const read =
      typeof this.store.getStrict === 'function' ? this.store.getStrict(key) : this.store.get(key);

    read
      .then((stored) => {
        const session = stored && this.protection ? this.protection.open(key, stored) : stored;
        // null distinguishes a loaded legacy record from a genuinely new ID (undefined).
        callback(
          null,
          session ? { ...session, _sessionGeneration: session._sessionGeneration ?? null } : null
        );
      })
      .catch((err) => {
        callback(err);
      });
  }

  // One speculative grant per minute across replicas. Use the opaque generation
  // rather than copying the browser session ID into another key.
  claimEarlyRenewal(generation) {
    return this.store.setIfAbsent('oidc:early:' + generation, '1', 60);
  }

  invalidate(sid, session) {
    this.invalidSessions.add(session);
    delete session.user;
    delete session.tokens;
    // Session.req is non-enumerable and supplied by express-session, including after reload.
    // Drop this request's authority so failure bookkeeping cannot continue authenticated.
    if (session.req?.sessionID === sid) session.req.session = null;
  }

  write(sid, session, touch, callback) {
    const key = this.prefix + sid;
    const ttl = Math.max(1, Math.floor((session?.cookie?.maxAge ?? this.ttl * 1000) / 1000));
    const expected = session._sessionGeneration;
    const generation = expected ?? randomUUID();
    const method = touch ? 'touchSessionIfGeneration' : 'setSessionIfGeneration';

    Promise.resolve()
      .then(() => {
        if (this.invalidSessions.has(session)) return false;
        if (typeof this.store[method] !== 'function') throw unavailable('atomically update');
        if (touch) {
          // An unsaved/new ID has nothing to touch. Never create it through the touch path.
          if (expected === undefined) return false;
          return this.store[method](key, expected, ttl);
        }
        const record = { ...session, _sessionGeneration: generation };
        return this.store[method](
          key,
          expected,
          this.protection ? this.protection.seal(key, record) : record,
          ttl
        );
      })
      .then((saved) => {
        if (saved !== true) {
          this.invalidate(sid, session);
          const error = new Error('Session is no longer active');
          error.code = 'SESSION_FENCED';
          if (callback) callback(error);
          return;
        }
        if (!touch) session._sessionGeneration = generation;
        if (callback) callback(null);
      })
      .catch((err) => {
        this.invalidate(sid, session);
        if (callback) callback(err);
      });
  }

  set(sid, session, callback) {
    this.write(sid, session, false, callback);
  }

  /**
   * Destroy session
   */
  destroy(sid, callback) {
    const key = this.prefix + sid;

    this.store
      .del(key)
      .then((deleted) => {
        if (callback) callback(deleted === false ? unavailable('destroy') : null);
      })
      .catch((err) => {
        if (callback) callback(err);
      });
  }

  /**
   * Touch session to reset TTL
   */
  touch(sid, session, callback) {
    this.write(sid, session, true, callback);
  }

  /**
   * Get all session IDs (optional method)
   */
  all(callback) {
    const pattern = this.prefix + '*';

    this.store
      .keys(pattern)
      .then((keys) => {
        const sids = keys.map((key) => key.substring(this.prefix.length));
        callback(null, sids);
      })
      .catch((err) => {
        callback(err);
      });
  }

  /**
   * Clear all sessions (optional method)
   */
  clear(callback) {
    const pattern = this.prefix + '*';

    this.store
      .flushPattern(pattern)
      .then(() => {
        if (callback) callback(null);
      })
      .catch((err) => {
        if (callback) callback(err);
      });
  }

  /**
   * Destroy every stored session that `matches`. Used by back-channel logout, which must not
   * report success for sessions it could not see or delete: an unreachable store, a failed scan
   * or read, or a delete the adapter refuses all reject instead of counting as "no sessions".
   * Resolves to the number of destroyed sessions.
   */
  async destroyMatching(matches) {
    if (this.store.isConnected === false) throw unavailable('look up');
    const pattern = this.prefix + '*';
    const keys =
      typeof this.store.keysStrict === 'function'
        ? await this.store.keysStrict(pattern)
        : await this.store.keys(pattern);
    const read = (key) =>
      typeof this.store.getStrict === 'function' ? this.store.getStrict(key) : this.store.get(key);
    let destroyed = 0;
    for (const key of keys) {
      const stored = await read(key);
      const session = stored && this.protection ? this.protection.open(key, stored) : stored;
      if (session && typeof session === 'object' && matches(session)) {
        if ((await this.store.del(key)) === false) throw unavailable('destroy');
        destroyed++;
      }
    }
    return destroyed;
  }

  /**
   * Destroy all sessions belonging to a specific user ID.
   * Used by backchannel logout to invalidate all sessions for a user.
   */
  async destroyByUserId(userId) {
    return this.destroyMatching((session) => session.user && session.user.id === userId);
  }

  /**
   * Destroy the sessions signed in under one OIDC provider session (`sid` from the ID token,
   * recorded on the session at sign-in as `oidcSid`). Used by sid-only back-channel logout.
   */
  async destroyByOidcSid(oidcSid) {
    if (typeof oidcSid !== 'string' || oidcSid.length === 0) return 0;
    return this.destroyMatching((session) => session.oidcSid === oidcSid);
  }

  /**
   * Get session count (optional method)
   */
  length(callback) {
    const pattern = this.prefix + '*';

    this.store
      .keys(pattern)
      .then((keys) => {
        callback(null, keys.length);
      })
      .catch((err) => {
        callback(err);
      });
  }
}

export default KeyValueSessionStore;
