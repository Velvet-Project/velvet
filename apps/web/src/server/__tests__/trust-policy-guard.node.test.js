// @vitest-environment node
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { describe, expect, it } from 'vitest';

import { createTrustPolicyScanner, scanTrustPolicy } from './trust-policy-scanner.js';

// Every address- or forwarded-header-derived decision follows one trust policy:
// client-address.js reads X-Forwarded-For/Proto/Host and sets Express `trust proxy`, and
// address-rate-limit.js is the only express-rate-limit user, keyed on that client address. Two
// earlier limiters drifted from it because nothing stopped new code from
// reading the headers or calling rateLimit() directly. This guard does.
//
// The scanner (trust-policy-scanner.js, rules described there) parses each file with the TypeScript
// compiler, so comments never count, strings never hide code, and bindings follow lexical scope.
// In short, it flags:
// - forwarded-header: a constant string or regex naming X-Forwarded-* or Forwarded;
// - raw-headers: rawHeaders or headersDistinct;
// - computed-header: a header read whose name does not resolve to constants, and any whole use of
//   a request's header bag (or an alias, destructure or helper parameter holding one) except
//   through withoutForwardedHeaders from client-address.js;
// - rate-limit-import: any constant naming the express-rate-limit module, however it is loaded;
// - trust-proxy: Express's `trust proxy` / `trust proxy fn` settings.
// The address key itself is covered by behavior, not text: address-rate-limit.test.js shows a
// caller's own keyGenerator and validate cannot replace the factory's.

const webRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../..');

// The rules each file may break, by design.
// Only the policy modules, by path. Everything else, the native API proxy included, copies
// header bags through withoutForwardedHeaders (round 3).
const ALLOWED = {
  'src/server/client-address.js': new Set(['forwarded-header', 'trust-proxy']),
  'src/server/address-rate-limit.js': new Set(['rate-limit-import']),
  // The proxy hop header has an operator-chosen name, read and then removed from
  // headers and rawHeaders so nothing after the gateway's first middleware can see its value.
  'src/server/proxy-secret.js': new Set(['computed-header', 'raw-headers']),
};

const sourceFiles = (directory) =>
  fs.readdirSync(path.join(webRoot, directory), { withFileTypes: true }).flatMap((entry) => {
    const relative = `${directory}/${entry.name}`;
    if (entry.isDirectory()) {
      return ['__tests__', 'locales', 'generated', 'test'].includes(entry.name)
        ? []
        : sourceFiles(relative);
    }
    if (!/\.(?:[cm]?js|tsx?)$/.test(entry.name) || /\.test\./.test(entry.name)) return [];
    return [relative];
  });

describe('the trust policy scanner', () => {
  it.each([
    ['rawHeaders property', 'const h = req.rawHeaders;', 'raw-headers'],
    ['rawHeaders by name', "const h = req['rawHeaders'];", 'raw-headers'],
    ['rawHeaders destructured', 'const { rawHeaders } = req;', 'raw-headers'],
    ['headersDistinct', "const h = req.headersDistinct['x-real-ip'];", 'raw-headers'],
    ['computed header name', 'const v = req.headers[name];', 'computed-header'],
    [
      'concatenated header name',
      "const v = req.headers['x-' + 'forwarded-for'];",
      'forwarded-header',
    ],
    ['template header name', 'const v = req.headers[`x-${"forwarded"}-for`];', 'forwarded-header'],
    ['computed req.get', 'const v = req.get(name);', 'computed-header'],
    ['regex literal', 'const isForwarded = /x-forwarded-for/i.test(key);', 'forwarded-header'],
    ['prefix without hyphen', "const skip = key.startsWith('x-forwarded');", 'forwarded-header'],
    ['RFC 7239 Forwarded', "const v = req.get('Forwarded');", 'forwarded-header'],
    [
      'code after a string holding //',
      "const note = 'see // docs'; const v = req.headers['x-forwarded-for'];",
      'forwarded-header',
    ],
    ['require', "const rateLimit = require('express-rate-limit');", 'rate-limit-import'],
    [
      'dynamic import',
      "const { default: rl } = await import('express-rate-limit');",
      'rate-limit-import',
    ],
    ['re-export', "export { default } from 'express-rate-limit';", 'rate-limit-import'],
    [
      'subpath import',
      "import { MemoryStore } from 'express-rate-limit/dist/index.cjs';",
      'rate-limit-import',
    ],
    ['trust proxy fn', "app.set('trust proxy fn', () => true);", 'trust-proxy'],
    ['trust proxy, double quotes', 'app.set("trust proxy", 1);', 'trust-proxy'],
  ])('flags %s', (_name, source, rule) => {
    expect(scanTrustPolicy(source)).toContain(rule);
  });

  it('flags a TypeScript import-equals require', () => {
    expect(
      scanTrustPolicy("import rateLimit = require('express-rate-limit');", 'fixture.ts')
    ).toContain('rate-limit-import');
  });

  it.each([
    ['a comment', '// Reads X-Forwarded-For only through client-address.js.\nconst a = 1;'],
    ['a block comment', "/* 'x-forwarded-for' and 'trust proxy' */ const a = 1;"],
    ['a literal header name', "const v = req.headers['content-type'];"],
    [
      'a loop over literal header names',
      "for (const name of ['range', 'if-none-match']) { if (req.headers[name]) out[name] = 1; }",
    ],
    ['a write to an outbound header object', 'headers[name] = value;'],
    ['express itself', "import express from 'express';"],
    ['another module with a similar name', "import limiter from 'express-rate-limiter-ish';"],
  ])('leaves %s alone', (_name, source) => {
    expect(scanTrustPolicy(source)).toEqual([]);
  });

  it.each([
    [
      'a lower-cased constant',
      "for (const name of ['X-Emby-Token']) { const v = req.headers[name.toLowerCase()]; }",
      [],
    ],
    [
      'a lower-cased forwarded name',
      "for (const name of ['X-Forwarded-For']) { const v = req.headers[name.toLowerCase()]; }",
      ['forwarded-header'],
    ],
    [
      'a loop over a const array',
      "const SAFE = ['range', 'if-range']; for (const name of SAFE) { const v = req.headers[name]; }",
      [],
    ],
    [
      'a local helper called with constants',
      "function getHeader(req, name) { return req?.headers?.[name]; } getHeader(req, 'user-agent');",
      [],
    ],
    [
      'a local helper over a const table',
      "const NAMES = { a: ['x-emby-token'] }; function read(req, names) { for (const n of names) req.headers[n]; } read(req, NAMES.a); read(req, ['authorization']);",
      [],
    ],
    [
      'a local helper called with an unknown name',
      'function getHeader(req, name) { return req.headers[name]; } getHeader(req, input);',
      ['computed-header'],
    ],
    [
      'an exported helper',
      'export function getHeader(req, name) { return req.headers[name]; }',
      ['computed-header'],
    ],
    [
      'a helper passed around as a value',
      "const getHeader = (req, name) => req.headers[name]; register(getHeader); getHeader(req, 'a');",
      ['computed-header'],
    ],
    [
      'a helper that reaches a forwarded header through a table',
      "const NAMES = { ip: ['x-forwarded-for'] }; function read(req, names) { for (const n of names) req.headers[n]; } read(req, NAMES.ip);",
      ['forwarded-header'],
    ],
  ])('resolves %s', (_name, source, rules) => {
    expect(scanTrustPolicy(source)).toEqual(rules);
  });

  it('flags a loop that resolves to a forwarded header name', () => {
    expect(
      scanTrustPolicy(
        "for (const name of ['range', 'x-forwarded-host']) { const v = req.headers[name]; }"
      )
    ).toContain('forwarded-header');
  });
});

// Gateway fixtures are scanned as gateway code (src/server/).
const GATEWAY = 'src/server/fixture.js';
const flag = (source, fileName = GATEWAY) => scanTrustPolicy(source, fileName);

describe('header bags (round 3, finding 1)', () => {
  it.each([
    [
      'a destructured bag read by an environment name',
      'export const read = (req) => { const { headers } = req; return headers[process.env.X]; };',
    ],
    [
      'a destructured bag read by a parameter',
      'export function read(req, name) { const { headers } = req; return headers[name]; }',
    ],
    [
      'a renamed destructured bag',
      'export function read(req, name) { const { headers: h } = req; return h[name]; }',
    ],
    [
      'an aliased bag',
      'export function read(req, name) { const h = req.headers; return h[name]; }',
    ],
    [
      'an alias through a fallback',
      'export function read(req, name) { const h = req?.headers || {}; return h[name]; }',
    ],
    ['Object.entries over the bag', 'export const all = (req) => Object.entries(req.headers);'],
    ['Object.keys over the bag', 'export const all = (req) => Object.keys(req.headers);'],
    [
      'Object.values over an alias',
      'export const all = (req) => { const h = req.headers; return Object.values(h); };',
    ],
    [
      'Object.fromEntries over the bag',
      'export const all = (req) => Object.fromEntries(Object.entries(req.headers));',
    ],
    ['a spread of the bag', 'export const copy = (req) => ({ ...req.headers });'],
    [
      'a for...in over the bag',
      'export function copy(req) { for (const k in req.headers) use(k); }',
    ],
    ['the bag handed to another module', 'export const log = (req) => logger.info(req.headers);'],
    ['the bag returned', 'export const bag = (req) => req.headers;'],
    [
      'a rest element out of the bag',
      'export const rest = (req) => { const { ...all } = req.headers; return all; };',
    ],
    [
      'the bag handed to a local helper that iterates it',
      'const pick = (headers) => Object.entries(headers); export const all = (req) => pick(req.headers);',
    ],
    [
      'get() on a route handler request with another name',
      "router.get('/x', (incoming, out) => out.send(incoming.get(name)));",
    ],
    [
      'header() on a middleware request with another name',
      'export function mw(incoming, res, next) { res.status(400); return incoming.header(name); }',
    ],
    [
      'get() on an error handler request',
      'app.use((err, incoming, res, next) => res.json(incoming.get(name)));',
    ],
    [
      'get() on a request identified by its members',
      'export const read = (incoming, name) => incoming.originalUrl && incoming.get(name);',
    ],
    [
      'a bag from a request identified by its members',
      'export const read = (incoming, name) => incoming.socket && incoming.headers[name];',
    ],
  ])('flags %s', (_name, source) => {
    expect(flag(source)).toContain('computed-header');
  });

  it.each([
    [
      'constant reads through an alias (jellyfin-root-routing.js)',
      "export const isJellyfin = (req) => { const headers = req?.headers || {}; return Boolean(headers['x-emby-token'] || headers.authorization); };",
    ],
    [
      'a destructure of constant names',
      'export const auth = (req) => { const { authorization, accept } = req.headers; return [authorization, accept]; };',
    ],
    [
      'a constant get() on a handler request',
      "router.get('/x', (incoming, out) => out.send(incoming.get('accept')));",
    ],
    ['a Map lookup', 'export const lookup = (map, name) => map.get(name);'],
    [
      'outbound headers of a non-request object',
      'export const copy = (options) => ({ ...options.headers, accept: "*/*" });',
    ],
    [
      'whole-bag copies through the shared helper',
      "import { withoutForwardedHeaders } from './client-address.js'; export const copy = (req) => Object.entries(withoutForwardedHeaders(req.headers));",
    ],
    [
      'the bag handed to a local helper that reads constants',
      "const ua = (headers) => headers['user-agent']; export const read = (req) => ua(req.headers);",
    ],
    [
      'truthiness and in-checks with constant names',
      "export const has = (req) => Boolean(req.headers) && 'authorization' in req.headers;",
    ],
    [
      'browser code with a fetch Request',
      'export const copy = (request) => new Headers(request.headers);',
      'src/platform/velvet/sdkTransport.ts',
    ],
  ])('leaves %s alone', (_name, source, fileName = GATEWAY) => {
    expect(flag(source, fileName)).toEqual([]);
  });

  it('accepts the helper only from the trust policy module', () => {
    expect(
      flag(
        "import { withoutForwardedHeaders } from './lookalike.js'; export const copy = (req) => Object.entries(withoutForwardedHeaders(req.headers));"
      )
    ).toContain('computed-header');
    expect(
      flag(
        'const withoutForwardedHeaders = (h) => h; export const copy = (req) => Object.entries(withoutForwardedHeaders(req.headers));'
      )
    ).toContain('computed-header');
  });

  it('checks the names a bag is read by in a for...of over constants', () => {
    expect(
      flag(
        "export function copy(req) { const h = req.headers; for (const n of ['range', 'x-forwarded-for']) h[n]; }"
      )
    ).toContain('forwarded-header');
  });
});

describe('lexical scope (round 3, finding 2)', () => {
  it.each([
    [
      'an inner const shadowing an outer constant',
      "const header = 'user-agent'; export function read(req, configured) { const header = configured; return req.headers[header]; }",
    ],
    [
      'a let shadowing an outer constant',
      "const name = 'accept'; export function read(req) { let name = next(); return req.headers[name]; }",
    ],
    [
      'a var shadowing an outer constant',
      "const name = 'accept'; export function read(req) { var name = next(); return req.headers[name]; }",
    ],
    [
      'a parameter shadowing an outer constant',
      "const name = 'accept'; export function read(req, name) { return req.headers[name]; }",
    ],
    [
      'a block-scoped const shadowing an outer constant',
      "const name = 'accept'; export function read(req, input) { { const name = input; return req.headers[name]; } }",
    ],
    [
      'a constant table shadowed by a parameter',
      "const NAMES = { ua: 'user-agent' }; export function read(req, NAMES) { return req.headers[NAMES.ua]; }",
    ],
  ])('flags %s', (_name, source) => {
    expect(flag(source)).toContain('computed-header');
  });

  it('resolves an inner constant that shadows an unknown outer binding', () => {
    expect(
      flag(
        "let name = input(); export function read(req) { const name = 'accept'; return req.headers[name]; }"
      )
    ).toEqual([]);
  });

  it('checks a shadowing constant against the forwarded rule', () => {
    expect(
      flag(
        "const name = 'accept'; export function read(req) { const name = 'x-real' + 'ip'; return req.headers[name]; }"
      )
    ).toEqual([]);
    expect(
      flag(
        "const name = 'accept'; export function read(req) { const name = 'x-forwarded' + '-host'; return req.headers[name]; }"
      )
    ).toContain('forwarded-header');
  });
});

describe('rate-limit module specifiers (round 3, finding 3)', () => {
  it.each([
    ['a dynamic import of a bound name', "const spec = 'express-rate-limit'; await import(spec);"],
    ['a require of a bound name', "const spec = 'express-rate-limit'; require(spec);"],
    [
      'createRequire through a renamed loader',
      "import { createRequire } from 'node:module'; const load = createRequire(import.meta.url); load('express-rate-limit');",
    ],
    ['a folded specifier', "const spec = 'express-' + 'rate-limit'; await import(spec);"],
    [
      'a specifier in a table',
      "const MODULES = { limit: 'express-rate-limit/dist' }; use(MODULES);",
    ],
  ])('flags %s', (_name, source) => {
    expect(flag(source)).toContain('rate-limit-import');
  });

  it('flags the specifier whatever the file is called', () => {
    expect(
      flag("import rateLimit from 'express-rate-limit';", 'src/server/address-rate-limit.js')
    ).toContain('rate-limit-import');
  });
});

describe('the gateway trust policy guard', () => {
  const files = sourceFiles('src');
  // One program over every file, so each identifier resolves to its real binding.
  const scanFile = createTrustPolicyScanner(
    Object.fromEntries(
      files.map((file) => [file, fs.readFileSync(path.join(webRoot, file), 'utf8')])
    )
  );

  it('scans the gateway and module server code', () => {
    expect(files).toContain('src/server/server.js');
    expect(files).toContain('src/modules/jellyfin/server/jellyfin-routes.js');
  });

  it('finds every rule only where the trust policy allows it', () => {
    const violations = files.flatMap((file) => {
      const allowed = ALLOWED[file] ?? new Set();
      return scanFile(file)
        .filter((rule) => !allowed.has(rule))
        .map((rule) => `${file}: ${rule}`);
    });
    expect(violations).toEqual([]);
    // Resolves every source file in one program: seconds of CPU, slower on a busy runner.
  }, 30_000);

  it('still sees what the allowed files do', () => {
    expect(scanFile('src/server/client-address.js')).toEqual(['forwarded-header', 'trust-proxy']);
    expect(scanFile('src/server/address-rate-limit.js')).toEqual(['rate-limit-import']);
    expect(scanFile('src/server/proxy-secret.js').sort()).toEqual([
      'computed-header',
      'raw-headers',
    ]);
  });

  it('passes the header copies that go through the shared helper', () => {
    expect(scanFile('src/server/native-api-proxy.js')).toEqual([]);
    expect(scanFile('src/server/jellyfin-root-routing.js')).toEqual([]);
  });
});
