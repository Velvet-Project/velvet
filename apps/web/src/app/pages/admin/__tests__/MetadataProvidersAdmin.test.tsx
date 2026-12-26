import React from 'react';
import { i18n } from '@lingui/core';
import { I18nProvider } from '@lingui/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import MetadataProvidersAdmin from '../MetadataProvidersAdmin';

// The lookup backlog section has its own test (MetadataLookupBacklog.test.tsx).
vi.mock('../MetadataLookupBacklog', () => ({ default: () => null, ConnectionStatus: () => null }));
// The plugin connection form has its own test (PluginConnectionSetup.test.tsx).
vi.mock('../PluginConnectionSetup', () => ({ default: () => null }));

const renderPage = () => {
  if (!i18n.locale) {
    i18n.load('en', {});
    i18n.activate('en');
  }
  return render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <I18nProvider i18n={i18n}>
        <MetadataProvidersAdmin />
      </I18nProvider>
    </QueryClientProvider>
  );
};

const provider = {
  id: 'provider-1',
  libraryId: 'library-1',
  key: 'stashdb',
  name: 'StashDB',
  version: 'stash-box-v1',
  adapter: 'plugin',
  pluginId: 'app.velvetproject.metadata.stashbox',
  plugin: {
    id: 'app.velvetproject.metadata.stashbox',
    state: 'ready',
    version: '0.0.0',
    contracts: ['metadata-provider.v1', 'metadata-provider.v2'],
    providerEndpointHosts: false,
  },
  contentProfile: 'adult',
  endpoint: 'https://stashdb.org/graphql',
  allowedFields: ['external_alias'],
  imageHosts: [],
  hostGrants: [],
  enabled: true,
  outboundEnabled: true,
  includeDrafts: false,
  includeFingerprints: false,
  secretConfigured: true,
  timeoutMs: 5000,
  maxRetries: 0,
  maxResultBytes: 65536,
  requestBudget: 25,
  autoGalleryPull: false,
  refreshIntervalHours: 24,
  retentionPolicy: 'permanent',
  termsAcceptedAt: null,
  attribution: 'Metadata supplied by StashDB.',
  createdAt: 'now',
  updatedAt: 'now',
};

describe('MetadataProvidersAdmin', () => {
  afterEach(() => vi.unstubAllGlobals());

  it.each([
    {
      key: 'stashdb',
      name: 'StashDB',
      endpoint: 'https://stashdb.org/graphql',
      result: 'Connection works',
      apiKey: 'saved-test-key',
      reads: 2,
    },
    {
      key: 'javdb',
      name: 'JavDB',
      endpoint: 'https://javdb.com',
      result: 'Plugin ready',
      apiKey: 'public',
      reads: 0,
    },
    {
      key: 'babepedia',
      name: 'Babepedia',
      endpoint: 'https://www.babepedia.com',
      result: 'Plugin ready',
      apiKey: 'public',
      reads: 0,
    },
  ])(
    'tests $name beside Edit without showing endpoint details or saving settings',
    async (example) => {
      const connected = {
        ...provider,
        key: example.key,
        name: example.name,
        endpoint: example.endpoint,
      };
      let finishTest: (response: Response) => void = () => undefined;
      const checks: Array<{ path: string; body: unknown }> = [];
      const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
        const request = input instanceof Request ? input : new Request(String(input));
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/libraries')
          return new Response(JSON.stringify({ items: [{ id: 'library-1', name: 'Main' }] }));
        if (path.endsWith('/credential/reveal'))
          return new Response(JSON.stringify({ apiKey: 'saved-test-key' }));
        if (path.endsWith('/setup/test')) {
          checks.push({ path, body: await request.json() });
          return new Promise<Response>((resolve) => {
            finishTest = resolve;
          });
        }
        return new Response(JSON.stringify({ items: [connected] }));
      });
      vi.stubGlobal('fetch', fetchMock);
      renderPage();
      const row = (await screen.findByText(example.name)).closest('li') as HTMLElement;
      expect(within(row).queryByText(example.endpoint)).toBeNull();
      expect(within(row).queryByRole('list', { name: 'Hosts the plugin may reach' })).toBeNull();
      const test = within(row).getByRole('button', { name: `Test ${example.name}` });
      expect(within(row).getByRole('button', { name: `Edit ${example.name}` })).toBeTruthy();
      fireEvent.click(test);
      await waitFor(() => expect(checks).toHaveLength(1));
      expect(test).toBeDisabled();
      expect(within(row).getByText('Testing…')).toBeTruthy();
      expect(checks[0]).toEqual({
        path: '/api/v1/libraries/library-1/metadata/providers/setup/test',
        body: expect.objectContaining({
          provider: example.key,
          apiKey: example.apiKey,
          endpoint: example.endpoint,
        }),
      });
      finishTest(new Response(JSON.stringify({ valid: true })));
      expect(await within(row).findByText(example.result)).toBeTruthy();
      expect(screen.queryByDisplayValue('saved-test-key')).toBeNull();
      fireEvent.click(test);
      await waitFor(() => expect(checks).toHaveLength(2));
      finishTest(
        new Response(
          JSON.stringify({ error: { code: 'metadata_credential_rejected', message: 'rejected' } }),
          { status: 422 }
        )
      );
      expect(await within(row).findByRole('alert')).toHaveTextContent(
        'Connection test failed. Check the settings in Edit.'
      );
      expect(within(row).queryByText(example.result)).toBeNull();
      expect(
        fetchMock.mock.calls.filter(([input]) => {
          const request = input instanceof Request ? input : new Request(String(input));
          return new URL(request.url).pathname.endsWith('/credential/reveal');
        })
      ).toHaveLength(example.reads);
      expect(
        fetchMock.mock.calls.some(([input]) => {
          const request = input instanceof Request ? input : new Request(String(input));
          return (
            request.method === 'POST' &&
            new URL(request.url).pathname.endsWith('/metadata/providers/setup')
          );
        })
      ).toBe(false);
    }
  );

  it('marks a plugin-backed provider that needs its plugin', async () => {
    const pluginProvider = {
      ...provider,
      id: 'provider-2',
      key: 'timestamp_trade',
      name: 'timestamp.trade',
      adapter: 'plugin',
      pluginId: 'app.velvetproject.metadata.timestamp-trade',
      plugin: {
        id: 'app.velvetproject.metadata.timestamp-trade',
        state: 'not_installed',
        version: null,
      },
      endpoint: 'https://timestamp.trade',
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const path = input instanceof Request ? new URL(input.url).pathname : String(input);
        if (path === '/api/v1/libraries') {
          return new Response(
            JSON.stringify({
              items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
              nextCursor: null,
            })
          );
        }
        return new Response(JSON.stringify({ items: [provider, pluginProvider] }));
      })
    );

    renderPage();
    const item = (await screen.findByText('timestamp.trade')).closest('li');
    expect(item).toBeTruthy();
    expect(
      within(item as HTMLElement).getByText(
        'Needs plugin app.velvetproject.metadata.timestamp-trade: install it from Plugins.'
      )
    ).toBeTruthy();
    const ready = screen.getByText('StashDB').closest('li') as HTMLElement;
    expect(within(ready).queryByText(/Needs plugin/)).toBeNull();
  });

  // A provider whose plugin is not ready names the
  // scene covers it holds and the exact fix for the plugin's state.
  it.each([
    [
      'not_installed',
      'reinstall_plugin_or_turn_off_provider',
      'timestamp.trade holds 3 scene covers until its plugin is ready. Reinstall the plugin, or turn timestamp.trade off to release them.',
    ],
    [
      'disabled',
      'enable_plugin',
      'timestamp.trade holds 3 scene covers until its plugin is ready. Enable the plugin. Turning timestamp.trade off also releases them.',
    ],
    [
      'incompatible',
      'grant_http_fetch_or_update_plugin',
      'timestamp.trade holds 3 scene covers until its plugin is ready. Grant the plugin http.fetch, or update or replace it. Turning timestamp.trade off also releases them.',
    ],
  ])('names the scene covers a %s plugin holds and its fix', async (state, code, text) => {
    const pluginProvider = {
      ...provider,
      id: 'provider-2',
      key: 'timestamp_trade',
      name: 'timestamp.trade',
      adapter: 'plugin',
      pluginId: 'app.velvetproject.metadata.timestamp-trade',
      plugin: {
        id: 'app.velvetproject.metadata.timestamp-trade',
        state,
        version: null,
        heldSceneCovers: 3,
        heldSceneCoversFix: { code, message: 'server text' },
      },
      endpoint: 'https://timestamp.trade',
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const path = input instanceof Request ? new URL(input.url).pathname : String(input);
        if (path === '/api/v1/libraries') {
          return new Response(
            JSON.stringify({
              items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
              nextCursor: null,
            })
          );
        }
        return new Response(JSON.stringify({ items: [provider, pluginProvider] }));
      })
    );

    renderPage();
    const item = (await screen.findByText('timestamp.trade')).closest('li') as HTMLElement;
    expect(within(item).getByTestId('held-scene-covers')).toHaveTextContent(text);
    const ready = screen.getByText('StashDB').closest('li') as HTMLElement;
    expect(within(ready).queryByTestId('held-scene-covers')).toBeNull();
  });

  // A provider shared by several libraries is one row,
  // and it counts the scene covers it holds in every library, not only the first one's.
  it.each([
    [undefined, 3, 3],
    [2, 3, 5],
  ])(
    'counts the covers a shared provider holds in each library (%s + %s)',
    async (first, second, total) => {
      const shared = (libraryId: string, held: number | undefined) => ({
        ...provider,
        id: `timestamp-${libraryId}`,
        libraryId,
        key: 'timestamp_trade',
        name: 'timestamp.trade',
        adapter: 'plugin',
        pluginId: 'app.velvetproject.metadata.timestamp-trade',
        endpoint: 'https://timestamp.trade',
        plugin: {
          id: 'app.velvetproject.metadata.timestamp-trade',
          state: 'not_installed',
          version: null,
          ...(held
            ? {
                heldSceneCovers: held,
                heldSceneCoversFix: { code: 'reinstall_plugin_or_turn_off_provider', message: 'm' },
              }
            : {}),
        },
      });
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: RequestInfo | URL) => {
          const path = input instanceof Request ? new URL(input.url).pathname : String(input);
          if (path === '/api/v1/libraries') {
            return new Response(
              JSON.stringify({
                items: [
                  { id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' },
                  { id: 'library-2', name: 'Archive', createdAt: 'now', updatedAt: 'now' },
                ],
                nextCursor: null,
              })
            );
          }
          const listed = path.match(/^\/api\/v1\/libraries\/([^/]+)\/metadata\/providers$/);
          if (listed) {
            const held = listed[1] === 'library-1' ? first : second;
            return new Response(JSON.stringify({ items: [shared(listed[1], held)] }));
          }
          return new Response(JSON.stringify({ items: [] }));
        })
      );

      renderPage();
      const held = await screen.findByTestId('held-scene-covers');
      expect(held).toHaveTextContent(`timestamp.trade holds ${total} scene covers`);
      expect(screen.getAllByTestId('held-scene-covers')).toHaveLength(1);
    }
  );

  it('offers the bundled plugin to a provider that moved to it', async () => {
    const migrated = {
      ...provider,
      plugin: {
        id: 'app.velvetproject.metadata.stashbox',
        state: 'not_installed',
        version: null,
        contracts: [],
        providerEndpointHosts: false,
      },
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const path = input instanceof Request ? new URL(input.url).pathname : String(input);
        if (path === '/api/v1/libraries') {
          return new Response(
            JSON.stringify({
              items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
              nextCursor: null,
            })
          );
        }
        if (path === '/api/v1/plugins') {
          return new Response(
            JSON.stringify({
              items: [
                {
                  sourceId: 'bundled',
                  id: 'app.velvetproject.metadata.stashbox',
                  name: 'stash-box Metadata',
                  description: 'stash-box metadata',
                  versions: [],
                  installedVersion: '',
                  updateAvailable: false,
                  classification: 'recommended',
                },
              ],
            })
          );
        }
        return new Response(JSON.stringify({ items: [migrated] }));
      })
    );

    renderPage();
    const item = (await screen.findByText('StashDB')).closest('li') as HTMLElement;
    expect(
      await within(item).findByText(
        'Needs plugin app.velvetproject.metadata.stashbox, which ships with Velvet: install it from Plugins.'
      )
    ).toBeTruthy();
    expect(within(item).getByRole('link', { name: 'Open Plugins' }).getAttribute('href')).toBe(
      '#plugins'
    );
  });

  it('shows provider hosts as grants and approves one for the plugin', async () => {
    const grant = (host: string, role: string, approvedBy: string | null) => ({
      host,
      role,
      approved: approvedBy !== null,
      approvedAt: approvedBy ? '2026-10-10T00:00:00Z' : null,
      approvedBy,
    });
    let current = {
      ...provider,
      id: 'provider-3',
      key: 'custom-box',
      name: 'Custom stash-box',
      adapter: 'plugin',
      pluginId: 'app.velvetproject.metadata.stashbox',
      plugin: {
        id: 'app.velvetproject.metadata.stashbox',
        state: 'ready',
        version: '0.0.0',
        contracts: ['metadata-provider.v1', 'metadata-provider.v2'],
        providerEndpointHosts: true,
      },
      endpoint: 'https://box.example.org/graphql',
      imageHosts: ['img.example.org'],
      hostGrants: [
        grant('box.example.org', 'endpoint', null),
        grant('img.example.org', 'image', 'admin'),
      ],
    };
    let approvalBody: unknown = null;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const request = input instanceof Request ? input : new Request(String(input));
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/libraries') {
          return new Response(
            JSON.stringify({
              items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
              nextCursor: null,
            })
          );
        }
        if (path.endsWith('/host-approvals') && request.method === 'PUT') {
          approvalBody = await request.json();
          current = {
            ...current,
            hostGrants: [
              grant('box.example.org', 'endpoint', 'admin'),
              grant('img.example.org', 'image', 'admin'),
            ],
          };
          return new Response(JSON.stringify(current));
        }
        return new Response(JSON.stringify({ items: [current] }));
      })
    );

    renderPage();
    const item = (await screen.findByText('Custom stash-box')).closest('li') as HTMLElement;
    fireEvent.click(within(item).getByText('Connection details'));
    const grants = within(item).getByRole('list', { name: 'Hosts the plugin may reach' });
    expect(within(grants).getByText('box.example.org')).toBeTruthy();
    expect(within(grants).getByText('Endpoint · receives the API key · not approved')).toBeTruthy();
    expect(
      within(grants).getByText('Images · never receives the API key · approved by admin')
    ).toBeTruthy();

    fireEvent.click(within(grants).getByRole('button', { name: 'Approve box.example.org' }));
    await waitFor(() =>
      expect(approvalBody).toEqual({ hosts: ['img.example.org', 'box.example.org'] })
    );
    expect(
      await within(grants).findByRole('button', { name: 'Revoke box.example.org' })
    ).toBeTruthy();
  });

  it('keeps the add-provider workflow collapsed in the connected-services list', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const path = input instanceof Request ? new URL(input.url).pathname : String(input);
        if (path === '/api/v1/libraries') {
          return new Response(
            JSON.stringify({
              items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
              nextCursor: null,
            })
          );
        }
        return new Response(JSON.stringify({ items: [provider] }));
      })
    );

    renderPage();
    await screen.findByRole('heading', { name: 'Connected services' });
    const addProvider = await screen.findByRole('button', { name: 'Add provider' });
    expect(addProvider).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByLabelText('API key')).toBeNull();

    fireEvent.click(addProvider);
    expect(addProvider).toHaveAttribute('aria-expanded', 'true');
    expect(screen.queryByRole('option', { name: 'StashDB' })).toBeNull();
    expect(screen.getByLabelText('Provider')).toHaveValue('theporndb');
    expect(screen.getByLabelText(/Endpoint/)).toHaveValue('https://theporndb.net/graphql');
    expect(screen.getByLabelText('API key')).toBeTruthy();
  });

  it('connects one provider for all libraries without asking for a library', async () => {
    let connected = false;
    let setupBody: Record<string, unknown> | null = null;
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const request = input instanceof Request ? input : new Request(String(input));
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/libraries') {
        return new Response(
          JSON.stringify({
            items: [
              { id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' },
              { id: 'library-2', name: 'Archive', createdAt: 'now', updatedAt: 'now' },
            ],
            nextCursor: null,
          })
        );
      }
      if (path.endsWith('/metadata/providers/setup/test')) {
        return new Response(JSON.stringify({ valid: true }));
      }
      if (path.endsWith('/metadata/providers/setup')) {
        setupBody = await request.clone().json();
        connected = true;
        return new Response(JSON.stringify(provider), { status: 201 });
      }
      const listed = path.match(/^\/api\/v1\/libraries\/([^/]+)\/metadata\/providers$/);
      if (listed) {
        const libraryId = listed[1];
        const row = { ...provider, id: `provider-${libraryId}`, libraryId };
        return new Response(JSON.stringify({ items: connected ? [row] : [] }));
      }
      return new Response(JSON.stringify({ items: [] }));
    });
    vi.stubGlobal('fetch', fetchMock);

    renderPage();
    await screen.findByRole('heading', { name: 'Metadata providers' });
    expect(
      await screen.findByText('Connect a service once. Velvet uses it for every library.')
    ).toBeTruthy();
    expect(screen.queryByLabelText('Library')).toBeNull();
    fireEvent.click(await screen.findByRole('button', { name: 'Add provider' }));
    expect(
      screen.getByRole('checkbox', { name: /Use local media fingerprints for scene matching/ })
    ).not.toBeChecked();
    expect(
      screen.getByRole('checkbox', {
        name: /Enrich performer profiles and import provider images/,
      })
    ).not.toBeChecked();
    fireEvent.click(
      screen.getByRole('checkbox', { name: /Use local media fingerprints for scene matching/ })
    );
    fireEvent.click(
      screen.getByRole('checkbox', {
        name: /Enrich performer profiles and import provider images/,
      })
    );
    fireEvent.change(screen.getByLabelText('API key'), { target: { value: 'private-key' } });
    fireEvent.click(screen.getByRole('button', { name: 'Test credentials' }));
    expect(await screen.findByText('Credentials accepted')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Save provider' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Leave it to future scans' }));
    expect(await screen.findByRole('button', { name: 'Edit StashDB' })).toBeTruthy();
    expect(screen.getAllByText('StashDB', { selector: 'p' })).toHaveLength(1);
    expect(screen.queryByText('Library: Main')).toBeNull();
    expect(screen.queryByText('Library: Archive')).toBeNull();
    expect(await screen.findByRole('button', { name: 'Add provider' })).toHaveAttribute(
      'aria-expanded',
      'false'
    );
    expect(screen.queryByText('private-key')).toBeNull();
    expect(setupBody).toMatchObject({
      provider: 'stashdb',
      includeFingerprints: true,
      includeImages: true,
      searchExisting: false,
    });
  });

  it('offers Babepedia and Boobpedia as keyless image pulls', async () => {
    let setupBody: Record<string, unknown> | null = null;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const request = input instanceof Request ? input : new Request(String(input));
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/libraries') {
          return new Response(
            JSON.stringify({
              items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
              nextCursor: null,
            })
          );
        }
        if (path.endsWith('/metadata/providers/setup')) {
          setupBody = await request.clone().json();
          return new Response(
            JSON.stringify({
              ...provider,
              key: 'babepedia',
              name: 'Babepedia',
              endpoint: 'https://www.babepedia.com',
            }),
            { status: 201 }
          );
        }
        return new Response(JSON.stringify({ items: [] }));
      })
    );

    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: 'Add provider' }));
    const providerSelect = screen.getByRole('combobox', { name: 'Provider' });
    expect(within(providerSelect).getByRole('option', { name: 'Babepedia' })).toHaveValue(
      'babepedia'
    );
    expect(within(providerSelect).getByRole('option', { name: 'Boobpedia' })).toHaveValue(
      'boobpedia'
    );
    fireEvent.change(providerSelect, { target: { value: 'babepedia' } });
    expect(screen.queryByLabelText('API key')).toBeNull();
    expect(
      screen.queryByRole('checkbox', { name: /Use local media fingerprints for scene matching/ })
    ).toBeNull();
    expect(
      screen.queryByRole('checkbox', {
        name: /Enrich performer profiles and import provider images/,
      })
    ).toBeNull();
    expect(screen.getByLabelText(/Endpoint/)).toHaveValue('https://www.babepedia.com');
    fireEvent.click(screen.getByRole('button', { name: 'Save provider' }));
    await waitFor(() =>
      expect(setupBody).toMatchObject({
        provider: 'babepedia',
        apiKey: 'public',
        endpoint: 'https://www.babepedia.com',
        includeImages: true,
        includeFingerprints: false,
      })
    );

    fireEvent.click(await screen.findByRole('button', { name: 'Add provider' }));
    fireEvent.change(screen.getByRole('combobox', { name: 'Provider' }), {
      target: { value: 'boobpedia' },
    });
    expect(screen.queryByLabelText('API key')).toBeNull();
    expect(screen.getByLabelText(/Endpoint/)).toHaveValue('https://www.boobpedia.com');
  });

  it('checks that timestamp.trade has its plugin instead of testing a credential', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const request = input instanceof Request ? input : new Request(String(input));
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/libraries') {
          return new Response(
            JSON.stringify({
              items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
              nextCursor: null,
            })
          );
        }
        if (path.endsWith('/metadata/providers/setup/test')) {
          return new Response(
            JSON.stringify({
              error: {
                code: 'metadata_plugin_unavailable',
                message: 'This provider needs its plugin installed and enabled.',
              },
            }),
            { status: 503 }
          );
        }
        return new Response(JSON.stringify({ items: [] }));
      })
    );

    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: 'Add provider' }));
    fireEvent.change(screen.getByRole('combobox', { name: 'Provider' }), {
      target: { value: 'timestamp_trade' },
    });
    expect(screen.queryByLabelText('API key')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Test credentials' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Check plugin' }));
    expect(
      await screen.findByText('This provider needs its plugin. Install and enable it in Plugins.')
    ).toBeTruthy();
    expect(screen.queryByText(/Those credentials were not accepted/)).toBeNull();
  });

  it('keeps TMDB disabled until its terms are acknowledged', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const path = input instanceof Request ? new URL(input.url).pathname : String(input);
        if (path === '/api/v1/libraries') {
          return new Response(
            JSON.stringify({
              items: [{ id: 'library-1', name: 'Films', createdAt: 'now', updatedAt: 'now' }],
              nextCursor: null,
            })
          );
        }
        return new Response(JSON.stringify({ items: [] }));
      })
    );
    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: 'Add provider' }));
    await waitFor(() => expect(screen.getByLabelText('Provider')).toBeEnabled());
    fireEvent.change(screen.getByLabelText('Provider'), { target: { value: 'tmdb' } });
    fireEvent.change(screen.getByLabelText('API Key or API Read Access Token'), {
      target: { value: 'tmdb-key' },
    });
    expect(screen.getByRole('button', { name: 'Save provider' })).toBeDisabled();
    fireEvent.click(screen.getByRole('checkbox'));
    expect(screen.getByRole('button', { name: 'Save provider' })).toBeEnabled();
  });

  describe('TMDB credentials', () => {
    // TMDB accepts its v3 API Key (32 hex characters) and its API Read Access Token (a JWT); Core
    // sends each the way TMDB expects. Both are fakes.
    const tmdbAPIKey = '0123456789abcdef0123456789abcdef';
    const readToken = 'eyJhbGciOiJIUzI1NiJ9.eyJhdWQiOiJ0ZXN0In0.c2lnbmF0dXJl';
    const label = 'API Key or API Read Access Token';
    const hint = "Either one works. Find both in TMDB's API settings.";
    const rejected = "TMDB rejected this key or token. Check it's current and hasn't been revoked.";
    const unreachable = (name: string) =>
      `Couldn't reach ${name}. Check the endpoint and the server's network, then try again.`;
    const tmdbProvider = {
      ...provider,
      key: 'tmdb',
      name: 'TMDB',
      pluginId: 'app.velvetproject.metadata.tmdb',
      plugin: { ...provider.plugin, id: 'app.velvetproject.metadata.tmdb' },
      contentProfile: 'general',
      endpoint: 'https://api.themoviedb.org/3',
      termsAcceptedAt: '2026-11-18T00:00:00Z',
    };
    const apiError = (code: string, status: number) =>
      new Response(JSON.stringify({ error: { code, message: 'server message', requestId: 'r' } }), {
        status,
        headers: { 'Content-Type': 'application/json' },
      });
    // The apiKey of every credential test and save, in order.
    const sentKeys: string[] = [];
    let savedInput: { apiKey: string } | undefined;
    const stub = (
      options: {
        connected?: unknown[];
        test?: () => Response;
        setup?: () => Response;
      } = {}
    ) => {
      const writes: string[] = [];
      sentKeys.length = 0;
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: RequestInfo | URL) => {
          const request = input instanceof Request ? input : new Request(String(input));
          const path = new URL(request.url).pathname;
          if (path === '/api/v1/libraries')
            return new Response(
              JSON.stringify({
                items: [{ id: 'library-1', name: 'Films', createdAt: 'now', updatedAt: 'now' }],
                nextCursor: null,
              })
            );
          if (path.endsWith('/credential/reveal'))
            return new Response(JSON.stringify({ apiKey: readToken }));
          if (path.endsWith('/metadata/providers/setup/test')) {
            writes.push(path);
            sentKeys.push(JSON.parse(await request.text()).apiKey);
            return options.test ? options.test() : new Response(JSON.stringify({ valid: true }));
          }
          if (path.endsWith('/metadata/providers/setup')) {
            writes.push(path);
            savedInput = await request.json();
            sentKeys.push(savedInput!.apiKey);
            return options.setup ? options.setup() : new Response(JSON.stringify(tmdbProvider));
          }
          return new Response(JSON.stringify({ items: options.connected ?? [] }));
        })
      );
      return writes;
    };
    const openTMDBForm = async () => {
      renderPage();
      fireEvent.click(await screen.findByRole('button', { name: 'Add provider' }));
      await waitFor(() => expect(screen.getByLabelText('Provider')).toBeEnabled());
      fireEvent.change(screen.getByLabelText('Provider'), { target: { value: 'tmdb' } });
      return screen.getByLabelText(label);
    };

    it('edits a library TMDB plugin binding by ID without starting discovery', async () => {
      const binding = { ...tmdbProvider, key: 'plugin-tmdb', name: 'TMDB Metadata' };
      const writes = stub({ connected: [binding] });
      renderPage();
      fireEvent.click(await screen.findByRole('button', { name: 'Edit TMDB Metadata' }));
      const editor = within(await screen.findByRole('dialog', { name: 'Edit TMDB Metadata' }));
      const token = await editor.findByLabelText(label);
      await waitFor(() => expect(token).toHaveValue(readToken));
      fireEvent.change(token, { target: { value: tmdbAPIKey } });
      fireEvent.click(editor.getByRole('button', { name: 'Update provider' }));
      await waitFor(() => expect(writes).toHaveLength(1));
      expect(writes).toEqual(['/api/v1/libraries/library-1/metadata/providers/setup']);
      expect(sentKeys).toEqual([tmdbAPIKey]);
      expect(savedInput).toMatchObject({
        editProviderId: binding.id,
        provider: 'tmdb',
        searchExisting: false,
      });
    });

    it('asks TMDB for its API Key or API Read Access Token, hidden until the eye is clicked', async () => {
      stub();
      renderPage();
      fireEvent.click(await screen.findByRole('button', { name: 'Add provider' }));
      await waitFor(() => expect(screen.getByLabelText('Provider')).toBeEnabled());
      // Other providers keep their label and have no TMDB hint.
      expect(screen.getByLabelText('API key')).toBeTruthy();
      expect(screen.queryByRole('link', { name: /TMDB's API settings/ })).toBeNull();

      fireEvent.change(screen.getByLabelText('Provider'), { target: { value: 'tmdb' } });
      expect(screen.queryByLabelText('API key')).toBeNull();
      const token = screen.getByLabelText(label);
      expect(token).toHaveAccessibleDescription(hint);
      const settings = screen.getByRole('link', {
        name: "TMDB's API settings (opens in a new tab)",
      });
      expect(settings).toHaveAttribute('href', 'https://www.themoviedb.org/settings/api');
      expect(settings).toHaveAttribute('target', '_blank');
      expect(settings).toHaveAttribute('rel', 'noopener noreferrer');
      fireEvent.change(token, { target: { value: readToken } });
      expect(token).toHaveAttribute('type', 'password');
      fireEvent.click(screen.getByRole('button', { name: `Show ${label}` }));
      expect(token).toHaveAttribute('type', 'text');
      fireEvent.click(screen.getByRole('button', { name: `Hide ${label}` }));
      expect(token).toHaveAttribute('type', 'password');
    });

    // A 32-character API Key is tested and saved like
    // the token, with nothing flagged.
    it('tests and saves a 32-character API Key like the token', async () => {
      const writes = stub();
      const token = await openTMDBForm();
      fireEvent.click(screen.getByRole('checkbox'));
      fireEvent.change(token, { target: { value: ` ${tmdbAPIKey.toUpperCase()} ` } });

      expect(token).not.toHaveAttribute('aria-invalid');
      expect(token).toHaveAccessibleDescription(hint);
      expect(screen.queryByRole('alert')).toBeNull();
      fireEvent.click(screen.getByRole('button', { name: 'Test credentials' }));
      await waitFor(() =>
        expect(writes).toEqual(['/api/v1/libraries/library-1/metadata/providers/setup/test'])
      );
      fireEvent.click(screen.getByRole('button', { name: 'Save provider' }));
      fireEvent.click(await screen.findByRole('button', { name: 'Leave it to future scans' }));
      await waitFor(() => expect(writes).toHaveLength(2));
      expect(writes[1]).toBe('/api/v1/libraries/library-1/metadata/providers/setup');
      expect(sentKeys).toEqual([tmdbAPIKey.toUpperCase(), tmdbAPIKey.toUpperCase()]);
    });

    it.each([
      { code: 'metadata_credentials_rejected', status: 502, message: rejected },
      { code: 'metadata_provider_unreachable', status: 502, message: unreachable('TMDB') },
    ])('explains $code from Test credentials for TMDB', async ({ code, status, message }) => {
      stub({ test: () => apiError(code, status) });
      const token = await openTMDBForm();
      fireEvent.change(token, { target: { value: readToken } });
      fireEvent.click(screen.getByRole('button', { name: 'Test credentials' }));
      expect(await screen.findByRole('alert')).toHaveTextContent(message);
      expect(screen.queryByText(/Those credentials were not accepted/)).toBeNull();
    });

    it('explains a rejected token when saving TMDB, which tests it first', async () => {
      stub({ setup: () => apiError('metadata_credentials_rejected', 502) });
      const token = await openTMDBForm();
      fireEvent.click(screen.getByRole('checkbox'));
      fireEvent.change(token, { target: { value: readToken } });
      fireEvent.click(screen.getByRole('button', { name: 'Save provider' }));
      fireEvent.click(await screen.findByRole('button', { name: 'Leave it to future scans' }));
      expect(await screen.findByRole('alert')).toHaveTextContent(rejected);
    });

    it('says by name when another provider could not be reached, in setup and on its row', async () => {
      stub({ connected: [provider], test: () => apiError('metadata_provider_unreachable', 502) });
      renderPage();
      const row = (await screen.findByText('StashDB')).closest('li') as HTMLElement;
      fireEvent.click(within(row).getByRole('button', { name: 'Test StashDB' }));
      expect(await within(row).findByRole('alert')).toHaveTextContent(unreachable('StashDB'));
      fireEvent.click(await screen.findByRole('button', { name: 'Add provider' }));
      await waitFor(() => expect(screen.getByLabelText('Provider')).toBeEnabled());
      fireEvent.change(screen.getByLabelText('API key'), { target: { value: 'stash-key' } });
      fireEvent.click(screen.getByRole('button', { name: 'Test credentials' }));
      await waitFor(() =>
        expect(
          screen
            .getAllByRole('alert')
            .some((alert) => alert.textContent === unreachable('ThePornDB'))
        ).toBe(true)
      );
      expect(screen.queryByText(/Those credentials were not accepted/)).toBeNull();
    });

    it('keeps the generic message for another provider whose credentials are rejected', async () => {
      stub({ test: () => apiError('metadata_credentials_rejected', 502) });
      renderPage();
      fireEvent.click(await screen.findByRole('button', { name: 'Add provider' }));
      await waitFor(() => expect(screen.getByLabelText('Provider')).toBeEnabled());
      fireEvent.change(screen.getByLabelText('API key'), { target: { value: tmdbAPIKey } });
      fireEvent.click(screen.getByRole('button', { name: 'Test credentials' }));
      expect(await screen.findByRole('alert')).toHaveTextContent(
        'Those credentials were not accepted. Check the API key and endpoint.'
      );
    });

    it('explains a rejected token on the saved TMDB row and in its editor', async () => {
      const writes = stub({
        connected: [tmdbProvider],
        test: () => apiError('metadata_credentials_rejected', 502),
      });
      renderPage();
      const row = (await screen.findByText('TMDB')).closest('li') as HTMLElement;
      fireEvent.click(within(row).getByRole('button', { name: 'Test TMDB' }));
      expect(await within(row).findByRole('alert')).toHaveTextContent(rejected);
      expect(within(row).queryByText(/Connection test failed/)).toBeNull();

      fireEvent.click(within(row).getByRole('button', { name: 'Edit TMDB' }));
      const editor = within(await screen.findByRole('dialog', { name: 'Edit TMDB' }));
      const token = await editor.findByLabelText(label);
      await waitFor(() => expect(token).toHaveValue(readToken));
      expect(token).toHaveAttribute('type', 'password');
      expect(token).toHaveAccessibleDescription(hint);
      fireEvent.click(editor.getByRole('button', { name: 'Test credentials' }));
      expect(await editor.findByRole('alert')).toHaveTextContent(rejected);

      // Switching the saved token for an API Key in the editor tests it like any other.
      const before = writes.length;
      fireEvent.change(token, { target: { value: tmdbAPIKey } });
      expect(token).not.toHaveAttribute('aria-invalid');
      expect(editor.getByRole('button', { name: 'Update provider' })).toBeEnabled();
      fireEvent.click(editor.getByRole('button', { name: 'Test credentials' }));
      await waitFor(() => expect(writes).toHaveLength(before + 1));
      expect(sentKeys.at(-1)).toBe(tmdbAPIKey);
    });
  });

  it('treats the API key as a revealable token instead of a browser password', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const path = input instanceof Request ? new URL(input.url).pathname : String(input);
        if (path === '/api/v1/libraries') {
          return new Response(
            JSON.stringify({
              items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
              nextCursor: null,
            })
          );
        }
        return new Response(JSON.stringify({ items: [] }));
      })
    );

    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: 'Add provider' }));
    await waitFor(() => expect(screen.getByLabelText('Provider')).toBeEnabled());
    const apiKey = screen.getByLabelText('API key');
    expect(apiKey).toHaveAttribute('type', 'password');
    expect(apiKey).toHaveAttribute('autocomplete', 'off');
    expect(screen.getByRole('button', { name: 'Save provider' }).querySelector('svg')).toBeNull();

    fireEvent.change(apiKey, { target: { value: 'visible-token' } });
    fireEvent.click(screen.getByRole('button', { name: 'Show API key' }));
    expect(apiKey).toHaveAttribute('type', 'text');
    expect(screen.getByRole('button', { name: 'Hide API key' })).toBeTruthy();
  });

  it('shows connected services first and edits the saved credential in a modal', async () => {
    let current = provider;
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const request = input instanceof Request ? input : new Request(String(input));
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/libraries') {
        return new Response(
          JSON.stringify({
            items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
            nextCursor: null,
          })
        );
      }
      if (path.endsWith('/metadata/providers/setup')) {
        current = { ...provider, updatedAt: 'after-settings-update' };
        return new Response(JSON.stringify(current), { status: 200 });
      }
      if (path.endsWith('/metadata/providers/provider-1/credential/reveal')) {
        return new Response(JSON.stringify({ apiKey: 'saved-provider-key' }));
      }
      if (path.endsWith('/metadata/providers')) {
        return new Response(JSON.stringify({ items: [current] }));
      }
      return new Response(JSON.stringify({ valid: true }));
    });
    vi.stubGlobal('fetch', fetchMock);

    renderPage();
    const connectedHeading = await screen.findByRole('heading', { name: 'Connected services' });
    fireEvent.click(await screen.findByRole('button', { name: 'Test StashDB' }));
    await screen.findByText('Connection works');
    const addProvider = await screen.findByRole('button', { name: 'Add provider' });
    expect(
      connectedHeading.compareDocumentPosition(addProvider) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
    fireEvent.click(await screen.findByRole('button', { name: 'Edit StashDB' }));
    const dialog = await screen.findByRole('dialog', { name: 'Edit StashDB' });
    const editor = within(dialog);
    const savedKey = await editor.findByLabelText('API key');
    await waitFor(() => expect(savedKey).toHaveValue('saved-provider-key'));
    expect(savedKey).toHaveAttribute('type', 'password');
    fireEvent.click(editor.getByRole('button', { name: 'Show API key' }));
    expect(savedKey).toHaveAttribute('type', 'text');
    expect(editor.getByLabelText(/Endpoint/)).toHaveValue('https://stashdb.org/graphql');
    const fingerprints = editor.getByRole('checkbox', {
      name: /Use local media fingerprints for scene matching/,
    });
    expect(fingerprints).not.toBeChecked();
    fireEvent.click(fingerprints);
    const profiles = editor.getByRole('checkbox', {
      name: /Enrich performer profiles and import provider images/,
    });
    expect(profiles).not.toBeChecked();
    fireEvent.click(profiles);
    fireEvent.change(savedKey, { target: { value: 'replacement-key' } });
    fireEvent.click(editor.getByRole('button', { name: 'Update provider' }));
    await waitFor(() => expect(screen.queryByRole('heading', { name: 'Edit StashDB' })).toBeNull());
    expect(screen.queryByText('Connection works')).toBeNull();
    const updateRequest = fetchMock.mock.calls
      .map(([input]) => (input instanceof Request ? input : new Request(String(input))))
      .find(
        (request) => request.method === 'POST' && request.url.endsWith('/metadata/providers/setup')
      );
    expect(updateRequest).toBeTruthy();
    await expect(updateRequest?.clone().json()).resolves.toMatchObject({
      provider: 'stashdb',
      apiKey: 'replacement-key',
      endpoint: 'https://stashdb.org/graphql',
      includeFingerprints: true,
      includeImages: true,
    });
  });
  describe('with two libraries', () => {
    const libraries = [
      { id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' },
      { id: 'library-2', name: 'Archive', createdAt: 'now', updatedAt: 'now' },
    ];
    const grant = (host: string, role: string, approvedBy: string | null) => ({
      host,
      role,
      approved: approvedBy !== null,
      approvedAt: approvedBy ? '2026-10-10T00:00:00Z' : null,
      approvedBy,
    });
    const customBox = (libraryId: string, endpointApprovedBy: string | null) => ({
      ...provider,
      id: `custom-${libraryId}`,
      libraryId,
      key: 'custom-box',
      name: 'Custom stash-box',
      pluginId: 'app.velvetproject.metadata.stashbox',
      plugin: {
        id: 'app.velvetproject.metadata.stashbox',
        state: 'ready',
        version: '0.0.0',
        contracts: ['metadata-provider.v1', 'metadata-provider.v2'],
        providerEndpointHosts: true,
      },
      endpoint: 'https://box.example.org/graphql',
      hostGrants: [grant('box.example.org', 'endpoint', endpointApprovedBy)],
    });
    const rowFor = (libraryName: string) =>
      screen
        .getAllByText('Custom stash-box')
        .map((name) => name.closest('li') as HTMLElement)
        .find((item) => within(item).queryByText(`Library: ${libraryName}`)) as HTMLElement;

    it('shows each library’s provider and approves the host on the row shown', async () => {
      const approvals: Array<{ path: string; body: unknown }> = [];
      const rows: Record<string, ReturnType<typeof customBox>> = {
        'library-1': customBox('library-1', 'admin'),
        'library-2': customBox('library-2', null),
      };
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: RequestInfo | URL) => {
          const request = input instanceof Request ? input : new Request(String(input));
          const path = new URL(request.url).pathname;
          if (path === '/api/v1/libraries') {
            return new Response(JSON.stringify({ items: libraries, nextCursor: null }));
          }
          if (path.endsWith('/host-approvals') && request.method === 'PUT') {
            approvals.push({ path, body: await request.json() });
            return new Response(JSON.stringify(rows['library-2']));
          }
          const listed = path.match(/^\/api\/v1\/libraries\/([^/]+)\/metadata\/providers$/);
          return new Response(JSON.stringify({ items: listed ? [rows[listed[1]]] : [] }));
        })
      );

      renderPage();
      await waitFor(() => expect(screen.getAllByText('Custom stash-box')).toHaveLength(2));
      const main = rowFor('Main');
      const archive = rowFor('Archive');
      fireEvent.click(within(main).getByText('Connection details'));
      fireEvent.click(within(archive).getByText('Connection details'));
      expect(
        within(main).getByText('Endpoint · receives the API key · approved by admin')
      ).toBeTruthy();
      expect(
        within(archive).getByText('Endpoint · receives the API key · not approved')
      ).toBeTruthy();

      fireEvent.click(
        within(archive).getByRole('button', { name: 'Approve box.example.org for Archive' })
      );
      await waitFor(() =>
        expect(approvals).toEqual([
          {
            path: '/api/v1/libraries/library-2/metadata/providers/custom-library-2/host-approvals',
            body: { hosts: ['box.example.org'] },
          },
        ])
      );
    });

    it('applies shared host changes across bindings and refreshes partial failures', async () => {
      const rows = Object.fromEntries(
        libraries.map((library, index) => [
          library.id,
          {
            ...customBox(library.id, index === 0 ? 'admin' : null),
            key: 'stashdb',
            name: 'StashDB',
          },
        ])
      );
      const writes: Array<{ libraryId: string; hosts: string[] }> = [];
      let rejectArchiveRevoke = true;
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: RequestInfo | URL) => {
          const request = input instanceof Request ? input : new Request(String(input));
          const path = new URL(request.url).pathname;
          const libraryId = path.split('/')[4];
          if (path.endsWith('/credential/reveal'))
            return new Response(JSON.stringify({ apiKey: 'shared-fixture-key' }));
          if (path.endsWith('/host-approvals') && request.method === 'PUT') {
            const { hosts } = await request.json();
            writes.push({ libraryId, hosts });
            if (libraryId === 'library-2' && hosts.length === 0 && rejectArchiveRevoke) {
              rejectArchiveRevoke = false;
              return new Response(
                JSON.stringify({ error: { code: 'metadata_unavailable', message: 'failed' } }),
                { status: 503, headers: { 'Content-Type': 'application/json' } }
              );
            }
            rows[libraryId].hostGrants = rows[libraryId].hostGrants.map((item) =>
              grant(item.host, item.role, hosts.includes(item.host) ? 'admin' : null)
            );
            return new Response(JSON.stringify(rows[libraryId]), {
              headers: { 'Content-Type': 'application/json' },
            });
          }
          return new Response(
            JSON.stringify({
              items:
                path === '/api/v1/libraries' ? libraries : rows[libraryId] ? [rows[libraryId]] : [],
            }),
            { headers: { 'Content-Type': 'application/json' } }
          );
        })
      );
      renderPage();
      fireEvent.click(await screen.findByRole('button', { name: 'Edit StashDB' }));
      fireEvent.click(within(await screen.findByRole('dialog')).getByText('Connection details'));
      const approve = await screen.findByRole('button', { name: 'Approve box.example.org' });
      await waitFor(() => expect(approve).toBeEnabled());
      expect(screen.getAllByText('StashDB', { selector: 'p' })).toHaveLength(1);
      fireEvent.click(approve);
      await screen.findByText('Endpoint · receives the API key · approved');
      const revoke = await screen.findByRole('button', { name: 'Revoke box.example.org' });
      await waitFor(() => expect(revoke).toBeEnabled());
      fireEvent.click(revoke);
      expect(await screen.findByRole('alert')).toHaveTextContent(
        'could not be saved for every library'
      );
      await waitFor(() =>
        expect(screen.getByRole('button', { name: 'Approve box.example.org' })).toBeEnabled()
      );
      expect(screen.getByText('Endpoint · receives the API key · partially approved')).toBeTruthy();
      const retryRevoke = screen.getByRole('button', { name: 'Revoke box.example.org' });
      await waitFor(() => expect(retryRevoke).toBeEnabled());
      fireEvent.click(retryRevoke);
      await waitFor(() =>
        expect(screen.queryByRole('button', { name: 'Revoke box.example.org' })).toBeNull()
      );
      expect(writes).toHaveLength(4);
      expect(writes).toEqual(
        expect.arrayContaining([
          { libraryId: 'library-2', hosts: ['box.example.org'] },
          { libraryId: 'library-1', hosts: [] },
          { libraryId: 'library-2', hosts: [] },
        ])
      );
    });

    it('edits a shared connection once using its representative credential', async () => {
      const revealed: string[] = [];
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: RequestInfo | URL) => {
          const request = input instanceof Request ? input : new Request(String(input));
          const path = new URL(request.url).pathname;
          if (path === '/api/v1/libraries') {
            return new Response(JSON.stringify({ items: libraries, nextCursor: null }));
          }
          if (path.endsWith('/credential/reveal')) {
            revealed.push(path);
            return new Response(JSON.stringify({ apiKey: 'shared-key' }));
          }
          const listed = path.match(/^\/api\/v1\/libraries\/([^/]+)\/metadata\/providers$/);
          if (listed) {
            const libraryId = listed[1];
            return new Response(
              JSON.stringify({ items: [{ ...provider, id: `stash-${libraryId}`, libraryId }] })
            );
          }
          return new Response(JSON.stringify({ valid: true }));
        })
      );

      renderPage();
      fireEvent.click(await screen.findByRole('button', { name: 'Edit StashDB' }));
      const dialog = within(await screen.findByRole('dialog', { name: 'Edit StashDB' }));
      await waitFor(() => expect(dialog.getByLabelText('API key')).toHaveValue('shared-key'));
      expect(revealed).toEqual([
        '/api/v1/libraries/library-1/metadata/providers/stash-library-1/credential/reveal',
      ]);
      expect(dialog.getByText('Saving updates this provider in every library.')).toBeTruthy();
    });
  });

  it('shows an active provider hold and resumes every held library binding now', async () => {
    const soon = new Date(Date.now() + 30 * 60_000).toISOString();
    const later = new Date(Date.now() + 90 * 60_000).toISOString();
    const held = new Map([
      ['provider-1', soon],
      ['provider-2', later],
    ]);
    const cleared: string[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const request = input instanceof Request ? input : new Request(String(input));
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/libraries')
        return new Response(
          JSON.stringify({
            items: [
              { id: 'library-1', name: 'Main' },
              { id: 'library-2', name: 'Archive' },
            ],
          })
        );
      const binding = path.includes('library-2')
        ? { ...provider, id: 'provider-2', libraryId: 'library-2' }
        : provider;
      if (request.method === 'DELETE' && path.endsWith(`/providers/${binding.id}/hold`)) {
        cleared.push(path);
        held.delete(binding.id);
        return new Response(JSON.stringify({ ...binding, holdUntil: null }));
      }
      return new Response(
        JSON.stringify({ items: [{ ...binding, holdUntil: held.get(binding.id) ?? null }] })
      );
    });
    vi.stubGlobal('fetch', fetchMock);
    renderPage();
    const row = (await screen.findByText('StashDB')).closest('li') as HTMLElement;
    const status = await within(row).findByText(/Paused until/);
    // A shared connection is held until its latest library binding's hold ends.
    expect(status.querySelector('time')?.getAttribute('dateTime')).toBe(later);
    fireEvent.click(within(row).getByRole('button', { name: 'Resume StashDB now' }));
    await waitFor(() =>
      expect(cleared.sort()).toEqual([
        '/api/v1/libraries/library-1/metadata/providers/provider-1/hold',
        '/api/v1/libraries/library-2/metadata/providers/provider-2/hold',
      ])
    );
    await waitFor(() => expect(within(row).queryByText(/Paused until/)).toBeNull());
    expect(within(row).queryByRole('button', { name: 'Resume StashDB now' })).toBeNull();
  });

  it('shows no hold for a provider whose hold has ended', async () => {
    const ended = new Date(Date.now() - 60_000).toISOString();
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const request = input instanceof Request ? input : new Request(String(input));
        if (new URL(request.url).pathname === '/api/v1/libraries')
          return new Response(JSON.stringify({ items: [{ id: 'library-1', name: 'Main' }] }));
        return new Response(JSON.stringify({ items: [{ ...provider, holdUntil: ended }] }));
      })
    );
    renderPage();
    const row = (await screen.findByText('StashDB')).closest('li') as HTMLElement;
    expect(within(row).queryByText(/Paused until/)).toBeNull();
  });

  describe('searching existing scenes', () => {
    const stubSetup = () => {
      const setupBodies: Array<Record<string, unknown>> = [];
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: RequestInfo | URL) => {
          const request = input instanceof Request ? input : new Request(String(input));
          const path = new URL(request.url).pathname;
          if (path === '/api/v1/libraries')
            return new Response(JSON.stringify({ items: [{ id: 'library-1', name: 'Main' }] }));
          if (path.endsWith('/metadata/providers/setup')) {
            setupBodies.push(await request.clone().json());
            return new Response(JSON.stringify(provider), { status: 201 });
          }
          return new Response(JSON.stringify({ items: [] }));
        })
      );
      return setupBodies;
    };

    it.each([
      { answer: 'Search existing scenes now', searchExisting: true },
      { answer: 'Leave it to future scans', searchExisting: false },
    ])(
      'asks before connecting a provider that searches for scenes: $answer',
      async ({ answer, searchExisting }) => {
        const setupBodies = stubSetup();
        renderPage();
        fireEvent.click(await screen.findByRole('button', { name: 'Add provider' }));
        fireEvent.change(screen.getByLabelText('API key'), { target: { value: 'private-key' } });
        fireEvent.click(screen.getByRole('button', { name: 'Save provider' }));

        const dialog = await screen.findByRole('dialog', { name: 'Search existing scenes?' });
        expect(dialog).toHaveAttribute('aria-modal', 'true');
        expect(
          within(dialog).getByText(/for each unmatched scene\. You can start it later/)
        ).toBeTruthy();
        expect(screen.getByText('Connect each service once.')).toBeTruthy();
        expect(screen.queryByText(/every library/)).toBeNull();
        expect(within(dialog).getByText(/StashDB can search your existing scenes/)).toBeTruthy();
        expect(setupBodies).toHaveLength(0);
        fireEvent.click(within(dialog).getByRole('button', { name: answer }));

        await waitFor(() =>
          expect(setupBodies).toEqual([
            expect.objectContaining({ provider: 'stashdb', apiKey: 'private-key', searchExisting }),
          ])
        );
        await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
      }
    );

    it('saves nothing when the question is canceled', async () => {
      const setupBodies = stubSetup();
      renderPage();
      fireEvent.click(await screen.findByRole('button', { name: 'Add provider' }));
      fireEvent.change(screen.getByLabelText('API key'), { target: { value: 'private-key' } });
      fireEvent.click(screen.getByRole('button', { name: 'Save provider' }));
      const dialog = await screen.findByRole('dialog', { name: 'Search existing scenes?' });
      fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
      await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
      expect(setupBodies).toHaveLength(0);
      expect(screen.getByRole('button', { name: 'Save provider' })).toBeEnabled();
    });

    it('connects a provider that does not search for scenes without asking', async () => {
      const setupBodies = stubSetup();
      renderPage();
      fireEvent.click(await screen.findByRole('button', { name: 'Add provider' }));
      fireEvent.change(screen.getByRole('combobox', { name: 'Provider' }), {
        target: { value: 'javdb' },
      });
      fireEvent.click(screen.getByRole('button', { name: 'Save provider' }));
      await waitFor(() =>
        expect(setupBodies).toEqual([
          expect.objectContaining({ provider: 'javdb', searchExisting: false }),
        ])
      );
      expect(screen.queryByRole('dialog')).toBeNull();
    });

    it('searches existing scenes with every library binding of an eligible provider', async () => {
      const searched: string[] = [];
      const rows = (libraryId: string) => [
        { ...provider, id: `stashdb-${libraryId}`, libraryId, sceneDiscovery: true },
        {
          ...provider,
          id: `javdb-${libraryId}`,
          libraryId,
          key: 'javdb',
          name: 'JavDB',
          endpoint: 'https://javdb.com',
          sceneDiscovery: false,
        },
        {
          ...provider,
          id: `tpdb-${libraryId}`,
          libraryId,
          key: 'theporndb',
          name: 'ThePornDB',
          endpoint: 'https://theporndb.net/graphql',
          sceneDiscovery: true,
          outboundEnabled: false,
        },
      ];
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: RequestInfo | URL) => {
          const request = input instanceof Request ? input : new Request(String(input));
          const path = new URL(request.url).pathname;
          if (path === '/api/v1/libraries')
            return new Response(
              JSON.stringify({
                items: [
                  { id: 'library-1', name: 'Main' },
                  { id: 'library-2', name: 'Archive' },
                ],
              })
            );
          if (request.method === 'POST' && path.endsWith('/discoveries')) {
            searched.push(path);
            return new Response(JSON.stringify({ providerId: path.split('/')[6], queued: true }), {
              status: 202,
            });
          }
          return new Response(JSON.stringify({ items: rows(path.split('/')[4]) }));
        })
      );
      renderPage();
      const row = (await screen.findByText('StashDB')).closest('li') as HTMLElement;
      const javdb = screen.getByText('JavDB').closest('li') as HTMLElement;
      const tpdb = screen.getByText('ThePornDB').closest('li') as HTMLElement;
      expect(within(javdb).queryByRole('button', { name: /Search existing scenes/ })).toBeNull();
      expect(within(tpdb).queryByRole('button', { name: /Search existing scenes/ })).toBeNull();

      fireEvent.click(
        within(row).getByRole('button', { name: 'Search existing scenes with StashDB' })
      );
      expect(searched).toEqual([]);
      fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
      expect(searched).toEqual([]);
      fireEvent.click(
        within(row).getByRole('button', { name: 'Search existing scenes with StashDB' })
      );
      fireEvent.click(screen.getByRole('button', { name: 'Search existing scenes now' }));
      await waitFor(() =>
        expect(searched.sort()).toEqual([
          '/api/v1/libraries/library-1/metadata/providers/stashdb-library-1/discoveries',
          '/api/v1/libraries/library-2/metadata/providers/stashdb-library-2/discoveries',
        ])
      );
      expect(await within(row).findByRole('status')).toHaveTextContent('Search queued');
    });

    // Saving an edit runs setup, which enables every library binding. A binding that is off is
    // enabled by the save, so the save asks the discovery question first.
    const stubEdit = (bindings: Array<Record<string, unknown>>) => {
      const setupBodies: Array<Record<string, unknown>> = [];
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: RequestInfo | URL) => {
          const request = input instanceof Request ? input : new Request(String(input));
          const path = new URL(request.url).pathname;
          if (path === '/api/v1/libraries')
            return new Response(
              JSON.stringify({
                items: [
                  { id: 'library-1', name: 'Main' },
                  { id: 'library-2', name: 'Archive' },
                ],
              })
            );
          if (path.endsWith('/credential/reveal'))
            return new Response(JSON.stringify({ apiKey: 'saved-provider-key' }));
          if (path.endsWith('/metadata/providers/setup')) {
            setupBodies.push(await request.clone().json());
            return new Response(JSON.stringify(provider));
          }
          const libraryId = path.split('/')[4];
          return new Response(
            JSON.stringify({ items: bindings.filter((binding) => binding.libraryId === libraryId) })
          );
        })
      );
      return setupBodies;
    };

    const openEditor = async () => {
      fireEvent.click(await screen.findByRole('button', { name: 'Edit StashDB' }));
      const editor = within(await screen.findByRole('dialog', { name: 'Edit StashDB' }));
      await waitFor(() =>
        expect(editor.getByLabelText('API key')).toHaveValue('saved-provider-key')
      );
      fireEvent.click(editor.getByRole('button', { name: 'Update provider' }));
    };

    it('asks before an edit enables a binding that searches for scenes', async () => {
      const setupBodies = stubEdit([
        { ...provider, sceneDiscovery: true },
        {
          ...provider,
          id: 'provider-2',
          libraryId: 'library-2',
          sceneDiscovery: true,
          outboundEnabled: false,
        },
      ]);
      renderPage();
      await openEditor();
      const question = await screen.findByRole('dialog', { name: 'Search existing scenes?' });
      expect(setupBodies).toHaveLength(0);
      fireEvent.click(within(question).getByRole('button', { name: 'Search existing scenes now' }));
      await waitFor(() =>
        expect(setupBodies).toEqual([
          expect.objectContaining({ provider: 'stashdb', searchExisting: true }),
        ])
      );
      await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    });

    it('asks when setup would enable an off binding of the same key at another endpoint', async () => {
      // Setup updates every library's binding with the provider's key, whatever its endpoint, so
      // the off binding in another library is enabled even though it is listed as its own row.
      const setupBodies = stubEdit([
        { ...provider, sceneDiscovery: true },
        {
          ...provider,
          id: 'provider-2',
          libraryId: 'library-2',
          endpoint: 'https://mirror.example/graphql',
          sceneDiscovery: true,
          enabled: false,
        },
      ]);
      renderPage();
      const editButtons = await screen.findAllByRole('button', { name: 'Edit StashDB' });
      expect(editButtons).toHaveLength(2);
      fireEvent.click(editButtons[0]);
      const editor = within(await screen.findByRole('dialog', { name: 'Edit StashDB' }));
      await waitFor(() =>
        expect(editor.getByLabelText('API key')).toHaveValue('saved-provider-key')
      );
      expect(editor.getByLabelText(/Endpoint/)).toHaveValue('https://stashdb.org/graphql');
      fireEvent.click(editor.getByRole('button', { name: 'Update provider' }));
      const question = await screen.findByRole('dialog', { name: 'Search existing scenes?' });
      expect(setupBodies).toHaveLength(0);
      fireEvent.click(within(question).getByRole('button', { name: 'Leave it to future scans' }));
      await waitFor(() =>
        expect(setupBodies).toEqual([
          expect.objectContaining({ provider: 'stashdb', searchExisting: false }),
        ])
      );
    });

    it('saves a credential edit of enabled bindings without asking', async () => {
      const setupBodies = stubEdit([
        { ...provider, sceneDiscovery: true },
        { ...provider, id: 'provider-2', libraryId: 'library-2', sceneDiscovery: true },
      ]);
      renderPage();
      await openEditor();
      await waitFor(() =>
        expect(setupBodies).toEqual([
          expect.objectContaining({ provider: 'stashdb', searchExisting: false }),
        ])
      );
      expect(screen.queryByRole('dialog', { name: 'Search existing scenes?' })).toBeNull();
    });

    it('reports a search that could not be queued', async () => {
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: RequestInfo | URL) => {
          const request = input instanceof Request ? input : new Request(String(input));
          const path = new URL(request.url).pathname;
          if (path === '/api/v1/libraries')
            return new Response(JSON.stringify({ items: [{ id: 'library-1', name: 'Main' }] }));
          if (request.method === 'POST' && path.endsWith('/discoveries'))
            return new Response(
              JSON.stringify({
                error: { code: 'metadata_provider_not_enabled', message: 'x', requestId: 'r' },
              }),
              { status: 409 }
            );
          return new Response(JSON.stringify({ items: [{ ...provider, sceneDiscovery: true }] }));
        })
      );
      renderPage();
      const row = (await screen.findByText('StashDB')).closest('li') as HTMLElement;
      fireEvent.click(
        within(row).getByRole('button', { name: 'Search existing scenes with StashDB' })
      );
      fireEvent.click(screen.getByRole('button', { name: 'Search existing scenes now' }));
      expect(await within(row).findByRole('alert')).toHaveTextContent(
        'The search could not be queued. Try again.'
      );
    });
  });
});
