// @vitest-environment node
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { describe, expect, it } from 'vitest';

import { GATEWAY_ROUTES, browserGatewayTier, matchGatewayRoute } from '../velvet-gateway-routes.js';

const sourceRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const generatedSdk = path.join(sourceRoot, 'platform/velvet/generated/sdk.gen.ts');

// The published operations, read from the SDK generated from apps/server/api/openapi.yaml.
const publishedOperations = () => {
  const source = fs.readFileSync(generatedSdk, 'utf8');
  const operations = new Map();
  const pattern =
    /export const (\w+) = <ThrowOnError[\s\S]*?\(options\??\.client \?\? client\)\.(get|post|put|patch|delete|head)<[\s\S]*?url: '([^']+)'/g;
  for (const [, name, method, url] of source.matchAll(pattern)) {
    operations.set(name, { method: method.toUpperCase(), path: url });
  }
  return operations;
};

const SAMPLE_PARAMS = {
  kind: 'performer',
  targetKind: 'scene',
  role: 'cover',
  axis: 'stroke',
  extensionId: 'app.velvetproject.fixture',
  task: 'scan',
  route: 'status',
  resource: 'profiles',
  scopeKind: 'library',
  scopeId: 'library-1',
  field: 'title',
  reportId: '0195f3a2-1111-7000-8000-000000000001',
  part: 'device',
  referenceCode: 'VLV-7K2M-9QXD',
};
const sampleUrl = (template) =>
  template.replace(/\{(\w+)\}/g, (_, name) => SAMPLE_PARAMS[name] ?? `${name.toLowerCase()}-1`);

// Browser modules that import generated SDK operations (tests and the Node server excluded).
const browserSources = (directory = sourceRoot) =>
  fs.readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const location = path.join(directory, entry.name);
    if (entry.isDirectory()) {
      return ['__tests__', 'generated', 'server', 'node_modules'].includes(entry.name)
        ? []
        : browserSources(location);
    }
    return /\.(?:ts|tsx)$/.test(entry.name) && !/\.test\.tsx?$/.test(entry.name) ? [location] : [];
  });

const importedSdkOperations = (operations) => {
  const used = new Set();
  const imports = /import\s*\{([^}]*)\}\s*from\s*'[^']*velvet\/generated(?:\/index|\/sdk\.gen)?'/g;
  for (const file of browserSources()) {
    for (const [, specifiers] of fs.readFileSync(file, 'utf8').matchAll(imports)) {
      for (const specifier of specifiers.split(',')) {
        const name = specifier.trim().split(/\s+as\s+/)[0];
        if (operations.has(name)) used.add(name);
      }
    }
  }
  return used;
};

describe('Velvet Server gateway route table', () => {
  it('lists published gateway operations while sign-in stays behind the cookie session routes', () => {
    const operations = publishedOperations();
    expect(operations.size).toBeGreaterThan(100);
    const published = new Set(
      [...operations.values()]
        // Native clients use these directly; the browser uses /auth/administrator and never gets a Core token.
        .filter(({ path: url }) => !url.startsWith('/api/v1/auth/administrator'))
        .map(({ method, path: url }) => `${method} ${url}`)
    );
    const listed = new Set(GATEWAY_ROUTES.map((route) => `${route.method} ${route.path}`));
    expect([...listed].filter((operation) => !published.has(operation))).toEqual([]);
    expect([...published].filter((operation) => !listed.has(operation))).toEqual([]);
  });

  it('forwards every published operation the browser calls through the generated SDK', () => {
    const operations = publishedOperations();
    const used = importedSdkOperations(operations);
    expect(used.size).toBeGreaterThan(50);
    const unforwarded = [...used].filter((name) => {
      const { method, path: template } = operations.get(name);
      const route = matchGatewayRoute(method, sampleUrl(template));
      return !route || route.tier === 'native';
    });
    expect(unforwarded).toEqual([]);
  });

  it.each([
    ['GET', '/api/v1/client-policy?libraryId=library-1&deviceClass=web'],
    ['GET', '/api/v1/libraries/library-1'],
    ['GET', '/api/v1/libraries/library-1/scenes/scene-1/subtitles'],
    ['GET', '/api/v1/libraries/library-1/scenes/scene-1/subtitles/subtitle-1/content'],
    ['GET', '/api/v1/extensions/app.velvetproject.user-data/resources/state'],
    ['PUT', '/api/v1/extensions/app.velvetproject.user-data/resources/state'],
    ['GET', '/api/v1/libraries/library-1/metadata/providers/provider-1/matches/candidate-1/image'],
    ['GET', '/api/v1/scenes/scene-1/renditions/rendition-1/original'],
    [
      'GET',
      '/api/v1/extensions/app.velvetproject.people-identification/export?includeSensitiveData=true',
    ],
    ['GET', '/api/v1/playback-sessions/session-1/master.m3u8'],
  ])('forwards the hand-built browser request %s %s', (method, originalUrl) => {
    const route = matchGatewayRoute(method, originalUrl);
    expect(route).not.toBeNull();
    expect(route.tier).not.toBe('native');
  });

  it('admits taking one scene out of the history for readers', () => {
    expect(matchGatewayRoute('GET', '/api/v1/history/scene-1/watched')).toMatchObject({
      tier: 'read',
      noStore: true,
    });
    expect(matchGatewayRoute('DELETE', '/api/v1/history/scene-1')).toMatchObject({
      tier: 'read',
      invalidates: false,
    });
    expect(matchGatewayRoute('DELETE', '/api/v1/history/scene%2F1')).toBeNull();
  });

  it('admits Continue removal for readers within the playback budget', () => {
    expect(
      matchGatewayRoute('DELETE', '/api/v1/libraries/library-1/continue/scene-1')
    ).toMatchObject({
      tier: 'read',
      admission: 'playback',
    });
    expect(
      matchGatewayRoute('DELETE', '/api/v1/libraries/library-1/continue/scene%2F1')
    ).toBeNull();
  });

  it.each([
    // Published, but answered only for native clients the Server authorizes directly.
    ['POST', '/api/v1/libraries/library-1/webhooks/library-change'],
    ['POST', '/api/v1/libraries/library-1/webhooks/whisparr'],
    ['GET', '/api/v1/libraries/library-1/continue'],
    ['GET', '/api/v1/playback-grants/grant/media.mp4'],
    // Unpublished methods on published paths.
    ['PUT', '/api/v1/libraries'],
    ['DELETE', '/api/v1/libraries/library-1/entity-directory'],
    ['POST', '/api/v1/libraries/library-1/jobs/job-1/events'],
    ['GET', '/api/v1/libraries/library-1/stash-imports/connection/apply'],
    ['OPTIONS', '/api/v1/libraries'],
    // Unknown operations and paths outside the contract.
    ['GET', '/api/v1/libraries/library-1/metadata/secrets'],
    ['GET', '/api/v1/system/environment'],
    ['GET', '/graphql'],
    // Traversal and encoded separators never satisfy an identifier.
    ['GET', '/api/v1/libraries/../system/info'],
    ['GET', '/api/v1/libraries/library-1/../../audit/events'],
    ['GET', '/api/v1/scenes/scene-1%2F..%2F..%2Faudit'],
    ['GET', '/api/v1/libraries/library%2F1/scenes'],
    // An encoded spelling of a limited route never borrows its entry (or skips its budget).
    ['POST', '/api/v1/account/personalization-pin/%76erify'],
    ['GET', '/api/v1/extensions/App.Bad/routes/status'],
    ['DELETE', '/api/v1/libraries/library-1/renditions/rendition-1/timed-actions/unknown-axis'],
    ['GET', '/api/v1/scenes/scene-1/relationships/director'],
    // External players accept no query string.
    ['GET', '/api/v1/playback-targets?scope=all'],
  ])('does not forward %s %s', (method, originalUrl) => {
    const route = matchGatewayRoute(method, originalUrl);
    expect(route === null || route.tier === 'native').toBe(true);
  });

  // A studio's mark: catches a gateway that rejects the mark
  // role, which the generated SDK calls would never reach the server
  // through, or that lets a non-administrator reject a cut. Pure matching; a
  // few milliseconds.
  it.each([
    ['GET', '/api/v1/libraries/library-1/artwork/studio/studio-1/mark'],
    ['PUT', '/api/v1/libraries/library-1/artwork/studio/studio-1/mark'],
    ['DELETE', '/api/v1/libraries/library-1/artwork/studio/studio-1/mark'],
    ['GET', '/api/v1/libraries/library-1/source-classifications'],
    ['POST', '/api/v1/libraries/library-1/source-classifications'],
    ['POST', '/api/v1/libraries/library-1/source-classifications/resolve'],
    ['POST', '/api/v1/libraries/library-1/artwork/studio/studio-1/mark/upload'],
    ['PUT', '/api/v1/libraries/library-1/artwork/studio/studio-1/mark/crop-rejection'],
    ['DELETE', '/api/v1/libraries/library-1/artwork/studio/studio-1/mark/crop-rejection'],
  ])('forwards the studio mark operation %s %s to administrators', (method, originalUrl) => {
    expect(matchGatewayRoute(method, originalUrl)?.tier).toBe('admin');
  });

  it('forwards problem reports to readers and their review to administrators only', () => {
    const report = '0195f3a2-1111-7000-8000-000000000001';
    for (const [method, url] of [
      ['GET', '/api/v1/problem-reports/status'],
      ['GET', '/api/v1/problem-reports'],
      ['POST', '/api/v1/problem-reports'],
      ['PUT', `/api/v1/problem-reports/${report}/parts/logs?offset=786432`],
      ['POST', `/api/v1/problem-reports/${report}/finish`],
      ['DELETE', '/api/v1/problem-reports/VLV-7K2M-9QXD'],
    ]) {
      const route = matchGatewayRoute(method, url);
      expect(route?.tier, `${method} ${url}`).toBe('read');
      expect(route?.cacheable).toBe(false);
      expect(route?.noStore).toBe(true);
      expect(route?.invalidates).toBe(false);
    }
    expect(
      matchGatewayRoute('PUT', `/api/v1/problem-reports/${report}/parts/logs?offset=0`)?.timeout
    ).toBe('transfer');
    for (const [method, url] of [
      ['GET', '/api/v1/admin/problem-reports?limit=50'],
      ['DELETE', '/api/v1/admin/problem-reports'],
      ['GET', '/api/v1/admin/problem-reports/settings'],
      ['PUT', '/api/v1/admin/problem-reports/settings'],
      ['GET', `/api/v1/admin/problem-reports/${report}`],
      ['DELETE', `/api/v1/admin/problem-reports/${report}`],
      ['GET', `/api/v1/admin/problem-reports/${report}/parts/screenshot`],
      ['GET', `/api/v1/admin/problem-reports/${report}/download?sections=server,jobs`],
    ]) {
      expect(matchGatewayRoute(method, url)?.tier, `${method} ${url}`).toBe('admin');
    }
    expect(
      matchGatewayRoute('GET', `/api/v1/admin/problem-reports/${report}/parts/screenshot`)?.media
    ).toBe('stream');
    // Only the allowlisted parts, a UUID report id, and no query where none is published.
    for (const [method, url] of [
      ['PUT', `/api/v1/problem-reports/${report}/parts/cookies?offset=0`],
      ['PUT', '/api/v1/problem-reports/not-a-uuid/parts/logs?offset=0'],
      ['POST', `/api/v1/problem-reports/${report}/finish?again=1`],
      ['POST', `/api/v1/problem-reports/${report}/finish?expectedAccount=a&again=1`],
      ['DELETE', '/api/v1/problem-reports/VLV-7K2M-9QXD?force=1'],
      ['GET', '/api/v1/admin/problem-reports/../audit/events'],
    ]) {
      expect(matchGatewayRoute(method, url), `${method} ${url}`).toBeNull();
    }
    // Every report route takes exactly the query it publishes, nothing else.
    const pin = 'a'.repeat(64);
    for (const [method, url, tier] of [
      [
        'PUT',
        `/api/v1/problem-reports/${report}/parts/logs?offset=0&expectedAccount=${pin}`,
        'read',
      ],
      ['GET', '/api/v1/admin/problem-reports?limit=50&cursor=1_x', 'admin'],
      ['GET', `/api/v1/admin/problem-reports/${report}/download?sections=server,jobs`, 'admin'],
    ]) {
      expect(matchGatewayRoute(method, url)?.tier, `${method} ${url}`).toBe(tier);
    }
    for (const [method, url] of [
      ['PUT', `/api/v1/problem-reports/${report}/parts/logs?offset=0&debug=1`],
      ['GET', '/api/v1/admin/problem-reports?limit=50&format=csv'],
      ['GET', `/api/v1/admin/problem-reports/${report}/download?sections=server&raw=1`],
      ['GET', `/api/v1/admin/problem-reports/${report}?x=1`],
      ['GET', `/api/v1/admin/problem-reports/${report}/parts/logs?x=1`],
      ['GET', '/api/v1/admin/problem-reports/settings?x=1'],
      ['DELETE', '/api/v1/admin/problem-reports?all=1'],
    ]) {
      expect(matchGatewayRoute(method, url), `${method} ${url}`).toBeNull();
    }
    // A send names its account; that is the only query finish and delete take.
    for (const [method, url] of [
      ['POST', `/api/v1/problem-reports/${report}/finish?expectedAccount=${'a'.repeat(64)}`],
      ['DELETE', `/api/v1/problem-reports/VLV-7K2M-9QXD?expectedAccount=${'a'.repeat(64)}`],
    ]) {
      expect(matchGatewayRoute(method, url)?.tier, `${method} ${url}`).toBe('read');
    }
    expect(
      browserGatewayTier({ method: 'GET', originalUrl: '/api/v1/admin/problem-reports/x/y' })
    ).toBe('admin');
  });

  it('answers HEAD from the GET operation when no HEAD operation is published', () => {
    expect(matchGatewayRoute('HEAD', '/api/v1/libraries/library-1/images/image-1/original')).toBe(
      matchGatewayRoute('GET', '/api/v1/libraries/library-1/images/image-1/original')
    );
    expect(
      matchGatewayRoute('HEAD', '/api/v1/playback-sessions/session-1/master.m3u8')?.method
    ).toBe('HEAD');
  });

  it('keeps per-entry behavior consistent', () => {
    for (const route of GATEWAY_ROUTES) {
      const label = `${route.method} ${route.path}`;
      expect(['read', 'admin', 'native'], label).toContain(route.tier);
      if (route.cacheable) {
        expect([route.method, route.tier, route.invalidates], label).toEqual([
          'GET',
          'read',
          false,
        ]);
      }
      if (route.uncachedWith.length > 0) expect(route.cacheable, label).toBe(true);
      if (route.media) expect(['GET', 'HEAD'], label).toContain(route.method);
      if (route.method === 'GET' || route.method === 'HEAD')
        expect(route.invalidates, label).toBe(false);
      for (const name of Object.keys(route.params))
        expect(route.path, label).toContain(`{${name}}`);
    }
  });

  it('separates the per-person user-data state from extension administration', () => {
    const state = '/api/v1/extensions/app.velvetproject.user-data/resources/state';
    expect(matchGatewayRoute('PUT', state)).toMatchObject({
      tier: 'read',
      admission: 'playback',
      invalidates: false,
    });
    expect(
      matchGatewayRoute('PUT', '/api/v1/extensions/app.velvetproject.user-data/resources/profiles')
    ).toMatchObject({ tier: 'admin', invalidates: false });
    expect(
      matchGatewayRoute('PUT', '/api/v1/extensions/app.velvetproject.fixture/resources/state')
    ).toMatchObject({ tier: 'admin', invalidates: true });
  });

  it.each([
    ['GET', '/api/v1/libraries/library-1/presentations/presentation-1/projection', false],
    ['PUT', '/api/v1/libraries/library-1/presentations/presentation-1/projection', true],
    ['DELETE', '/api/v1/libraries/library-1/presentations/presentation-1/projection', true],
    ['GET', '/api/v1/libraries/library-1/vr-reclassifications', false],
    ['POST', '/api/v1/libraries/library-1/vr-reclassifications', false],
    ['POST', '/api/v1/libraries/library-1/performer-identity-backfills', false],
    [
      'GET',
      '/api/v1/libraries/library-1/performer-identity-backfills/job-1/actions?after=10&limit=50',
      false,
    ],
    ['GET', '/api/v1/libraries/library-1/vr-reclassifications/run-1', false],
    ['DELETE', '/api/v1/libraries/library-1/vr-reclassifications/run-1', false],
    [
      'GET',
      '/api/v1/libraries/library-1/vr-reclassifications/run-1/proposals?rule=tag&limit=50',
      false,
    ],
    ['GET', '/api/v1/libraries/library-1/vr-reclassifications/run-1/proposals.csv?rule=tag', false],
  ])(
    'forwards the VR detection operation %s %s to administrators only, never cached',
    (method, url, invalidates) => {
      expect(matchGatewayRoute(method, url)).toMatchObject({
        tier: 'admin',
        noStore: true,
        cacheable: false,
        invalidates,
      });
    }
  );

  it.each([
    ['GET', '/api/v1/libraries/library-1/presentations/presentation-1/projection?revision=x'],
    ['POST', '/api/v1/libraries/library-1/presentations/presentation-1/projection'],
    ['GET', '/api/v1/libraries/library-1/vr-reclassifications/run-1/proposals.json'],
    ['PUT', '/api/v1/libraries/library-1/vr-reclassifications/run-1'],
  ])('does not forward the unpublished VR detection request %s %s', (method, url) => {
    expect(matchGatewayRoute(method, url)).toBeNull();
  });

  it('forwards the clear-generation status read to any reader, never cached', () => {
    expect(matchGatewayRoute('GET', '/api/v1/user-data')).toMatchObject({
      tier: 'read',
      noStore: true,
    });
    expect(matchGatewayRoute('GET', '/api/v1/user-data')?.cacheable).not.toBe(true);
  });

  it.each([
    ['GET', '/api/v1/favorites/performers'],
    ['DELETE', '/api/v1/favorites/tags'],
    ['PUT', '/api/v1/favorites/studios/studio-1'],
    ['DELETE', '/api/v1/favorites/studios/studio-1'],
    ['GET', '/api/v1/user-settings/visual'],
    ['PUT', '/api/v1/user-settings/preferences'],
    ['DELETE', '/api/v1/user-settings/visual'],
    ['GET', '/api/v1/playlists'],
    ['PUT', '/api/v1/playlists/list-1'],
    ['DELETE', '/api/v1/playlists/list-1'],
    ['GET', '/api/v1/history'],
    ['PUT', '/api/v1/history/scene-1'],
    ['DELETE', '/api/v1/history'],
    ['DELETE', '/api/v1/user-data'],
  ])(
    'forwards the per-person account collection %s %s without invalidating catalog reads',
    (method, originalUrl) => {
      expect(matchGatewayRoute(method, originalUrl)).toMatchObject({
        tier: 'read',
        invalidates: false,
      });
    }
  );

  it.each([
    ['GET', '/api/v1/account/personalization-pin'],
    ['POST', '/api/v1/account/personalization-pin/verify'],
  ])(
    'forwards the personalization PIN operation %s %s to any reader, never cached',
    (method, url) => {
      expect(matchGatewayRoute(method, url)).toMatchObject({
        tier: 'read',
        noStore: true,
        cacheable: false,
        invalidates: false,
      });
      expect(browserGatewayTier({ method, originalUrl: url })).toBe('read');
    }
  );

  it('admits PIN verification on its own per-address budget with a bounded body parser', () => {
    expect(matchGatewayRoute('POST', '/api/v1/account/personalization-pin/verify')).toMatchObject({
      admission: 'personalizationPin',
      body: 'personalizationPin',
    });
    expect(matchGatewayRoute('GET', '/api/v1/account/personalization-pin')).toMatchObject({
      admission: 'browse',
      body: null,
    });
  });

  it('no longer answers PINs from the gateway itself', () => {
    const server = fs.readFileSync(path.join(sourceRoot, 'server/server.js'), 'utf8');
    expect(server).not.toContain('/api/verify-pin');
    expect(server).not.toContain('STEALTH_PIN');
    expect(matchGatewayRoute('POST', '/api/verify-pin')).toBeNull();
    expect(browserGatewayTier({ method: 'POST', originalUrl: '/api/verify-pin' })).toBeNull();
  });

  it.each([
    ['GET', '/api/v1/libraries/library-1/generated-assets/asset-1/content'],
    ['HEAD', '/api/v1/libraries/library-1/generated-assets/asset-1/content'],
    ['GET', '/api/v1/libraries/library-1/generated-assets/sprite-1/backup-still?v=abc123'],
    ['GET', '/api/v1/scenes/scene-1/clip-thumbnails/83251'],
    ['GET', '/api/v1/libraries/library-1/images/image-1/original'],
  ])('admits the image read %s %s on the media budget', (method, url) => {
    expect(matchGatewayRoute(method, url)).toMatchObject({ tier: 'read', admission: 'media' });
  });

  it('keeps artwork authorization and the mutation budget independent of card reads', () => {
    const path = '/api/v1/libraries/lib/artwork/scene/id/cover';
    expect(matchGatewayRoute('GET', path)).toMatchObject({ tier: 'admin', admission: 'media' });
    for (const method of ['POST', 'PUT', 'DELETE'])
      expect(matchGatewayRoute(method, path)).toMatchObject({ tier: 'admin', admission: 'browse' });
  });

  it('keeps every other route off the media budget', () => {
    const media = GATEWAY_ROUTES.filter((entry) => entry.admission === 'media');
    expect(media.map((entry) => `${entry.method} ${entry.path}`).sort()).toEqual([
      'GET /api/v1/libraries/{libraryId}/artwork/{targetKind}/{targetId}/{role}',
      'GET /api/v1/libraries/{libraryId}/generated-assets/{assetId}/backup-still',
      'GET /api/v1/libraries/{libraryId}/generated-assets/{assetId}/content',
      'GET /api/v1/libraries/{libraryId}/images/{imageId}/original',
      'GET /api/v1/scenes/{sceneId}/clip-thumbnails/{startMs}',
    ]);
  });

  it('admits history writes on the playback budget', () => {
    expect(matchGatewayRoute('PUT', '/api/v1/history/scene-1')).toMatchObject({
      admission: 'playback',
    });
  });

  it.each([
    ['GET', '/api/v1/unknown-operation', 'read'],
    ['GET', '/api/v1/playback-grants/grant/video.json', 'read'],
    ['DELETE', '/api/v1/libraries/library-1/unknown', 'admin'],
    ['POST', '/api/v1/libraries/library-1/scenes/scene-1/subtitles', 'admin'],
    ['DELETE', '/api/v1/libraries/library-1/scenes/scene-1/subtitles/subtitle-1', 'admin'],
    ['GET', '/api/v1/client-policy/scopes/library/library-1', 'admin'],
    ['GET', '/api/config', null],
    ['GET', '/api/v1x/libraries', null],
  ])('tiers the unmatched browser request %s %s as %s', (method, originalUrl, tier) => {
    expect(browserGatewayTier({ method, originalUrl })).toBe(tier);
  });
});
