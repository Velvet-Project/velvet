// @vitest-environment node
import express from 'express';
import { once } from 'node:events';
import { afterEach, describe, expect, it } from 'vitest';
import { applyGatewayTrust, parseTrustedProxies } from '../client-address.js';
import { configureHttp3Advertisement } from '../http3.js';

const serverEnv = { VELVET_WEB_HTTP3: 'true', PUBLIC_URL: 'https://video.example' };
let server;
afterEach(() => {
  server?.closeAllConnections();
  server?.close();
  server = undefined;
});

async function probe(env, trusted = true, host = 'video.example', proto = 'https') {
  const app = applyGatewayTrust(express(), parseTrustedProxies(trusted ? '127.0.0.1' : ''));
  configureHttp3Advertisement(app, env);
  app.get('/healthz', (_, res) => res.sendStatus(200));
  server = app.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const res = await fetch(`http://127.0.0.1:${server.address().port}/healthz`, {
    headers: { 'X-Forwarded-Host': host, 'X-Forwarded-Proto': proto },
  });
  expect(res.status).toBe(200);
  return res.headers.get('alt-svc');
}

describe('optional HTTP/3 discovery', () => {
  it('keeps existing deployments unchanged', async () => {
    expect(await probe({})).toBeNull();
  });
  it('advertises only the configured HTTPS origin on the same port', async () => {
    expect(await probe(serverEnv)).toBe('h3=":443"; ma=300');
  });
  it('supports a nonstandard public port', async () => {
    expect(
      await probe(
        { ...serverEnv, PUBLIC_URL: 'https://video.example:9443' },
        true,
        'video.example:9443'
      )
    ).toBe('h3=":9443"; ma=300');
  });
  it('clears an earlier advertisement during rollback', async () => {
    expect(await probe({ ...serverEnv, VELVET_WEB_HTTP3: 'clear' })).toBe('clear');
  });
  it('ignores forwarded headers from an untrusted client', async () => {
    expect(await probe(serverEnv, false)).toBeNull();
  });
  it('ignores requests for another host', async () => {
    expect(await probe(serverEnv, true, 'other.example')).toBeNull();
  });
  it('ignores plain HTTP', async () => {
    expect(await probe(serverEnv, true, 'video.example', 'http')).toBeNull();
  });
  it('rejects invalid modes and non-HTTPS public origins', () => {
    expect(() =>
      configureHttp3Advertisement(express(), {
        ...serverEnv,
        VELVET_WEB_HTTP3: 'h3="other.example:443"',
      })
    ).toThrow();
    expect(() =>
      configureHttp3Advertisement(express(), { ...serverEnv, PUBLIC_URL: 'http://video.example' })
    ).toThrow();
  });
});
