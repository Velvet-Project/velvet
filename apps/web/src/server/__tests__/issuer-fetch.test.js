// @vitest-environment node
import { once } from 'node:events';
import http from 'node:http';
import { expect, it } from 'vitest';
import { createIssuerFetch } from '../issuer-fetch.js';

it('reuses issuer connections without replaying credentials, redirects or rejected grants', async () => {
  const calls = [];
  const sockets = new Set();
  const server = http.createServer(async (request, response) => {
    sockets.add(request.socket);
    let body = '';
    for await (const chunk of request) body += chunk;
    calls.push([request.method, request.url, request.headers.authorization, body]);
    if (request.url === '/grant') response.writeHead(400);
    if (request.url === '/redirect') response.writeHead(302, { location: '/unexpected' });
    response.end('{}');
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const base = 'http://127.0.0.1:' + server.address().port;
  try {
    const send = createIssuerFetch();
    const grant = await send(base + '/grant', {
      method: 'POST',
      body: 'example',
      headers: { authorization: 'Basic test' },
    });
    expect(grant.status).toBe(400);
    await grant.text();
    await new Promise((resolve) => setImmediate(resolve));
    const redirect = await send(base + '/redirect', { redirect: 'manual' });
    expect(redirect.status).toBe(302);
    await redirect.text();
    const signal = AbortSignal.abort();
    await expect(send(base + '/cancel', { signal })).rejects.toMatchObject({ name: 'AbortError' });
    expect(calls).toEqual([
      ['POST', '/grant', 'Basic test', 'example'],
      ['GET', '/redirect', undefined, ''],
    ]);
    expect(sockets.size).toBe(1);
  } finally {
    server.closeAllConnections();
    server.close();
  }
});
