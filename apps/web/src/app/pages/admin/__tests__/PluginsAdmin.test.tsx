import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import userEvent from '@testing-library/user-event';
import PluginsAdmin from '../PluginsAdmin';

const sources = [
  {
    id: 'official',
    name: 'Official',
    url: 'https://plugins.velvet.app/index.json',
    enabled: true,
    official: true,
  },
  {
    id: 'community',
    name: 'Community',
    url: 'https://community.example/index.json',
    enabled: true,
    official: false,
  },
];
const mount = () =>
  render(
    <QueryClientProvider
      client={
        new QueryClient({
          defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
        })
      }
    >
      <PluginsAdmin />
    </QueryClientProvider>
  );
const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

describe('Plugins administration', () => {
  afterEach(() => vi.unstubAllGlobals());
  it('activates user data browser-only, then retains a separately approved server storage choice', async () => {
    let installation = {
      manifest: {
        id: 'app.velvetproject.user-data',
        name: 'User data',
        version: '0.1.0',
        permissions: ['tasks:run', 'user-data:store'],
        sensitiveData: true,
      },
      digest: 'a'.repeat(64),
      state: 'awaiting_review',
      grantedPermissions: [] as string[],
      userDataStorage: 'browser',
    };
    const grants: string[][] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        if (path.endsWith('/activate')) {
          const body = await request.json();
          expect(body.acknowledgeStorage).toBe(
            body.permissions.includes('user-data:store') ? true : undefined
          );
          grants.push(body.permissions);
          installation = {
            ...installation,
            state: 'enabled',
            grantedPermissions: body.permissions,
            userDataStorage: body.permissions.includes('user-data:store') ? 'server' : 'browser',
          };
          return json(installation);
        }
        if (path === '/api/v1/extensions') return json({ items: [installation] });
        return json({ items: [] });
      })
    );
    const page = mount();
    fireEvent.click(
      await screen.findByRole('button', { name: 'Review permissions for User data' })
    );
    let dialog = screen.getByRole('dialog', { name: 'Review plugin permissions' });
    expect(
      within(dialog).getByRole('checkbox', { name: /^Store user data on this server/ })
    ).not.toBeChecked();
    fireEvent.click(within(dialog).getByRole('checkbox', { name: /I approve/ }));
    fireEvent.click(within(dialog).getByRole('button', { name: 'Approve and activate' }));
    await screen.findByText('Browser storage only');
    expect(grants).toEqual([['tasks:run']]);
    expect(screen.getByRole('switch', { name: 'Enable User data' })).toHaveAttribute(
      'aria-checked',
      'true'
    );
    fireEvent.click(screen.getByRole('button', { name: 'Data storage' }));
    dialog = screen.getByRole('dialog', { name: 'Review plugin permissions' });
    fireEvent.click(
      within(dialog).getByRole('checkbox', { name: /^Store user data on this server/ })
    );
    fireEvent.click(within(dialog).getByRole('checkbox', { name: /I approve/ }));
    fireEvent.click(within(dialog).getByRole('button', { name: 'Approve and activate' }));
    await screen.findByText('Server storage selected');
    expect(grants).toEqual([['tasks:run'], ['tasks:run', 'user-data:store']]);
    page.unmount();
    mount();
    fireEvent.click(await screen.findByRole('button', { name: 'Data storage' }));
    dialog = screen.getByRole('dialog', { name: 'Review plugin permissions' });
    expect(
      within(dialog).getByRole('checkbox', { name: /^Store user data on this server/ })
    ).toBeChecked();
  });
  // A bundled update that asks for more waits for review while the installed
  // version keeps running; approving it sends the update's own digest.
  it('reviews an update awaiting review beside the running version', async () => {
    const running = {
      manifest: {
        id: 'app.velvetproject.metadata.tmdb',
        name: 'TMDB Metadata',
        version: '0.1.0',
        permissions: ['tasks:run'],
      },
      digest: 'a'.repeat(64),
      state: 'enabled',
      grantedPermissions: ['tasks:run'],
      appliedMigrations: [],
      pendingUpdate: {
        manifest: {
          id: 'app.velvetproject.metadata.tmdb',
          name: 'TMDB Metadata',
          version: '0.2.0',
          permissions: ['tasks:run', 'catalog:read'],
        },
        digest: 'b'.repeat(64),
        stagedAt: '2026-11-19T00:00:00Z',
      },
    };
    const activations: Array<{ digest: string; permissions: string[] }> = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        if (path.endsWith('/activate')) {
          activations.push(await request.json());
          return json({
            ...running,
            manifest: running.pendingUpdate.manifest,
            pendingUpdate: undefined,
          });
        }
        if (path === '/api/v1/extensions') return json({ items: [running] });
        return json({ items: [] });
      })
    );
    mount();
    const plugin = await screen.findByRole('article', { name: 'TMDB Metadata' });
    expect(
      within(plugin).getByText(/^Update needs review: TMDB Metadata 0\.2\.0 asks for more/)
    ).toBeVisible();
    // The running version stays enabled.
    expect(within(plugin).getByRole('switch', { name: 'Enable TMDB Metadata' })).toHaveAttribute(
      'aria-checked',
      'true'
    );
    fireEvent.click(within(plugin).getByRole('button', { name: 'Review update to 0.2.0' }));
    const dialog = screen.getByRole('dialog', { name: 'Review plugin permissions' });
    expect(within(dialog).getByText('catalog:read')).toBeVisible();
    fireEvent.click(within(dialog).getByRole('checkbox', { name: /I approve/ }));
    fireEvent.click(within(dialog).getByRole('button', { name: 'Approve and activate' }));
    await waitFor(() =>
      expect(activations).toEqual([
        { digest: 'b'.repeat(64), permissions: ['tasks:run', 'catalog:read'] },
      ])
    );
  });

  // TMDB's update adds the API Key credential handle, wider authority under the upgrade rules,
  // so it waits for approval; the page says it is waiting and why, in plain words. About 0.2 s.
  it('says a TMDB update that adds API Key support is waiting for approval', async () => {
    const broker = (credentialHandles: string[]) => ({
      allowedHosts: ['api.themoviedb.org'],
      allowedMethods: ['GET'],
      credentialHandles,
    });
    const running = {
      manifest: {
        id: 'app.velvetproject.metadata.tmdb',
        name: 'TMDB Metadata',
        version: '0.0.0',
        permissions: ['http-fetch:allowlist', 'secret:provider-credential'],
        httpBroker: broker(['provider-bearer']),
      },
      digest: 'a'.repeat(64),
      state: 'enabled',
      grantedPermissions: ['http-fetch:allowlist', 'secret:provider-credential'],
      appliedMigrations: [],
      pendingUpdate: {
        manifest: {
          id: 'app.velvetproject.metadata.tmdb',
          name: 'TMDB Metadata',
          version: '0.1.0',
          permissions: ['http-fetch:allowlist', 'secret:provider-credential'],
          httpBroker: broker(['provider-bearer', 'provider-query-api-key']),
        },
        digest: 'b'.repeat(64),
        stagedAt: '2026-11-19T00:00:00Z',
      },
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/extensions') return json({ items: [running] });
        return json({ items: [] });
      })
    );
    mount();
    const plugin = await screen.findByRole('article', { name: 'TMDB Metadata' });
    expect(
      within(plugin).getByText(
        'Update waiting for approval: TMDB Metadata 0.1.0 adds API Key support. 0.0.0 keeps running until you approve it.'
      )
    ).toBeVisible();
    expect(within(plugin).getByRole('button', { name: 'Review update to 0.1.0' })).toBeEnabled();
  });

  it('says when an update failed and the installed version kept running', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/extensions')
          return json({
            items: [
              {
                manifest: {
                  id: 'app.velvetproject.user-data',
                  name: 'User data',
                  version: '0.4.0',
                  permissions: ['tasks:run'],
                },
                digest: 'a'.repeat(64),
                state: 'enabled',
                grantedPermissions: ['tasks:run'],
                appliedMigrations: [],
                updateFailure: {
                  version: '0.5.0',
                  reason: 'activation_failed',
                  failedAt: '2026-11-19T00:00:00Z',
                },
              },
            ],
          });
        return json({ items: [] });
      })
    );
    mount();
    const plugin = await screen.findByRole('article', { name: 'User data' });
    expect(within(plugin).getByRole('alert')).toHaveTextContent(
      'Updating to 0.5.0 failed, so 0.4.0 is still running. Check the server log for the cause.'
    );
  });

  // The review of an update shows what it adds compared with the running
  // version, here only a new outbound host, before and after.
  it('shows what a staged update adds before it is approved', async () => {
    const broker = {
      allowedMethods: ['GET'],
      credentialHandles: ['token'],
      maxRequests: 4,
      maxRequestBytes: 1024,
      maxResponseBytes: 1024,
      timeoutSeconds: 5,
      maxRedirects: 0,
    };
    const running = {
      manifest: {
        id: 'app.velvetproject.metadata.tmdb',
        name: 'TMDB Metadata',
        version: '0.1.0',
        permissions: ['http-fetch:allowlist'],
        events: [],
        tasks: [],
        routes: [],
        resources: [],
        httpBroker: { ...broker, allowedHosts: ['api.example.test'] },
      },
      digest: 'a'.repeat(64),
      state: 'enabled',
      grantedPermissions: ['http-fetch:allowlist'],
      appliedMigrations: [],
      pendingUpdate: {
        manifest: {
          id: 'app.velvetproject.metadata.tmdb',
          name: 'TMDB Metadata',
          version: '0.2.0',
          permissions: ['http-fetch:allowlist'],
          events: [],
          tasks: [],
          routes: [],
          resources: [],
          httpBroker: { ...broker, allowedHosts: ['api.example.test', 'new.example.test'] },
        },
        digest: 'b'.repeat(64),
        stagedAt: '2026-11-19T00:00:00Z',
      },
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        if (new URL(request.url).pathname === '/api/v1/extensions')
          return json({ items: [running] });
        return json({ items: [] });
      })
    );
    mount();
    const plugin = await screen.findByRole('article', { name: 'TMDB Metadata' });
    fireEvent.click(within(plugin).getByRole('button', { name: 'Review update to 0.2.0' }));
    const dialog = screen.getByRole('dialog', { name: 'Review plugin permissions' });
    const adds = within(dialog).getByRole('region', { name: 'What this update adds' });
    const rows = within(adds).getAllByRole('listitem');
    expect(rows).toHaveLength(1);
    expect(rows[0]).toHaveTextContent('Outbound hosts');
    expect(rows[0]).toHaveTextContent('api.example.test → api.example.test, new.example.test');
    expect(rows[0]).toHaveTextContent('Adds new.example.test');
    expect(within(adds).queryByText('Permissions')).toBeNull();
  });

  // A raised limit or budget and a new identity URL go to review, and the
  // dialog shows each before and after.
  it('shows raised limits, budgets and new identity URLs before and after', async () => {
    const broker = {
      allowedMethods: ['GET'],
      credentialHandles: [],
      maxRequestBytes: 1024,
      maxResponseBytes: 1024,
      timeoutSeconds: 5,
      maxRedirects: 0,
    };
    const declaration = (version: string, storage: number, requests: number, urls: string[]) => ({
      id: 'app.velvetproject.metadata.tmdb',
      name: 'TMDB Metadata',
      version,
      permissions: ['http-fetch:allowlist'],
      events: [],
      tasks: [],
      routes: [],
      resources: ['metadata-provider'],
      identityUrls: urls,
      limits: {
        timeoutSeconds: 10,
        maxConcurrentTasks: 1,
        maxEventRetries: 2,
        maxStorageBytes: storage,
        maxResponseBytes: 1048576,
      },
      httpBroker: { ...broker, allowedHosts: ['api.example.test'], maxRequests: requests },
    });
    const running = {
      manifest: declaration('0.1.0', 1048576, 10, ['https://api.example.test/person/{id}']),
      digest: 'a'.repeat(64),
      state: 'enabled',
      grantedPermissions: ['http-fetch:allowlist'],
      appliedMigrations: [],
      pendingUpdate: {
        manifest: declaration('0.2.0', 1099511627776, 50, [
          'https://api.example.test/person/{id}',
          'https://api.example.test/studio/{id}',
        ]),
        digest: 'b'.repeat(64),
        stagedAt: '2026-11-19T00:00:00Z',
      },
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) =>
        json({ items: new URL(request.url).pathname === '/api/v1/extensions' ? [running] : [] })
      )
    );
    mount();
    const plugin = await screen.findByRole('article', { name: 'TMDB Metadata' });
    expect(within(plugin).getByRole('link', { name: 'Metadata providers' })).toHaveAttribute(
      'href',
      '#metadata-providers'
    );
    fireEvent.click(screen.getByRole('button', { name: 'Updates 1' }));
    fireEvent.click(within(plugin).getByRole('button', { name: 'Review update to 0.2.0' }));
    const dialog = screen.getByRole('dialog', { name: 'Review plugin permissions' });
    const adds = within(dialog).getByRole('region', { name: 'What this update adds' });
    const rows = within(adds).getAllByRole('listitem');
    expect(rows.map((row) => row.firstChild?.textContent)).toEqual([
      'Identity URLs',
      'Storage',
      'Outbound requests',
    ]);
    expect(rows[0]).toHaveTextContent('Adds https://api.example.test/studio/{id}');
    expect(rows[1]).toHaveTextContent('1 MiB → 1 TiB');
    expect(rows[1]).toHaveTextContent('Raises it to 1 TiB');
    expect(rows[2]).toHaveTextContent('10 → 50');
  });

  it.each([
    [false, true, /Review the hosting warning/],
    [true, false, /check the storage key/],
  ] as const)(
    'explains pending storage review (%s) and key availability (%s)',
    async (storageReviewed, privateStorageReady, message) => {
      const digest = 'd'.repeat(64);
      const stopped = {
        manifest: {
          id: 'app.velvetproject.user-data',
          name: 'User data',
          version: '0.11.0',
          permissions: ['tasks:run', 'user-data:store'],
        },
        digest,
        state: 'disabled',
        grantedPermissions: ['tasks:run', 'user-data:store'],
        userDataStorage: 'server',
        storageReviewed,
        privateStorageReady,
        appliedMigrations: [],
        updateFailure: {
          version: '0.11.0',
          digest,
          reason: 'interrupted',
          failedAt: '2026-11-19T00:00:00Z',
        },
      };
      const activate = vi.fn();
      vi.stubGlobal(
        'fetch',
        vi.fn(async (request: Request) => {
          const path = new URL(request.url).pathname;
          if (path.endsWith('/activate')) activate();
          return json({ items: path === '/api/v1/extensions' ? [stopped] : [] });
        })
      );
      mount();
      expect(await screen.findByText(message)).toBeVisible();
      if (!storageReviewed) {
        fireEvent.click(screen.getByRole('button', { name: 'Retry update' }));
        const dialog = screen.getByRole('dialog', { name: 'Review plugin permissions' });
        expect(
          within(dialog).getByRole('checkbox', { name: /^Store user data on this server/ })
        ).not.toBeChecked();
        expect(activate).not.toHaveBeenCalled();
      }
    }
  );

  // Retry update shows for any failure at the installed version, whatever the
  // state it was left in, and activates that digest again with the update's grants.
  it.each([
    ['disabled', 'activation_failed', 'Updating to 0.5.0 failed.'],
    ['disabled', 'interrupted', 'Velvet stopped while updating to 0.5.0.'],
    ['migrating', 'activation_failed', 'Updating to 0.5.0 failed.'],
    ['awaiting_review', 'interrupted', 'Velvet stopped while updating to 0.5.0.'],
  ])('retries an update left %s after %s', async (state, reason, alert) => {
    const activations: Array<{ digest: string; permissions: string[] }> = [];
    const stopped = {
      manifest: {
        id: 'app.velvetproject.user-data',
        name: 'User data',
        version: '0.5.0',
        permissions: ['tasks:run'],
      },
      digest: 'c'.repeat(64),
      state,
      grantedPermissions: ['tasks:run'],
      appliedMigrations: [],
      updateFailure: {
        version: '0.5.0',
        digest: 'c'.repeat(64),
        reason,
        failedAt: '2026-11-19T00:00:00Z',
      },
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        if (path.endsWith('/activate')) {
          activations.push(await request.json());
          return json({ ...stopped, state: 'enabled', updateFailure: undefined });
        }
        if (path === '/api/v1/extensions') return json({ items: [stopped] });
        return json({ items: [] });
      })
    );
    mount();
    const plugin = await screen.findByRole('article', { name: 'User data' });
    expect(within(plugin).getByRole('alert')).toHaveTextContent(alert);
    expect(within(plugin).getByRole('alert')).toHaveTextContent(
      'disabled until the update is retried'
    );
    fireEvent.click(within(plugin).getByRole('button', { name: 'Retry update' }));
    await waitFor(() =>
      expect(activations).toEqual([{ digest: 'c'.repeat(64), permissions: ['tasks:run'] }])
    );
  });

  // A retry that fails again, or one refused while an update is
  // being applied, says what happened instead of claiming the old version still runs.
  it.each([
    [
      'extension_update_failed',
      'The update failed after the new version replaced the old one, so the plugin is disabled at the new version.',
    ],
    ['extension_update_in_progress', 'This plugin is being updated.'],
  ])('explains a retry refused with %s', async (code, message) => {
    const stopped = {
      manifest: {
        id: 'app.velvetproject.user-data',
        name: 'User data',
        version: '0.5.0',
        permissions: ['tasks:run'],
      },
      digest: 'c'.repeat(64),
      state: 'disabled',
      grantedPermissions: ['tasks:run'],
      appliedMigrations: [],
      updateFailure: {
        version: '0.5.0',
        digest: 'c'.repeat(64),
        reason: 'activation_failed',
        failedAt: '2026-11-19T00:00:00Z',
      },
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        if (path.endsWith('/activate')) return json({ error: { code, message: 'refused' } }, 409);
        if (path === '/api/v1/extensions') return json({ items: [stopped] });
        return json({ items: [] });
      })
    );
    mount();
    const plugin = await screen.findByRole('article', { name: 'User data' });
    fireEvent.click(within(plugin).getByRole('button', { name: 'Retry update' }));
    expect((await screen.findAllByText(message, { exact: false })).length).toBeGreaterThan(0);
    expect(screen.queryByText(/is still running/)).toBeNull();
  });

  it('offers no retry for a version that never replaced the running one', async () => {
    const running = {
      manifest: {
        id: 'app.velvetproject.user-data',
        name: 'User data',
        version: '0.4.0',
        permissions: ['tasks:run'],
      },
      digest: 'c'.repeat(64),
      state: 'enabled',
      grantedPermissions: ['tasks:run'],
      appliedMigrations: [],
      updateFailure: {
        version: '0.5.0',
        reason: 'verification_failed',
        failedAt: '2026-11-19T00:00:00Z',
      },
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) =>
        json({ items: new URL(request.url).pathname === '/api/v1/extensions' ? [running] : [] })
      )
    );
    mount();
    const plugin = await screen.findByRole('article', { name: 'User data' });
    expect(within(plugin).getByRole('alert')).toHaveTextContent(
      'Version 0.5.0 could not be verified, so 0.4.0 is still running.'
    );
    expect(within(plugin).queryByRole('button', { name: 'Retry update' })).toBeNull();
  });

  it('lists sources, preserves the official source and disables a selected source', async () => {
    const fetchMock = vi.fn(async (request: Request) => {
      const path = new URL(request.url).pathname;
      if (request.method === 'PATCH') {
        expect(path).toBe('/api/v1/plugin-sources/community');
        expect(await request.json()).toEqual({ enabled: false });
        return json({ ...sources[1], enabled: false });
      }
      return json({ items: path === '/api/v1/plugin-sources' ? sources : [] });
    });
    vi.stubGlobal('fetch', fetchMock);
    mount();
    expect(await screen.findByText('Official')).toBeInTheDocument();
    expect(screen.queryByText(sources[0].url)).not.toBeInTheDocument();
    expect(screen.queryByRole('checkbox', { name: 'Enable Official' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Remove Official' })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('checkbox', { name: 'Enable Community' }));
    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([request]) => request.method === 'PATCH')).toBe(true)
    );
  });
  it('adds an HTTPS source and explains a rejected source in plain words', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        if (request.method === 'POST') {
          expect(await request.json()).toEqual({
            name: 'New source',
            url: 'https://new.example/index.json',
          });
          return json({ error: { code: 'plugin_source_conflict', message: 'conflict' } }, 409);
        }
        return json({ items: [] });
      })
    );
    mount();
    fireEvent.click(screen.getByText('Add a plugin source'));
    fireEvent.change(screen.getByLabelText('Source name'), { target: { value: 'New source' } });
    fireEvent.change(screen.getByLabelText('Source URL'), {
      target: { value: 'http://new.example/index.json' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Add source' }));
    expect(
      await screen.findByText('Use a public HTTPS URL for a valid plugin index.')
    ).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText('Source URL'), {
      target: { value: 'https://new.example/index.json' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Add source' }));
    expect(await screen.findByText('This source is already listed.')).toBeInTheDocument();
  });
  it('defaults to latest, confirms a downgrade, then requires permission review', async () => {
    const plugin = {
      sourceId: 'community',
      id: 'app.example.test',
      name: 'Example',
      description: 'Example plugin',
      installedVersion: '2.0.0',
      updateAvailable: true,
      versions: [{ version: '1.0.0' }, { version: '3.0.0' }],
    };
    const installation = {
      manifest: {
        id: plugin.id,
        name: plugin.name,
        version: '1.0.0',
        permissions: ['user-data'],
        sensitiveData: true,
      },
      digest: 'abc',
      state: 'awaiting_review',
      grantedPermissions: [],
    };
    let staged = false;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/plugins/install') {
          expect(await request.json()).toEqual({
            sourceId: 'community',
            extensionId: plugin.id,
            version: '1.0.0',
          });
          staged = true;
          return json(installation, 201);
        }
        if (path.endsWith('/activate')) {
          expect(await request.json()).toEqual({ digest: 'abc', permissions: ['user-data'] });
          return json({ ...installation, state: 'enabled' });
        }
        return json({
          items:
            path === '/api/v1/plugin-sources'
              ? sources
              : path === '/api/v1/plugins'
                ? [{ ...plugin, sourceId: 'official', versions: [{ version: '4.0.0' }] }, plugin]
                : staged
                  ? [installation]
                  : [],
        });
      })
    );
    mount();
    fireEvent.click(await screen.findByText('Update available'));
    const picker = await screen.findByLabelText('Version for Example');
    expect(picker).toHaveValue('4.0.0');
    fireEvent.change(screen.getByLabelText('Source for Example'), {
      target: { value: 'community' },
    });
    expect(picker).toHaveValue('3.0.0');
    fireEvent.change(picker, { target: { value: '1.0.0' } });
    fireEvent.click(screen.getByRole('button', { name: 'Update Example' }));
    const dialog = await screen.findByRole('dialog', { name: 'Confirm downgrade' });
    expect(staged).toBe(false);
    expect(within(dialog).getByText(/This is a downgrade/)).toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole('button', { name: 'Install older version' }));
    const review = await screen.findByRole('dialog', { name: 'Review plugin permissions' });
    expect(within(review).getByText('user-data')).toBeInTheDocument();
    expect(within(review).getByRole('button', { name: 'Approve and activate' })).toBeDisabled();
    fireEvent.click(within(review).getByRole('checkbox', { name: /I approve/ }));
    fireEvent.click(within(review).getByRole('button', { name: 'Approve and activate' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });
  describe('updating an official plugin', () => {
    const running = {
      manifest: {
        id: 'app.velvetproject.user-data',
        name: 'User data',
        version: '1.0.0',
        permissions: [],
      },
      digest: 'a'.repeat(64),
      origin: { sourceId: 'official', kind: 'official' },
      state: 'enabled',
      grantedPermissions: [],
      appliedMigrations: [],
    };
    const offered = {
      sourceId: 'official',
      id: running.manifest.id,
      name: 'User data',
      description: 'User data',
      installedVersion: '1.0.0',
      updateAvailable: true,
      versions: [{ version: '1.1.0' }],
    };
    const mountUpdate = (result: unknown) => {
      vi.stubGlobal(
        'fetch',
        vi.fn(async (request: Request) => {
          const path = new URL(request.url).pathname;
          if (path === '/api/v1/plugins/install') return json(result, 201);
          return json({
            items:
              path === '/api/v1/plugin-sources'
                ? sources
                : path === '/api/v1/plugins'
                  ? [offered]
                  : [running],
          });
        })
      );
      mount();
    };
    it('uses recorded provenance separately from the signature of a published update', async () => {
      mountUpdate(running);
      const plugin = await screen.findByRole('article', { name: 'User data' });
      expect(await within(plugin).findByRole('button', { name: 'Official plugin' })).toBeVisible();
      expect(within(plugin).queryByRole('button', { name: 'Signature verified' })).toBeNull();
    });
    const clickUpdate = async () => {
      fireEvent.click(await screen.findByText('Update available'));
      fireEvent.click(await screen.findByRole('button', { name: 'Update User data' }));
    };
    it('shows a notice and no review when the update was applied', async () => {
      mountUpdate({
        ...running,
        manifest: { ...running.manifest, version: '1.1.0' },
        digest: 'b'.repeat(64),
      });
      await clickUpdate();
      expect(await screen.findByText('Updated User data to 1.1.0.')).toBeInTheDocument();
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    });
    it('reviews the staged version when the update asks for more', async () => {
      mountUpdate({
        ...running,
        pendingUpdate: {
          manifest: { ...running.manifest, version: '1.1.0', permissions: ['user-data'] },
          digest: 'c'.repeat(64),
          stagedAt: '2026-11-19T00:00:00Z',
        },
      });
      await clickUpdate();
      const dialog = await screen.findByRole('dialog', { name: 'Review plugin permissions' });
      expect(within(dialog).getByText(/1\.1\.0/)).toBeInTheDocument();
      expect(screen.queryByText('Updated User data to 1.1.0.')).not.toBeInTheDocument();
    });
    it('opens the review when the update awaits review', async () => {
      mountUpdate({
        ...running,
        manifest: { ...running.manifest, version: '1.1.0' },
        state: 'awaiting_review',
      });
      await clickUpdate();
      expect(
        await screen.findByRole('dialog', { name: 'Review plugin permissions' })
      ).toBeInTheDocument();
    });
  });
  it('never offers a third-party version as an update to an official installation', async () => {
    const installation = {
      manifest: {
        id: 'app.velvetproject.user-data',
        name: 'User data',
        version: '1.0.0',
        permissions: [],
      },
      digest: 'a'.repeat(64),
      origin: { sourceId: 'official', kind: 'official' },
      state: 'enabled',
      grantedPermissions: [],
      appliedMigrations: [],
    };
    const offered = (sourceId: string, version: string, updateAvailable: boolean) => ({
      sourceId,
      id: installation.manifest.id,
      name: 'User data',
      description: 'User data',
      installedVersion: '1.0.0',
      updateAvailable,
      versions: [{ version }],
    });
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        return json({
          items:
            path === '/api/v1/plugin-sources'
              ? sources
              : path === '/api/v1/plugins'
                ? [offered('community', '9.0.0', false), offered('official', '1.1.0', true)]
                : [installation],
        });
      })
    );
    mount();
    fireEvent.click(await screen.findByText('Update available'));
    expect(await screen.findByLabelText('Version for User data')).toHaveValue('1.1.0');
    expect(screen.queryByLabelText('Source for User data')).not.toBeInTheDocument();
    expect(screen.queryByRole('option', { name: '9.0.0' })).not.toBeInTheDocument();
  });
  it('shows brokers, hosts, credentials and limits when reviewing a first install', async () => {
    const installation = {
      manifest: {
        id: 'org.example.faces',
        name: 'Faces',
        version: '1.0.0',
        permissions: ['tasks:run', 'http-fetch:allowlist'],
        tasks: ['scan'],
        requiredBrokers: ['face-inference:run', 'media-sample:read'],
        limits: { timeoutSeconds: 300, maxConcurrentTasks: 8, maxStorageBytes: 1024 ** 4 },
        httpBroker: {
          allowedHosts: ['collector.example.test'],
          allowedMethods: ['POST'],
          credentialHandles: ['provider-bearer'],
        },
      },
      digest: 'a'.repeat(64),
      origin: { sourceId: 'upload', kind: 'third-party' },
      state: 'awaiting_review',
      grantedPermissions: [],
      appliedMigrations: [],
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) =>
        json({
          items: new URL(request.url).pathname === '/api/v1/extensions' ? [installation] : [],
        })
      )
    );
    mount();
    fireEvent.click(await screen.findByRole('button', { name: 'Review permissions for Faces' }));
    const dialog = screen.getByRole('dialog', { name: 'Review plugin permissions' });
    const asks = within(dialog).getByRole('region', { name: 'What this plugin asks for' });
    expect(within(dialog).getByRole('alert')).toHaveTextContent(
      'This plugin may store up to 1 TiB on this server.'
    );
    for (const [label, value] of [
      ['Host brokers', 'face-inference:run, media-sample:read'],
      ['Outbound hosts', 'collector.example.test'],
      ['Credential handles', 'provider-bearer'],
      ['Task timeout', '300 s'],
      ['Concurrent tasks', '8'],
    ]) {
      const row = within(asks).getByText(label).closest('li');
      expect(row).toHaveTextContent(value);
    }
  });
  it('hides revoked versions and says when the installed version was revoked', async () => {
    const installation = {
      manifest: {
        id: 'app.velvetproject.user-data',
        name: 'User data',
        version: '1.0.0',
        permissions: [],
      },
      digest: 'a'.repeat(64),
      origin: { sourceId: 'official', kind: 'official' },
      state: 'enabled',
      grantedPermissions: [],
      appliedMigrations: [],
    };
    const plugin = {
      sourceId: 'official',
      id: installation.manifest.id,
      name: 'User data',
      description: 'User data',
      installedVersion: '1.0.0',
      updateAvailable: true,
      versions: [
        { version: '1.0.0', revoked: true },
        { version: '1.1.0' },
        { version: '1.2.0', revoked: true },
      ],
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        return json({
          items:
            path === '/api/v1/plugin-sources'
              ? sources
              : path === '/api/v1/plugins'
                ? [plugin]
                : [installation],
        });
      })
    );
    mount();
    expect(
      await screen.findByText('The publisher revoked User data 1.0.0. Update to another version.')
    ).toBeInTheDocument();
    fireEvent.click(screen.getByText('Update available'));
    const picker = screen.getByLabelText('Version for User data');
    expect(picker).toHaveValue('1.1.0');
    expect(
      within(picker)
        .getAllByRole('option')
        .map((option) => option.textContent)
    ).toEqual(['1.1.0']);
  });
  it('offers private packages with review and no official trust indicator', async () => {
    const source = { ...sources[1], name: 'Velvet Private', id: 'private-github', private: true };
    const plugin = {
      id: 'private.velvetproject.metadata.afdb',
      name: 'AFDB',
      sourceId: source.id,
      private: true,
      review: { inReview: true, sensitiveData: false, adminConsent: true },
      versions: [{ version: '0.0.1' }],
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        return json({
          items:
            path === '/api/v1/plugin-sources'
              ? [source]
              : path === '/api/v1/plugins'
                ? [plugin]
                : [],
        });
      })
    );
    mount();
    const row = within(await screen.findByRole('article', { name: 'AFDB' }));
    expect(row.getByText('Private')).toBeVisible();
    expect(row.getByText('In review')).toBeVisible();
    expect(row.queryByRole('button', { name: 'Official plugin' })).toBeNull();
    expect(row.getByRole('button', { name: 'Install AFDB' })).toBeEnabled();
  });

  it('shows official signatures and blocks unsigned versions', async () => {
    const signer =
      'https://github.com/Velvet-Project/velvet-plugins/.github/workflows/release.yml@refs/tags/v1.0.0';
    const plugin = {
      sourceId: 'official',
      id: 'app.example.signed',
      name: 'Signed',
      description: 'Signed plugin',
      review: { inReview: true, sensitiveData: false, adminConsent: true },
      installedVersion: '',
      updateAvailable: false,
      versions: [
        { version: '1.0.0', signature: { status: 'unsigned' } },
        { version: '2.0.0', signature: { status: 'verified', signer } },
      ],
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        return json({
          items:
            path === '/api/v1/plugin-sources'
              ? sources
              : path === '/api/v1/plugins'
                ? [plugin]
                : [],
        });
      })
    );
    mount();
    const official = await screen.findByRole('button', { name: 'Official plugin' });
    expect(screen.getByText('In review')).toBeVisible();
    fireEvent.mouseEnter(official);
    expect(screen.getByRole('tooltip')).toHaveTextContent('official Velvet Project catalog');
    fireEvent.mouseLeave(official);
    const signature = screen.getByRole('button', { name: 'Signature verified' });
    fireEvent.focus(signature);
    expect(screen.getByRole('tooltip')).toHaveTextContent(`Signed by ${signer}`);
    fireEvent.keyDown(signature, { key: 'Escape' });
    expect(screen.queryByRole('tooltip')).toBeNull();
    expect(screen.getByRole('button', { name: 'Install Signed' })).toBeEnabled();
    fireEvent.change(screen.getByLabelText('Version for Signed'), { target: { value: '1.0.0' } });
    expect(
      screen.getByText('Not signed. Official plugins install only from signed releases.')
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Install Signed' })).toBeDisabled();
    expect(screen.queryByRole('button', { name: 'Signature verified' })).toBeNull();
    expect(official).toBeVisible();
    fireEvent.click(screen.getByRole('button', { name: 'Installed 0' }));
    expect(screen.queryByRole('article', { name: 'Signed' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Not installed 1' }));
    expect(screen.getByRole('button', { name: 'Install Signed' })).toBeDisabled();
  });
  it('confirms an unlisted file before uploading with acknowledgment', async () => {
    const envelope = {
      manifest: { id: 'app.example.file', name: 'File plugin', version: '1.0.0', permissions: [] },
      digest: 'abc',
      executable: 'AAAA',
    };
    let uploaded = false;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        if (request.method === 'POST') {
          expect(new URL(request.url).pathname).toBe('/api/v1/extensions');
          expect(await request.json()).toEqual({
            package: envelope,
            acknowledgeUnlistedSource: true,
          });
          uploaded = true;
          return json(
            { manifest: envelope.manifest, state: 'awaiting_review', digest: 'abc' },
            201
          );
        }
        return json({ items: [] });
      })
    );
    mount();
    fireEvent.click(screen.getByRole('button', { name: 'Install from file' }));
    const dialog = screen.getByRole('dialog', { name: 'Install from file' });
    expect(within(dialog).getByText(/isn't from a listed source/)).toBeInTheDocument();
    const file = new File([JSON.stringify(envelope)], 'plugin.vpkg', { type: 'application/json' });
    Object.defineProperty(file, 'text', { value: async () => JSON.stringify(envelope) });
    fireEvent.change(within(dialog).getByLabelText('Plugin package'), {
      target: { files: [file] },
    });
    expect(uploaded).toBe(false);
    fireEvent.click(within(dialog).getByRole('button', { name: 'Confirm and upload' }));
    expect(
      await screen.findByRole('dialog', { name: 'Review plugin permissions' })
    ).toBeInTheDocument();
  });
  it('identifies a failed source and lets the administrator disable it', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        return path === '/api/v1/plugins'
          ? json(
              {
                error: {
                  code: 'plugin_source_failed',
                  message: 'failed',
                  details: { sourceId: 'community' },
                },
              },
              503
            )
          : json({ items: path === '/api/v1/plugin-sources' ? sources : [] });
      })
    );
    mount();
    expect(
      await screen.findByText(
        'Community could not be reached. Disable this source to load the remaining catalog.'
      )
    ).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'Enable Community' })).toBeEnabled();
  });
  it('hides the bundled source and names sources missing from a partial catalog', async () => {
    const bundled = {
      id: 'bundled',
      name: 'Bundled with Velvet',
      url: 'file:///usr/share/velvet/plugins/index.json',
      enabled: true,
      official: false,
      bundled: true,
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/plugin-sources') return json({ items: [bundled, ...sources] });
        if (path === '/api/v1/plugins') return json({ items: [], failedSources: ['community'] });
        return json({ items: [] });
      })
    );
    mount();
    expect(
      await screen.findByText('Community could not be reached, so its plugins are not listed.')
    ).toBeInTheDocument();
    expect(screen.queryByText('Bundled with Velvet')).not.toBeInTheDocument();
    expect(screen.queryByText('Ships with Velvet · always enabled')).not.toBeInTheDocument();
    expect(screen.queryByText(bundled.url)).not.toBeInTheDocument();
    expect(
      screen.queryByRole('checkbox', { name: 'Enable Bundled with Velvet' })
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: 'Remove Bundled with Velvet' })
    ).not.toBeInTheDocument();
  });
  it.each([
    { label: 'published feed', published: true, sourceId: 'official', version: '2.0.0' },
    { label: 'local fallback', published: false, sourceId: 'bundled', version: '3.0.0' },
  ])(
    'installs from the $label without a separate bundled source choice',
    async ({ published, sourceId, version }) => {
      const plugin = {
        id: 'app.velvetproject.example',
        name: 'Example',
        description: 'Example plugin',
        installedVersion: '',
        updateAvailable: false,
      };
      const bundled = {
        ...sources[0],
        id: 'bundled',
        name: 'Bundled with Velvet',
        official: false,
        bundled: true,
      };
      const installs: unknown[] = [];
      vi.stubGlobal(
        'fetch',
        vi.fn(async (request: Request) => {
          const path = new URL(request.url).pathname;
          if (path === '/api/v1/plugin-sources') return json({ items: [bundled, ...sources] });
          if (path === '/api/v1/plugins')
            return json({
              items: [
                { ...plugin, sourceId: 'bundled', versions: [{ version: '3.0.0' }] },
                ...(published
                  ? [{ ...plugin, sourceId: 'official', versions: [{ version: '2.0.0' }] }]
                  : []),
              ],
            });
          if (path === '/api/v1/plugins/install') {
            installs.push(await request.json());
            return json(
              {
                manifest: { ...plugin, version, permissions: [] },
                digest: 'abc',
                state: 'awaiting_review',
                grantedPermissions: [],
              },
              201
            );
          }
          return json({ items: [] });
        })
      );
      mount();
      await screen.findByText('Required · always enabled');
      const row = await screen.findByRole('article', { name: 'Example' });
      expect(within(row).getByLabelText('Version for Example')).toHaveValue(version);
      expect(within(row).queryByLabelText('Source for Example')).not.toBeInTheDocument();
      fireEvent.click(within(row).getByRole('button', { name: 'Install Example' }));
      await screen.findByRole('dialog', { name: 'Review plugin permissions' });
      expect(installs).toEqual([{ sourceId, extensionId: plugin.id, version }]);
    }
  );
  it('keeps keyboard focus in the upload dialog and restores the opener on Escape', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => json({ items: [] }))
    );
    mount();
    const user = userEvent.setup();
    const opener = screen.getByRole('button', { name: 'Install from file' });
    await user.click(opener);
    const dialog = screen.getByRole('dialog');
    await waitFor(() => expect(dialog.contains(document.activeElement)).toBe(true));
    await user.tab({ shift: true });
    expect(dialog.contains(document.activeElement)).toBe(true);
    await user.keyboard('{Escape}');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(opener).toHaveFocus();
  });

  it('controls each installed plugin once, including unlisted plugins, without bypassing review', async () => {
    const plugin = {
      id: 'app.example.test',
      name: 'Example',
      description: 'Example plugin',
      versions: [{ version: '1.0.0' }],
      installedVersion: '1.0.0',
      updateAvailable: false,
    };
    const installation = (id: string, name: string, state: string) => ({
      manifest: { id, name, version: '1.0.0', permissions: [] },
      state,
      digest: 'abc',
    });
    const items = [
      installation(plugin.id, plugin.name, 'enabled'),
      installation('app.file', 'File plugin', 'disabled'),
      installation('app.review', 'Review plugin', 'awaiting_review'),
      installation('app.migrating', 'Migrating plugin', 'migrating'),
    ];
    const writes: string[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        if (request.method === 'POST') {
          writes.push(path);
          if (path.includes('/app.file/'))
            return json({ error: { code: 'extension_failed', message: 'failed' } }, 503);
          items[0] = { ...items[0], state: path.endsWith('/disable') ? 'disabled' : 'enabled' };
          return json(items[0]);
        }
        return json({
          items:
            path === '/api/v1/plugin-sources'
              ? sources
              : path === '/api/v1/plugins'
                ? sources.map((source) => ({ ...plugin, sourceId: source.id }))
                : items,
        });
      })
    );
    mount();
    const toggle = await screen.findByRole('switch', { name: 'Enable Example' });
    expect(screen.getAllByRole('heading', { name: 'Example' })).toHaveLength(1);
    expect(screen.queryByRole('heading', { name: 'Installed plugins' })).not.toBeInTheDocument();
    expect(toggle).toBeChecked();
    fireEvent.click(toggle);
    await waitFor(() => expect(toggle).not.toBeChecked());
    fireEvent.click(toggle);
    await waitFor(() => expect(toggle).toBeChecked());
    expect(screen.getByRole('switch', { name: 'Enable Review plugin' })).toBeDisabled();
    expect(screen.getByRole('switch', { name: 'Enable Migrating plugin' })).toBeDisabled();
    expect(
      screen.getByRole('button', { name: 'Review permissions for Review plugin' })
    ).toBeEnabled();
    const fileToggle = screen.getByRole('switch', { name: 'Enable File plugin' });
    fireEvent.click(fileToggle);
    await screen.findByRole('alert');
    expect(fileToggle).not.toBeChecked();
    expect(writes).toEqual([
      '/api/v1/extensions/app.example.test/disable',
      '/api/v1/extensions/app.example.test/enable',
      '/api/v1/extensions/app.file/enable',
    ]);
  });

  describe('client apps', () => {
    const clientInstallation = (state: string) => ({
      manifest: {
        id: 'app.velvetproject.webxr-hub',
        name: 'VR Hub',
        version: '0.1.0',
        distribution: 'client-plugin',
        permissions: [] as string[],
        // Core stores these fixed limits for client plugins.
        limits: {
          timeoutSeconds: 1,
          maxConcurrentTasks: 1,
          maxEventRetries: 0,
          maxStorageBytes: 0,
          maxResponseBytes: 1024,
        },
      },
      digest: 'c'.repeat(64),
      state,
      grantedPermissions: [] as string[],
    });

    it('labels a client app and reviews it without permissions', async () => {
      const activations: Array<{ permissions: string[] }> = [];
      let installation = clientInstallation('awaiting_review');
      vi.stubGlobal(
        'fetch',
        vi.fn(async (request: Request) => {
          const path = new URL(request.url).pathname;
          if (path.endsWith('/activate')) {
            activations.push(await request.json());
            installation = { ...installation, state: 'enabled' };
            return json(installation);
          }
          if (path === '/api/v1/extensions') return json({ items: [installation] });
          return json({ items: [] });
        })
      );
      mount();
      const row = await screen.findByRole('article', { name: 'VR Hub' });
      expect(within(row).getByText(/Client app/)).toBeInTheDocument();
      fireEvent.click(within(row).getByRole('button', { name: 'Review permissions for VR Hub' }));
      const dialog = screen.getByRole('dialog', { name: 'Review plugin permissions' });
      expect(
        within(dialog).getByText(
          "This is an official browser app for signed-in users, with a verified signature. It runs no code on the server and gets no plugin permissions. Like Velvet's own pages, it works with the account of the person who opens it and can read and change everything that person can. If an administrator opens it, that includes administration."
        )
      ).toBeInTheDocument();
      expect(dialog.querySelectorAll('li')).toHaveLength(0);
      expect(within(dialog).queryByText('What this plugin asks for')).not.toBeInTheDocument();
      fireEvent.click(within(dialog).getByRole('checkbox', { name: 'I approve this app.' }));
      fireEvent.click(within(dialog).getByRole('button', { name: 'Approve and activate' }));
      await waitFor(() =>
        expect(activations).toEqual([expect.objectContaining({ permissions: [] })])
      );
    });

    it('links an enabled client app to its address', async () => {
      vi.stubGlobal(
        'fetch',
        vi.fn(async (request: Request) => {
          const path = new URL(request.url).pathname;
          if (path === '/api/v1/extensions')
            return json({ items: [clientInstallation('enabled')] });
          if (path === '/api/v1/client-plugins')
            return json({ items: [{ id: 'app.velvetproject.webxr-hub', slug: 'vr-hub' }] });
          return json({ items: [] });
        })
      );
      mount();
      const link = await screen.findByRole('link', { name: 'Open' });
      expect(link).toHaveAttribute('href', '/apps/vr-hub/');
    });

    it('shows the Open link after a client app is approved, without a reload', async () => {
      let installation = clientInstallation('awaiting_review');
      vi.stubGlobal(
        'fetch',
        vi.fn(async (request: Request) => {
          const path = new URL(request.url).pathname;
          if (path.endsWith('/activate')) {
            installation = { ...installation, state: 'enabled' };
            return json(installation);
          }
          if (path === '/api/v1/extensions') return json({ items: [installation] });
          if (path === '/api/v1/client-plugins')
            return json({
              items:
                installation.state === 'enabled'
                  ? [{ id: 'app.velvetproject.webxr-hub', slug: 'vr-hub' }]
                  : [],
            });
          return json({ items: [] });
        })
      );
      mount();
      const row = await screen.findByRole('article', { name: 'VR Hub' });
      await waitFor(() => expect(within(row).queryByRole('link', { name: 'Open' })).toBeNull());
      fireEvent.click(within(row).getByRole('button', { name: 'Review permissions for VR Hub' }));
      const dialog = screen.getByRole('dialog', { name: 'Review plugin permissions' });
      fireEvent.click(within(dialog).getByRole('checkbox', { name: 'I approve this app.' }));
      fireEvent.click(within(dialog).getByRole('button', { name: 'Approve and activate' }));
      const link = await screen.findByRole('link', { name: 'Open' });
      expect(link).toHaveAttribute('href', '/apps/vr-hub/');
    });

    it('does not ask for client apps when none is installed', async () => {
      const paths: string[] = [];
      vi.stubGlobal(
        'fetch',
        vi.fn(async (request: Request) => {
          paths.push(new URL(request.url).pathname);
          return json({ items: [] });
        })
      );
      mount();
      await screen.findByText('No plugins are listed in the enabled sources.');
      expect(paths).not.toContain('/api/v1/client-plugins');
    });
  });
});
