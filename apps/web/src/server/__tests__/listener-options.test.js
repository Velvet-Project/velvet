// @vitest-environment node
import { once } from 'node:events';
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { afterEach, describe, expect, it } from 'vitest';

import { listenerOptions } from '../listener-options.js';

let server;
afterEach(() => server?.close());

const uuid = (index) => `00000000-0000-4000-8000-${String(index).padStart(12, '0')}`;

const status = async (options, extra = '') => {
  server = http.createServer(options, (request, response) => {
    response.end(String(new URL(request.url, 'http://web').searchParams.size));
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const query = new URLSearchParams([
    ...Array.from({ length: 200 }, (_, index) => ['excludeSceneId', uuid(index)]),
    ...['excludePerformerId', 'excludeStudioId', 'excludeTagId'].flatMap((name, type) =>
      Array.from({ length: 50 }, (_, index) => [name, uuid(1000 * (type + 1) + index)])
    ),
  ]);
  const { port } = server.address();
  const [response] = await once(
    http.get({ port, path: `/api/v1/scenes?${query}`, headers: { cookie: `c=${extra}` } }),
    'response'
  );
  response.resume();
  server.close();
  return response.statusCode;
};

describe('listenerOptions', () => {
  it('takes a read that names every hidden item an account can send', async () => {
    expect(await status({})).toBe(431);
    expect(await status(listenerOptions(), 'x'.repeat(4096))).toBe(200);
  });

  it('still refuses endless headers', async () => {
    expect(await status(listenerOptions(), 'x'.repeat(16 * 1024))).toBe(431);
  });

  it('keeps upstream connections only behind a proxy', () => {
    expect(listenerOptions()).not.toHaveProperty('keepAliveTimeout');
    expect(listenerOptions({ behindProxy: true })).toHaveProperty('keepAliveTimeout', 95_000);
    expect(listenerOptions({ rangeCount: 1 })).toHaveProperty('keepAliveTimeout', 95_000);
    expect(listenerOptions({ proxySecret: 'value' })).toHaveProperty('keepAliveTimeout', 95_000);
  });

  it('is given to every listener Web opens', () => {
    const source = fs.readFileSync(
      path.join(path.dirname(fileURLToPath(import.meta.url)), '../server.js'),
      'utf8'
    );
    const listeners = source.match(/createServer\([^\n]*/g);
    expect(listeners).toHaveLength(2);
    for (const listener of listeners) expect(listener).toContain('listening');
  });
});
