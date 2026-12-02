// @vitest-environment node
import { describe, expect, it, vi } from 'vitest';

import { createFailedLoginLimiter } from './failed-login-limiter.js';

const request = (address) => ({ socket: { remoteAddress: address }, headers: {} });
const gate = (limiter, address) => {
  const res = {
    headers: {},
    statusCode: 200,
    body: undefined,
    setHeader(name, value) {
      this.headers[name.toLowerCase()] = value;
    },
    status(code) {
      this.statusCode = code;
      return this;
    },
    json(body) {
      this.body = body;
      return this;
    },
  };
  const next = vi.fn();
  limiter.gate(request(address), res, next);
  return { res, passed: next.mock.calls.length === 1 };
};

describe('createFailedLoginLimiter', () => {
  it('refuses an address only after it has used its budget, with Retry-After', () => {
    let at = 1_000_000;
    const limiter = createFailedLoginLimiter({
      windowMs: 60_000,
      max: 2,
      message: { access: -1 },
      now: () => at,
    });
    expect(gate(limiter, '192.0.2.1').passed).toBe(true);
    limiter.recordFailure(request('192.0.2.1'));
    expect(gate(limiter, '192.0.2.1').passed).toBe(true);
    limiter.recordFailure(request('192.0.2.1'));
    at += 15_500;
    const refused = gate(limiter, '192.0.2.1');
    expect(refused.passed).toBe(false);
    expect(refused.res.statusCode).toBe(429);
    expect(refused.res.body).toEqual({ access: -1 });
    expect(refused.res.headers['retry-after']).toBe('45');
    expect(gate(limiter, '192.0.2.2').passed).toBe(true);
  });

  it('forgets an address once its window has passed, and never says less than one second', () => {
    let at = 0;
    const limiter = createFailedLoginLimiter({
      windowMs: 60_000,
      max: 1,
      message: {},
      now: () => at,
    });
    limiter.recordFailure(request('192.0.2.1'));
    at = 59_950;
    expect(gate(limiter, '192.0.2.1').res.headers['retry-after']).toBe('1');
    at = 60_000;
    expect(gate(limiter, '192.0.2.1').passed).toBe(true);
    // A new window starts with the next failure.
    limiter.recordFailure(request('192.0.2.1'));
    expect(gate(limiter, '192.0.2.1').passed).toBe(false);
  });

  it('evicts the oldest address when full', () => {
    const limiter = createFailedLoginLimiter({
      windowMs: 60_000,
      max: 1,
      message: {},
      now: () => 0,
      maxEntries: 2,
    });
    limiter.recordFailure(request('192.0.2.1'));
    limiter.recordFailure(request('192.0.2.2'));
    expect(gate(limiter, '192.0.2.1').passed).toBe(false);
    limiter.recordFailure(request('192.0.2.3'));
    expect(gate(limiter, '192.0.2.1').passed).toBe(true);
    expect(gate(limiter, '192.0.2.2').passed).toBe(false);
    expect(gate(limiter, '192.0.2.3').passed).toBe(false);
  });
});
