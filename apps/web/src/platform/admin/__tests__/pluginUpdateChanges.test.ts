import { describe, expect, it } from 'vitest';

import {
  largePluginStorage,
  pluginInstallChanges,
  pluginUpdateChanges,
} from '../pluginUpdateChanges';
import type { ExtensionInstallation, ExtensionManifest } from '../../velvet/generated';

const manifest = (overrides: Partial<ExtensionManifest> = {}): ExtensionManifest =>
  ({
    id: 'app.velvetproject.user-data',
    name: 'User data',
    version: '0.1.0',
    contractRange: 'v1',
    executable: 'user-data.wasm',
    permissions: ['events:read'],
    events: [],
    tasks: [],
    routes: [],
    resources: [],
    limits: {},
    ...overrides,
  }) as ExtensionManifest;

const running = (overrides: Partial<ExtensionManifest> = {}, granted = ['events:read']) =>
  ({
    manifest: manifest(overrides),
    digest: 'a'.repeat(64),
    state: 'enabled',
    grantedPermissions: granted,
    appliedMigrations: [],
  }) as unknown as ExtensionInstallation;

describe('pluginUpdateChanges', () => {
  it('explains the account storage declaration and its scheduled access', () => {
    const privateStorage = {
      contract: 'account-documents.v1' as const,
      directories: ['collections', 'releases'],
      scheduled: 'releases',
    };
    const next = manifest({ privateStorage });
    const changes = pluginUpdateChanges(running(), next);
    expect(changes).toHaveLength(1);
    expect(changes[0].label).toBe('Private account storage');
    expect(changes[0].added).toEqual([
      'Encrypted files for each account in collections, releases',
      'Scheduled access to opted-in accounts in releases',
    ]);
    expect(pluginUpdateChanges(running({ privateStorage }), next)).toEqual([]);
    expect(pluginUpdateChanges(running({ privateStorage }), manifest())[0].added).toEqual([
      'Use the legacy account storage layout',
    ]);
  });

  it('lists nothing when an update widens nothing', () => {
    expect(pluginUpdateChanges(running(), manifest({ version: '0.2.0' }))).toEqual([]);
  });

  // The TMDB version that can send a v3 API Key adds one credential handle and
  // nothing else, so its review lists exactly that row. Catches the review hiding the handle or
  // listing an unchanged host, method or budget. Pure, microseconds.
  it('lists only the added credential handle for the TMDB API Key update', () => {
    const broker = {
      allowedHosts: ['api.themoviedb.org'],
      allowedMethods: ['GET'],
      credentialHandles: ['provider-bearer'],
      maxRequests: 2,
      maxRequestBytes: 0,
      maxResponseBytes: 1048576,
      timeoutSeconds: 10,
      maxRedirects: 0,
    };
    const permissions = ['http-fetch:allowlist', 'secret:provider-credential'];
    const changes = pluginUpdateChanges(
      running({ permissions, httpBroker: broker } as Partial<ExtensionManifest>, permissions),
      manifest({
        version: '0.1.0',
        permissions,
        httpBroker: {
          ...broker,
          credentialHandles: ['provider-bearer', 'provider-query-api-key'],
        },
      } as Partial<ExtensionManifest>)
    );
    expect(changes).toEqual([
      {
        label: 'Credential handles',
        before: ['provider-bearer'],
        after: ['provider-bearer', 'provider-query-api-key'],
        added: ['provider-query-api-key'],
      },
    ]);
  });

  it('names a new event subscription with its before and after', () => {
    expect(pluginUpdateChanges(running(), manifest({ events: ['catalog.changed'] }))).toEqual([
      {
        label: 'Event subscriptions',
        before: [],
        after: ['catalog.changed'],
        added: ['catalog.changed'],
      },
    ]);
  });

  it('compares permissions with the grants, not the declarations', () => {
    const changes = pluginUpdateChanges(
      running({ permissions: ['events:read', 'catalog:read'] }, ['events:read']),
      manifest({ permissions: ['events:read', 'catalog:read'] })
    );
    expect(changes).toEqual([
      {
        label: 'Permissions',
        before: ['events:read'],
        after: ['events:read', 'catalog:read'],
        added: ['catalog:read'],
      },
    ]);
  });

  it('names resources, contracts, brokers, database requirements and sensitive data', () => {
    const labels = pluginUpdateChanges(
      running(),
      manifest({
        resources: ['profiles'],
        resourceContracts: { profiles: ['profiles.v1'] },
        requiredBrokers: ['job:submit'],
        databaseRequirements: [{ driver: 'postgres', feature: 'pgvector' }],
        sensitiveData: true,
        routes: ['GET /status'],
      } as Partial<ExtensionManifest>)
    ).map((change) => change.label);
    expect(labels).toEqual([
      'Routes',
      'Resources',
      'Resource contracts',
      'Host brokers',
      'Database requirements',
      'Sensitive data',
    ]);
  });

  it('lists a raised limit or budget before and after, and leaves lowered ones out', () => {
    const limits = {
      timeoutSeconds: 10,
      maxConcurrentTasks: 1,
      maxEventRetries: 2,
      maxStorageBytes: 1048576,
      maxResponseBytes: 1048576,
    };
    const broker = {
      allowedHosts: ['api.example.test'],
      allowedMethods: ['GET'],
      credentialHandles: [],
      maxRequests: 10,
      maxRequestBytes: 1024,
      maxResponseBytes: 1048576,
      timeoutSeconds: 10,
      maxRedirects: 1,
    } as ExtensionManifest['httpBroker'];
    const changes = pluginUpdateChanges(
      running({ limits, httpBroker: broker }),
      manifest({
        limits: { ...limits, maxStorageBytes: 1099511627776, timeoutSeconds: 5 },
        httpBroker: { ...broker!, maxRedirects: 5, maxRequestBytes: 512, timeoutSeconds: 30 },
      })
    );
    expect(changes).toEqual([
      {
        label: 'Storage',
        before: ['1 MiB'],
        after: ['1 TiB'],
        added: ['1 TiB'],
        raised: true,
      },
      {
        label: 'Outbound timeout',
        before: ['10 s'],
        after: ['30 s'],
        added: ['30 s'],
        raised: true,
      },
      {
        label: 'Outbound redirects',
        before: ['1'],
        after: ['5'],
        added: ['5'],
        raised: true,
      },
    ]);
  });

  it('names new identity URLs', () => {
    expect(
      pluginUpdateChanges(
        running(),
        manifest({ identityUrls: ['https://api.example.test/p/{id}'] })
      )
    ).toEqual([
      {
        label: 'Identity URLs',
        before: [],
        after: ['https://api.example.test/p/{id}'],
        added: ['https://api.example.test/p/{id}'],
      },
    ]);
  });

  // A first install compares with nothing, so it lists every broker, host, credential handle
  // and limit; permissions are left to the grant list.
  it('lists everything a first install asks for', () => {
    const changes = pluginInstallChanges(
      manifest({
        permissions: ['http-fetch:allowlist', 'secret:provider-credential'],
        requiredBrokers: ['face-inference:run'],
        limits: { timeoutSeconds: 30, maxConcurrentTasks: 2, maxStorageBytes: 1048576 },
        httpBroker: {
          allowedHosts: ['api.example.test'],
          allowedMethods: ['GET'],
          credentialHandles: ['provider-bearer'],
          maxRequests: 4,
        },
      } as Partial<ExtensionManifest>)
    );
    const byLabel = Object.fromEntries(changes.map((change) => [change.label, change.after]));
    expect(byLabel).toMatchObject({
      'Host brokers': ['face-inference:run'],
      'Outbound hosts': ['api.example.test'],
      'Credential handles': ['provider-bearer'],
      'Task timeout': ['30 s'],
      'Concurrent tasks': ['2'],
      Storage: ['1 MiB'],
      'Outbound requests': ['4'],
    });
    expect(byLabel.Permissions).toBeUndefined();
  });

  it('calls out storage limits of 1 GiB and more', () => {
    const limited = (maxStorageBytes?: number) =>
      manifest({ limits: { maxStorageBytes } } as Partial<ExtensionManifest>);
    expect(largePluginStorage(limited(512 * 1024 ** 2))).toBeNull();
    expect(largePluginStorage(limited())).toBeNull();
    expect(largePluginStorage(limited(1024 ** 3))).toBe('1 GiB');
    expect(largePluginStorage(limited(500 * 1024 ** 3))).toBe('500 GiB');
  });
});
