// @vitest-environment node
import { readFileSync } from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import { gzipSync } from 'node:zlib';
import express from 'express';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { createVelvetServerGateway, noteEmptyJsonBody } from '../velvet-server-gateway.js';

const RESUME = '/api/v1/libraries/library-1/scenes/scene-1/resume?clearGeneration=1';
const SAVE = '{"positionMs":65000,"durationMs":180000}';
const JSON_TYPE = 'Content-Type: application/json';
const servers = [];

const listen = async (handler) => {
  const server = http.createServer(handler);
  servers.push(server);
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  return server.address().port;
};

// The real parser and gateway over real sockets. `beforeParser` stands for the session store,
// `beforeGateway` for sign-in and admission.
const start = async ({ beforeParser, beforeGateway } = {}) => {
  const received = [];
  const core = await listen(async (request, response) => {
    const chunks = [];
    try {
      for await (const chunk of request) chunks.push(chunk);
      received.push({ url: request.url, body: Buffer.concat(chunks).toString(), complete: true });
    } catch {
      received.push({ url: request.url, body: Buffer.concat(chunks).toString(), complete: false });
    }
    response.writeHead(204).end();
  });
  const reached = vi.fn();
  const finished = vi.fn();
  const app = express();
  const step = (run) => async (request, response, next) => {
    await run?.(request, response);
    next();
  };
  app.use((_request, _response, next) => {
    reached();
    next();
  });
  app.use(step(beforeParser));
  app.use(express.json({ limit: '10mb', verify: noteEmptyJsonBody }));
  app.use(step(beforeGateway));
  const gateway = createVelvetServerGateway({ origin: `http://127.0.0.1:${core}` });
  app.use(async (request, response) => {
    await gateway(request, response);
    finished();
  });
  app.use((error, _request, response, _next) => {
    finished(error);
    response.status(error.status || 500).end();
  });
  return { port: await listen(app), received, reached, finished };
};

const connect = async (port) => {
  const socket = net.connect(port, '127.0.0.1');
  socket.on('error', () => {});
  await new Promise((resolve) => socket.once('connect', resolve));
  return socket;
};

const head = (...headers) =>
  [`PUT ${RESUME} HTTP/1.1`, 'Host: velvet.example', ...headers, '', ''].join('\r\n');

const exchange = async (port, text) => {
  const socket = await connect(port);
  const answer = new Promise((resolve) => {
    let data = '';
    socket.on('data', (chunk) => (data += chunk));
    socket.on('close', () => resolve(data));
  });
  socket.write(text);
  return answer;
};

const closedByClient = (request) =>
  new Promise((resolve) =>
    request.socket.destroyed ? resolve() : request.socket.once('close', resolve)
  );

afterEach(async () => {
  await Promise.all(
    servers.splice(0).map((server) => {
      server.closeAllConnections();
      return new Promise((resolve) => server.close(resolve));
    })
  );
});

describe('writes the client did not finish', () => {
  it.each([
    ['before its body', head(JSON_TYPE, `Content-Length: ${SAVE.length}`)],
    ['during its body', head(JSON_TYPE, `Content-Length: ${SAVE.length}`) + SAVE.slice(0, 14)],
    ['after its body', head(JSON_TYPE, `Content-Length: ${SAVE.length}`) + SAVE],
    [
      'during a chunked body',
      `${head(JSON_TYPE, 'Transfer-Encoding: chunked')}e\r\n${SAVE.slice(0, 14)}\r\n`,
    ],
  ])('never invents a body when the client leaves %s on a slow gateway', async (_name, text) => {
    const test = await start({ beforeParser: closedByClient });
    const socket = await connect(test.port);
    socket.write(text);
    await vi.waitFor(() => expect(test.reached).toHaveBeenCalled());
    socket.destroy();
    await vi.waitFor(() => expect(test.finished).toHaveBeenCalled());
    expect(test.received).toEqual([]);
  });

  it('does not forward a body cut off while it is read', async () => {
    const test = await start();
    const socket = await connect(test.port);
    socket.write(head(JSON_TYPE, `Content-Length: ${SAVE.length}`) + SAVE.slice(0, 14));
    await vi.waitFor(() => expect(test.reached).toHaveBeenCalled());
    socket.destroy();
    await vi.waitFor(() => expect(test.finished).toHaveBeenCalled());
    expect(test.received).toEqual([]);
  });

  it('forwards a save that arrived whole, although the client left before it was sent', async () => {
    const test = await start({ beforeGateway: closedByClient });
    const socket = await connect(test.port);
    socket.write(head(JSON_TYPE, `Content-Length: ${SAVE.length}`) + SAVE);
    await vi.waitFor(() => expect(test.reached).toHaveBeenCalled());
    // Let the parser finish before the client leaves.
    await new Promise((resolve) => setTimeout(resolve, 50));
    socket.destroy();
    await vi.waitFor(() => expect(test.received).toHaveLength(1));
    expect(test.received[0]).toEqual({ url: RESUME, body: SAVE, complete: true });
  });

  it('does not forward an upload whose client left before it was sent', async () => {
    const test = await start({ beforeGateway: closedByClient });
    const socket = await connect(test.port);
    socket.write(
      [
        'PUT /api/v1/problem-reports/00000000-0000-4000-8000-000000000001/parts/logs HTTP/1.1',
        'Host: velvet.example',
        'Content-Type: application/octet-stream',
        'Content-Length: 100',
        '',
        'partial',
      ].join('\r\n')
    );
    await vi.waitFor(() => expect(test.reached).toHaveBeenCalled());
    socket.destroy();
    await vi.waitFor(() => expect(test.finished).toHaveBeenCalled());
    expect(test.received.filter(({ complete }) => complete)).toEqual([]);
  });
});

describe('writes whose body is missing or unread', () => {
  it.each([
    ['JSON declared, Content-Length 0', head(JSON_TYPE, 'Content-Length: 0', 'Connection: close')],
    [
      'JSON declared, empty chunked body',
      `${head(JSON_TYPE, 'Transfer-Encoding: chunked', 'Connection: close')}0\r\n\r\n`,
    ],
    [
      'JSON sent as text/plain',
      head('Content-Type: text/plain', `Content-Length: ${SAVE.length}`, 'Connection: close') +
        SAVE,
    ],
    [
      'JSON sent without a type',
      head(`Content-Length: ${SAVE.length}`, 'Connection: close') + SAVE,
    ],
  ])('answers 400 and forwards nothing: %s', async (_name, text) => {
    const test = await start();
    const answer = await exchange(test.port, text);
    expect(answer).toMatch(/^HTTP\/1\.1 400 /);
    expect(answer).toContain('"code":"request_body_missing"');
    expect(test.received).toEqual([]);
  });
});

describe('server wiring', () => {
  it('lets the global parser note empty bodies', () => {
    const source = readFileSync(new URL('../server.js', import.meta.url), 'utf8');
    expect(source).toContain(
      "app.use(express.json({ limit: '10mb', verify: noteEmptyJsonBody }));"
    );
  });
});

describe('writes that must keep working', () => {
  const send = async (port, init, path = RESUME) =>
    (await fetch(`http://127.0.0.1:${port}${path}`, { method: 'PUT', ...init })).status;
  const headers = { 'Content-Type': 'application/json' };

  it.each([
    ['an ordinary save', { headers, body: SAVE }, SAVE],
    ['a keepalive save', { headers, body: SAVE, keepalive: true }, SAVE],
    ['a genuine {}', { headers, body: '{}' }, '{}'],
    [
      'a compressed save',
      { headers: { ...headers, 'Content-Encoding': 'gzip' }, body: gzipSync(SAVE) },
      SAVE,
    ],
    ['a chunked save', { headers, body: new Blob([SAVE]).stream(), duplex: 'half' }, SAVE],
  ])('forwards %s', async (_name, init, body) => {
    const test = await start({ beforeParser: () => new Promise((done) => setTimeout(done, 20)) });
    expect(await send(test.port, init)).toBe(204);
    expect(test.received).toEqual([{ url: RESUME, body, complete: true }]);
  });

  it('forwards a write without a body, and invents none', async () => {
    const test = await start();
    const favorite = '/api/v1/libraries/library-1/scenes/scene-1/favorite?clearGeneration=1';
    expect(await send(test.port, {}, favorite)).toBe(204);
    expect(await send(test.port, {})).toBe(204);
    expect(test.received).toEqual([
      { url: favorite, body: '', complete: true },
      { url: RESUME, body: '', complete: true },
    ]);
  });

  it('forwards a bulk delete with its body', async () => {
    const test = await start();
    const path = '/api/v1/scenes/scene-1/markers/bulk';
    const body = '{"ids":["marker-1"]}';
    expect(await send(test.port, { method: 'DELETE', headers, body }, path)).toBe(204);
    expect(test.received).toEqual([{ url: path, body, complete: true }]);
  });
});
