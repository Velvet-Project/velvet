// @vitest-environment node
import { describe, expect, it } from 'vitest';

import KeyValueSessionStore from '../session-store.js';

import { sessionBackend } from './helpers/session-backend.js';

const upStore = () => {
  const backend = sessionBackend();
  return { ...backend, getStrict: backend.get };
};

const downStore = () => ({
  isConnected: false,
  get: async () => null,
  getStrict: async () => {
    throw new Error('Redis is not connected');
  },
  set: async () => false,
  del: async () => false,
  touch: async () => false,
  setSessionIfGeneration: async () => {
    throw new Error('Session store unavailable');
  },
  touchSessionIfGeneration: async () => {
    throw new Error('Session store unavailable');
  },
});

const throwingStore = () => {
  const fail = async () => {
    throw new Error('connection reset');
  };
  return {
    isConnected: true,
    get: fail,
    getStrict: fail,
    set: fail,
    del: fail,
    touch: fail,
    setSessionIfGeneration: fail,
    touchSessionIfGeneration: fail,
  };
};

const call = (method, ...args) =>
  new Promise((resolve) => {
    method(...args, (error, value) => resolve({ error: error ?? null, value }));
  });

const newSession = () => ({ cookie: { maxAge: 60_000 }, user: { id: 'viewer' } });

describe('session store with Valkey available', () => {
  it('saves, reads, touches and destroys a session', async () => {
    const session = newSession();
    const backend = upStore();
    const store = new KeyValueSessionStore({ store: backend, prefix: 'sess:' });

    expect(await call(store.set.bind(store), 'sid-1', session)).toEqual({
      error: null,
      value: undefined,
    });
    expect(JSON.parse(backend.records.get('sess:sid-1'))).toEqual(session);
    expect(await call(store.get.bind(store), 'sid-1')).toEqual({ error: null, value: session });
    expect((await call(store.touch.bind(store), 'sid-1', session)).error).toBeNull();
    expect((await call(store.destroy.bind(store), 'sid-1')).error).toBeNull();
    expect(backend.records.has('sess:sid-1')).toBe(false);
  });

  it('reports a missing session as absent, not as an error', async () => {
    const store = new KeyValueSessionStore({ store: upStore() });
    expect(await call(store.get.bind(store), 'missing')).toEqual({ error: null, value: null });
  });

  it('rejects a touch of an expired loaded session and drops its authority', async () => {
    const store = new KeyValueSessionStore({ store: upStore() });
    const session = { ...newSession(), _sessionGeneration: 'expired-generation' };
    expect((await call(store.touch.bind(store), 'expired', session)).error?.code).toBe(
      'SESSION_FENCED'
    );
    expect(session.user).toBeUndefined();
  });
});

describe('session store with Valkey disconnected', () => {
  it('fails a save instead of claiming it succeeded', async () => {
    const store = new KeyValueSessionStore({ store: downStore() });
    const { error } = await call(store.set.bind(store), 'sid-1', newSession());
    expect(error).toBeInstanceOf(Error);
    expect(error.message).toMatch(/session store unavailable/i);
  });

  it('fails a destroy instead of claiming the session ended', async () => {
    const store = new KeyValueSessionStore({ store: downStore() });
    const { error } = await call(store.destroy.bind(store), 'sid-1');
    expect(error).toBeInstanceOf(Error);
  });

  it('fails a touch', async () => {
    const store = new KeyValueSessionStore({ store: downStore() });
    expect((await call(store.touch.bind(store), 'sid-1', newSession())).error).toBeInstanceOf(
      Error
    );
  });

  it('reports a read as unavailable rather than as a missing session', async () => {
    const store = new KeyValueSessionStore({ store: downStore() });
    expect((await call(store.get.bind(store), 'sid-1')).error).toBeInstanceOf(Error);
  });
});

describe('session store with Valkey erroring', () => {
  it.each(['get', 'set', 'destroy', 'touch'])('passes a %s error to the callback', async (op) => {
    const store = new KeyValueSessionStore({ store: throwingStore() });
    const args =
      op === 'get' || op === 'destroy'
        ? ['sid-1']
        : ['sid-1', { ...newSession(), _sessionGeneration: 'generation' }];
    const { error } = await call(store[op].bind(store), ...args);
    expect(error?.message).toBe('connection reset');
  });
});

describe('session store without a strict reader', () => {
  it('falls back to the best-effort reader', async () => {
    const session = newSession();
    const backend = upStore();
    delete backend.getStrict;
    backend.records.set('sess:sid-1', JSON.stringify(session));
    const store = new KeyValueSessionStore({ store: backend });
    expect(await call(store.get.bind(store), 'sid-1')).toEqual({
      error: null,
      value: { ...session, _sessionGeneration: null },
    });
  });
});

describe('loaded session generation fencing', () => {
  it.each(['set', 'touch'])(
    'rejects %s against a replacement generation and keeps failed writers fenced',
    async (method) => {
      const backend = upStore();
      const store = new KeyValueSessionStore({ store: backend });
      await call(store.set.bind(store), 'sid', newSession());
      const { value: stale } = await call(store.get.bind(store), 'sid');
      await call(store.destroy.bind(store), 'sid');
      const replacement = { ...newSession(), note: 'replacement' };
      await call(store.set.bind(store), 'sid', replacement);
      expect((await call(store[method].bind(store), 'sid', stale)).error?.code).toBe(
        'SESSION_FENCED'
      );
      expect((await call(store.set.bind(store), 'sid', stale)).error?.code).toBe('SESSION_FENCED');
      expect(JSON.parse(backend.records.get('sess:sid'))).toEqual(replacement);
      expect(stale.user).toBeUndefined();
    }
  );

  it('upgrades a loaded legacy record, but never recreates it after deletion', async () => {
    const backend = upStore();
    backend.records.set('sess:legacy', JSON.stringify(newSession()));
    const store = new KeyValueSessionStore({ store: backend });
    const { value: loaded } = await call(store.get.bind(store), 'legacy');
    loaded.note = 'ordinary legacy update';
    expect((await call(store.set.bind(store), 'legacy', loaded)).error).toBeNull();
    expect(loaded._sessionGeneration).toEqual(expect.any(String));
    const { value: stale } = await call(store.get.bind(store), 'legacy');
    await call(store.destroy.bind(store), 'legacy');
    expect((await call(store.set.bind(store), 'legacy', stale)).error?.code).toBe('SESSION_FENCED');
    expect(backend.records.has('sess:legacy')).toBe(false);
  });

  it('fails loaded writes closed when an adapter has no atomic comparison', async () => {
    const backend = upStore();
    backend.records.set('sess:legacy', JSON.stringify(newSession()));
    delete backend.setSessionIfGeneration;
    delete backend.touchSessionIfGeneration;
    const store = new KeyValueSessionStore({ store: backend });
    const { value: loaded } = await call(store.get.bind(store), 'legacy');
    loaded.note = 'must not reach generic SET';
    expect((await call(store.set.bind(store), 'legacy', loaded)).error).toBeInstanceOf(Error);
    expect(loaded.user).toBeUndefined();
    expect(JSON.parse(backend.records.get('sess:legacy')).note).toBeUndefined();
  });
});

describe('encrypted gateway storage', () => {
  it('keeps the session confidential, fenced, and searchable by back-channel logout', async () => {
    const { sessionProtection } = await import('../session-protection.js');
    const backend = upStore();
    backend.keys = async () => [...backend.records.keys()];
    const key = Buffer.alloc(32, 7).toString('base64');
    const options = { store: backend, protection: sessionProtection(key), prefix: 'sess:v2:' };
    expect(options.protection.prefix).toBe(sessionProtection(key).prefix);
    expect(options.protection.prefix).not.toBe(
      sessionProtection(Buffer.alloc(32, 2).toString('base64')).prefix
    );
    const writer = new KeyValueSessionStore(options);
    const reader = new KeyValueSessionStore(options);
    const data = {
      user: { id: 'test-subject', profile: { roles: ['user'], address: 'omit-me' } },
      tokens: { access_token: 'test-access', refresh_token: 'test-refresh' },
      oidcSid: 'provider-session',
    };
    const save = () =>
      new Promise((resolve, reject) => writer.set('one', data, (e) => (e ? reject(e) : resolve())));
    const read = (id) =>
      new Promise((resolve, reject) => reader.get(id, (e, s) => (e ? reject(e) : resolve(s))));
    await save();
    const encoded = backend.records.get('sess:v2:one');
    expect(encoded).not.toMatch(/test-subject|test-access|test-refresh|provider-session|omit-me/);
    expect((await read('one')).tokens).toEqual(data.tokens);
    expect((await read('one')).user.profile).toEqual({ roles: ['user'] });
    backend.records.set('sess:v2:two', encoded);
    await expect(read('two')).rejects.toThrow();
    backend.records.delete('sess:v2:two');
    const record = JSON.parse(encoded);
    expect(() =>
      options.protection.open('sess:v2:one', { ...record, _sessionGeneration: 'changed' })
    ).toThrow();
    expect(() =>
      sessionProtection(Buffer.alloc(32, 2).toString('base64')).open('sess:v2:one', record)
    ).toThrow();
    expect(await reader.destroyByOidcSid('provider-session')).toBe(1);
    await expect(save()).rejects.toMatchObject({ code: 'SESSION_FENCED' });
  });
});
