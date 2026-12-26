import React from 'react';
import { i18n } from '@lingui/core';
import { I18nProvider } from '@lingui/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import PluginConnectionSetup from '../PluginConnectionSetup';
import { connectablePlugins } from '../../../../platform/admin/pluginConnections';
import type { ExtensionInstallation } from '../../../../platform/velvet/generated';

const installation = (
  id: string,
  name: string,
  httpBroker: Record<string, unknown> | undefined,
  overrides: Record<string, unknown> = {}
) =>
  ({
    state: 'enabled',
    manifest: {
      id,
      name,
      version: '0.1.0',
      contractRange: 'v1',
      executable: 'plugin.wasm',
      permissions: [],
      events: [],
      tasks: [],
      routes: [],
      resources: ['metadata-provider'],
      limits: {},
      httpBroker: httpBroker && {
        allowedHosts: [],
        allowedMethods: ['GET'],
        credentialHandles: [],
        maxRequests: 1,
        maxRequestBytes: 0,
        maxResponseBytes: 1024,
        timeoutSeconds: 5,
        maxRedirects: 0,
        ...httpBroker,
      },
    },
    ...overrides,
  }) as unknown as ExtensionInstallation;

const selfHosted = installation('app.velvetproject.metadata.self-hosted', 'Self Hosted', {
  providerEndpointHosts: true,
  administratorBaseUrl: true,
  credentialHandles: ['provider-key'],
});
const fixed = installation('app.velvetproject.metadata.fixed', 'Fixed Host', {
  allowedHosts: ['api.example.com'],
});

describe('connectablePlugins', () => {
  it('offers enabled metadata plugins whose manifest a plugin connection can follow', () => {
    const items = [
      selfHosted,
      fixed,
      installation('app.velvetproject.metadata.approved', 'Approved Hosts', {
        providerEndpointHosts: true,
      }),
      installation(
        'app.velvetproject.metadata.off',
        'Disabled',
        { allowedHosts: ['a.example.com'] },
        { state: 'disabled' }
      ),
      installation('app.velvetproject.other', 'Other', { allowedHosts: ['a.example.com'] }, {}),
      installation('app.velvetproject.metadata.offline', 'No Broker', undefined),
    ];
    (items[4].manifest as { resources: string[] }).resources = ['other'];
    expect(connectablePlugins(items)).toEqual([
      {
        id: 'app.velvetproject.metadata.fixed',
        name: 'Fixed Host',
        needsAPIKey: false,
        needsBaseURL: false,
        defaultEndpoint: 'https://api.example.com',
        localNetwork: false,
        options: [],
      },
      {
        id: 'app.velvetproject.metadata.self-hosted',
        name: 'Self Hosted',
        needsAPIKey: true,
        needsBaseURL: true,
        defaultEndpoint: '',
        localNetwork: false,
        options: [],
      },
    ]);
  });
});

describe('PluginConnectionSetup', () => {
  afterEach(() => vi.unstubAllGlobals());

  it.each(['TMDB', 'OMDb'])(
    'collects %s confirmation before saving and resets it for another connection',
    async (name) => {
      const id = `app.velvetproject.metadata.${name.toLowerCase()}`;
      const provider = installation(id, `${name} Metadata`, {
        allowedHosts: [name === 'TMDB' ? 'api.themoviedb.org' : 'www.omdbapi.com'],
        credentialHandles: ['provider-key'],
      });
      const posts: Array<{ path: string; body: unknown }> = [];
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: RequestInfo | URL) => {
          const request = input instanceof Request ? input : new Request(String(input));
          const path = new URL(request.url, 'http://localhost').pathname;
          if (path === '/api/v1/extensions') {
            return new Response(JSON.stringify({ items: [provider, fixed] }));
          }
          posts.push({ path, body: await request.json() });
          return new Response(JSON.stringify({ valid: true }));
        })
      );
      if (!i18n.locale) {
        i18n.load('en', {});
        i18n.activate('en');
      }
      render(
        <QueryClientProvider
          client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
        >
          <I18nProvider i18n={i18n}>
            <PluginConnectionSetup libraries={[{ id: 'library-1', name: 'Main' }]} />
          </I18nProvider>
        </QueryClientProvider>
      );
      const plugin = await screen.findByLabelText('Metadata plugin');
      expect(screen.getByText('Existing connections stay unchanged.')).toBeTruthy();
      expect(screen.queryByText(/all libraries/)).toBeNull();
      fireEvent.change(plugin, { target: { value: id } });
      fireEvent.change(screen.getByLabelText('API key'), { target: { value: 'fixture-key' } });
      fireEvent.click(screen.getByRole('button', { name: 'Check plugin' }));
      expect(await screen.findByText('Plugin ready')).toBeTruthy();
      const confirmation = screen.getByRole('checkbox', { name: new RegExp(`I confirm.*${name}`) });
      expect(confirmation).toBeRequired();
      expect(confirmation).not.toBeChecked();
      fireEvent.click(screen.getByRole('button', { name: 'Connect plugin' }));
      expect(posts).toHaveLength(1);
      fireEvent.click(confirmation);
      fireEvent.click(screen.getByRole('button', { name: 'Connect plugin' }));
      await waitFor(() => expect(posts).toHaveLength(2));
      expect(posts[1]).toMatchObject({
        path: '/api/v1/libraries/library-1/metadata/providers/setup',
        body: { provider: 'plugin', pluginId: id, acceptTerms: true },
      });
      await waitFor(() => expect(confirmation).not.toBeChecked());
      fireEvent.click(confirmation);
      fireEvent.change(screen.getByLabelText('Metadata plugin'), {
        target: { value: fixed.manifest.id },
      });
      expect(screen.queryByRole('checkbox')).toBeNull();
      fireEvent.change(screen.getByLabelText('Metadata plugin'), { target: { value: id } });
      expect(screen.getByRole('checkbox')).not.toBeChecked();
    }
  );

  it('connects all missing libraries and omits already configured plugins', async () => {
    const posts: string[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const request = input instanceof Request ? input : new Request(String(input));
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/extensions')
          return Response.json({
            items: [
              fixed,
              selfHosted,
              installation('app.velvetproject.metadata.tmdb', 'TMDB', {
                allowedHosts: ['example.com'],
              }),
            ],
          });
        posts.push(path);
        return Response.json({ valid: true });
      })
    );
    if (!i18n.locale) {
      i18n.load('en', {});
      i18n.activate('en');
    }
    const libraries = ['one', 'two', 'three'].map((id) => ({ id, name: id }));
    render(
      <QueryClientProvider client={new QueryClient()}>
        <I18nProvider i18n={i18n}>
          <PluginConnectionSetup
            libraries={libraries}
            presetPlugins={['app.velvetproject.metadata.tmdb']}
            connected={[
              ...libraries.map(({ id }) => ({ libraryId: id, pluginId: selfHosted.manifest.id })),
              { libraryId: 'one', pluginId: fixed.manifest.id },
            ]}
          />
        </I18nProvider>
      </QueryClientProvider>
    );
    await screen.findByLabelText('Metadata plugin');
    expect(screen.getByText(/^Connect across all libraries\./)).toBeTruthy();
    expect(screen.queryByLabelText('Library')).toBeNull();
    expect(screen.queryByRole('option', { name: 'Self Hosted' })).toBeNull();
    expect(screen.queryByRole('option', { name: 'TMDB' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Connect plugin' }));
    await waitFor(() =>
      expect(posts).toEqual([
        '/api/v1/libraries/two/metadata/providers/setup',
        '/api/v1/libraries/three/metadata/providers/setup',
      ])
    );
  });

  it('asks only for what the manifest declares and saves a plugin connection', async () => {
    const posts: Array<{ path: string; body: unknown }> = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const request = input instanceof Request ? input : new Request(String(input));
        const path = new URL(request.url, 'http://localhost').pathname;
        if (path === '/api/v1/extensions') {
          return new Response(JSON.stringify({ items: [selfHosted, fixed] }));
        }
        posts.push({ path, body: await request.json() });
        return new Response(JSON.stringify({ valid: true }));
      })
    );
    if (!i18n.locale) {
      i18n.load('en', {});
      i18n.activate('en');
    }
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <I18nProvider i18n={i18n}>
          <PluginConnectionSetup libraries={[{ id: 'library-1', name: 'Main' }]} />
        </I18nProvider>
      </QueryClientProvider>
    );
    const plugin = await screen.findByLabelText('Metadata plugin');
    expect(screen.queryByLabelText('Base URL')).toBeNull();
    expect(screen.queryByLabelText('API key')).toBeNull();
    expect(screen.getByLabelText('Endpoint')).toHaveAttribute(
      'placeholder',
      'https://api.example.com'
    );
    fireEvent.change(plugin, { target: { value: 'app.velvetproject.metadata.self-hosted' } });
    expect(screen.queryByLabelText('Endpoint')).toBeNull();
    const connect = screen.getByRole('button', { name: 'Connect plugin' });
    expect(connect).toBeDisabled();
    fireEvent.change(screen.getByLabelText('Base URL'), {
      target: { value: 'https://media.example.com/app' },
    });
    fireEvent.change(screen.getByLabelText('API key'), { target: { value: 'instance-key' } });
    fireEvent.click(screen.getByRole('button', { name: 'Check plugin' }));
    expect(await screen.findByText('Plugin ready')).toBeTruthy();
    fireEvent.click(connect);
    await waitFor(() => expect(posts).toHaveLength(2));
    const body = {
      provider: 'plugin',
      pluginId: 'app.velvetproject.metadata.self-hosted',
      apiKey: 'instance-key',
      endpoint: 'https://media.example.com/app',
      acceptTerms: false,
      includeImages: false,
      includeFingerprints: false,
      searchExisting: false,
      localNetwork: false,
      connectionOptions: [],
    };
    expect(posts).toEqual([
      { path: '/api/v1/libraries/library-1/metadata/providers/setup/test', body },
      { path: '/api/v1/libraries/library-1/metadata/providers/setup', body },
    ]);
    await waitFor(() => expect(screen.getByLabelText('API key')).toHaveValue(''));
  });

  it('records the local-network confirmation and connection options', async () => {
    const local = installation(
      'app.velvetproject.metadata.instance',
      'Instance',
      {
        providerEndpointHosts: true,
        administratorBaseUrl: true,
        administratorBaseUrlLocalNetwork: true,
        credentialHandles: ['provider-key'],
      },
      {}
    );
    (local.manifest as { connectionOptions?: unknown }).connectionOptions = [
      { key: 'searchUpstream', label: 'Also search online', description: 'Sends titles.' },
    ];
    const posts: unknown[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const request = input instanceof Request ? input : new Request(String(input));
        if (new URL(request.url, 'http://localhost').pathname === '/api/v1/extensions') {
          return new Response(JSON.stringify({ items: [local] }));
        }
        posts.push(await request.json());
        return new Response(JSON.stringify({ valid: true }));
      })
    );
    if (!i18n.locale) {
      i18n.load('en', {});
      i18n.activate('en');
    }
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <I18nProvider i18n={i18n}>
          <PluginConnectionSetup libraries={[{ id: 'library-1', name: 'Main' }]} />
        </I18nProvider>
      </QueryClientProvider>
    );
    fireEvent.change(await screen.findByLabelText('Base URL'), {
      target: { value: 'https://192.168.1.20' },
    });
    expect(screen.getByText(/refuses public addresses/)).toBeTruthy();
    expect(screen.getByText(/only to this host and port/)).toBeTruthy();
    expect(screen.queryByText(/travel unencrypted/)).toBeNull();
    fireEvent.change(screen.getByLabelText('Base URL'), {
      target: { value: 'http://192.168.1.20:6969' },
    });
    fireEvent.change(screen.getByLabelText('API key'), { target: { value: 'instance-key' } });
    expect(screen.getByText(/travel unencrypted on that network/)).toBeTruthy();
    fireEvent.click(screen.getByLabelText(/Allow a server on my local network/));
    fireEvent.click(screen.getByLabelText(/Also search online/));
    fireEvent.click(screen.getByRole('button', { name: 'Connect plugin' }));
    await waitFor(() => expect(posts).toHaveLength(1));
    expect(posts[0]).toMatchObject({
      endpoint: 'http://192.168.1.20:6969',
      localNetwork: true,
      connectionOptions: ['searchUpstream'],
    });
  });
});
