// @vitest-environment node
import { describe, expect, it, vi } from 'vitest';

// The options addressRateLimit hands express-rate-limit. A caller's
// keyGenerator and validate never win, whatever order the factory spreads them in; the behavior
// side (a rotating caller key still answers 429) is in address-rate-limit.test.js.

const passed = [];
vi.mock('express-rate-limit', async (importOriginal) => {
  const actual = await importOriginal();
  return {
    ...actual,
    default: (options) => {
      passed.push(options);
      return actual.default(options);
    },
  };
});

const { addressRateLimit } = await import('../address-rate-limit.js');

describe('the options addressRateLimit passes on', () => {
  it("keeps the factory's key and validation over the caller's", () => {
    const callerKey = () => 'caller-key';
    const callerValidate = { keyGeneratorIpFallback: true, default: false };
    addressRateLimit({
      windowMs: 60_000,
      max: 3,
      keyGenerator: callerKey,
      validate: callerValidate,
      message: { error: 'slow down' },
    });
    const options = passed.at(-1);
    expect(options.keyGenerator).not.toBe(callerKey);
    expect(
      options.keyGenerator({ socket: { remoteAddress: '::ffff:192.0.2.9' }, headers: {} })
    ).toBe('192.0.2.9');
    expect(options.validate).toEqual({ keyGeneratorIpFallback: false });
    // Everything else is the caller's.
    expect(options).toMatchObject({ windowMs: 60_000, max: 3, message: { error: 'slow down' } });
  });

  it('only narrows the address key with a partition, never replaces it', () => {
    addressRateLimit({ windowMs: 60_000, max: 3, partition: (request) => request.headers.part });
    const options = passed.at(-1);
    expect(options).not.toHaveProperty('partition');
    const peer = { remoteAddress: '::ffff:192.0.2.9' };
    expect(options.keyGenerator({ socket: peer, headers: { part: 'client:abc' } })).toBe(
      '192.0.2.9|client:abc'
    );
    // A partition naming another address still sits under this one.
    expect(options.keyGenerator({ socket: peer, headers: { part: '203.0.113.5' } })).toBe(
      '192.0.2.9|203.0.113.5'
    );
    expect(options.keyGenerator({ socket: peer, headers: {} })).toBe('192.0.2.9');
  });
});
