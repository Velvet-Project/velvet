import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import FirstRunPluginSetup from '../FirstRunPluginSetup';

const version = (value: string) => ({
  version: value,
  minServerVersion: '0.1.0',
  url: `${value}.vpkg`,
  sha256: '0'.repeat(64),
  releasedAt: '2026-10-06T00:00:00Z',
  changelog: 'Test',
});
const userData = {
  sourceId: 'official',
  id: 'app.velvetproject.user-data',
  name: 'User data',
  description: 'Continue watching, favorites and resume positions.',
  versions: [version('0.1.0'), version('0.2.0')],
  installedVersion: '',
  updateAvailable: false,
  classification: 'recommended',
  permissions: ['user-data:store'],
  review: { inReview: true, privacyRisk: 'high', sensitiveData: true, adminConsent: true },
};
const deovr = {
  sourceId: 'official',
  id: 'app.velvetproject.protocol-deovr',
  name: 'DeoVR',
  description: 'DeoVR headset support.',
  versions: [version('0.1.0')],
  installedVersion: '',
  updateAvailable: false,
  classification: 'optional',
  permissions: ['catalog:read'],
};

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

interface ServerOptions {
  setup?: { state: string; offer: boolean };
  plugins?: unknown[];
  /** Catalog answers in order; the last one repeats. */
  catalogStatus?: number | number[];
  failedSources?: string[];
}

/** A Velvet Server answering the setup step, the plugin catalog, and its two commands. */
const stubServer = ({
  setup = { state: 'pending', offer: true },
  plugins = [userData, deovr],
  catalogStatus = 200,
  failedSources,
}: ServerOptions = {}) => {
  const commands: { path: string; body: unknown }[] = [];
  const catalogAnswers = [catalogStatus].flat();
  const fetchMock = vi.fn(async (request: Request) => {
    const path = new URL(request.url).pathname;
    if (path === '/api/v1/plugins/setup') return json(setup);
    if (path === '/api/v1/plugins') {
      const status = catalogAnswers.length > 1 ? catalogAnswers.shift()! : catalogAnswers[0];
      return status === 200
        ? json({ items: plugins, ...(failedSources ? { failedSources } : {}) })
        : json(
            {
              error: {
                code: 'plugin_source_failed',
                message: 'unreachable',
                details: { sourceId: 'official' },
              },
            },
            status
          );
    }
    if (path === '/api/v1/plugins/setup/skip') {
      commands.push({ path, body: null });
      return json({ state: 'skipped', offer: false });
    }
    if (path === '/api/v1/plugins/setup/confirm') {
      const body = (await request.json()) as {
        selections: { extensionId: string; version: string }[];
      };
      commands.push({ path, body });
      return json({
        status: { state: 'completed', offer: false },
        results: body.selections.map((selection) => ({
          extensionId: selection.extensionId,
          version: selection.version,
          outcome: 'enabled',
          state: 'enabled',
        })),
      });
    }
    return json({ error: { code: 'unknown_operation', message: 'unknown' } }, 404);
  });
  vi.stubGlobal('fetch', fetchMock);
  return commands;
};

const mount = () =>
  render(
    <QueryClientProvider
      client={
        new QueryClient({
          defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
        })
      }
    >
      <FirstRunPluginSetup />
    </QueryClientProvider>
  );

describe('First-run plugin setup', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('selects one recommended source and remembers an explicit opt-out', async () => {
    const plugin = { ...deovr, classification: 'recommended' };
    stubServer({ plugins: [plugin, { ...plugin, sourceId: 'mirror' }] });
    mount();
    const [first, second] = await screen.findAllByRole('checkbox', { name: 'Install DeoVR' });
    expect(first).toBeChecked();
    expect(second).not.toBeChecked();
    fireEvent.click(second);
    expect(first).not.toBeChecked();
    expect(second).toBeChecked();
    fireEvent.click(second);
    expect(first).not.toBeChecked();
    expect(second).not.toBeChecked();
  });

  it('shows the short TMDB name even when the catalog still uses the old label', async () => {
    stubServer({
      plugins: [{ ...deovr, id: 'app.velvetproject.metadata.tmdb', name: 'TMDB Metadata' }],
    });
    mount();
    expect(await screen.findByRole('checkbox', { name: 'Install TMDB' })).toBeVisible();
    expect(screen.getByText('TMDB')).toBeVisible();
  });

  it('keeps private offers opt-in even if the publisher recommends them', async () => {
    stubServer({ plugins: [{ ...deovr, private: true, classification: 'recommended' }] });
    mount();
    expect(await screen.findByText('Private')).toBeVisible();
    expect(screen.getByRole('checkbox', { name: 'Install DeoVR' })).not.toBeChecked();
  });

  it('leaves user data unselected even when recommended and shows its permissions', async () => {
    stubServer();
    mount();
    const recommended = await screen.findByRole('checkbox', { name: 'Install User data' });
    expect(recommended).not.toBeChecked();
    expect(screen.getByText('In review')).toBeVisible();
    expect(screen.getByRole('dialog', { name: 'Set up plugins' })).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'Install DeoVR' })).not.toBeChecked();
    expect(screen.getByText('Permissions: user-data:store')).toBeInTheDocument();
    expect(screen.getByText(/Handles sensitive data \(privacy risk: high\)/)).toBeInTheDocument();
    expect(screen.getByText(/Version 0\.2\.0/)).toBeInTheDocument();
  });

  it.each([false, true])(
    'installs exactly the selected plugins with separate server storage consent (%s)',
    async (serverStorage) => {
      const commands = stubServer();
      mount();
      fireEvent.click(await screen.findByRole('checkbox', { name: 'Install User data' }));
      fireEvent.click(screen.getByRole('checkbox', { name: 'Install DeoVR' }));
      const storage = screen.getByRole('checkbox', { name: /^Store user data on this server/ });
      expect(storage).not.toBeChecked();
      fireEvent.click(storage);
      const plugin = screen.getByRole('checkbox', { name: 'Install User data' });
      fireEvent.click(plugin);
      fireEvent.click(plugin);
      expect(storage).not.toBeChecked();
      if (serverStorage) fireEvent.click(storage);
      expect(commands).toEqual([]);
      fireEvent.click(screen.getByRole('button', { name: 'Install and enable 2 plugins' }));
      await screen.findByRole('list', { name: 'Plugin setup results' });
      expect(commands).toEqual([
        {
          path: '/api/v1/plugins/setup/confirm',
          body: {
            selections: [
              {
                sourceId: 'official',
                extensionId: 'app.velvetproject.user-data',
                version: '0.2.0',
                permissions: serverStorage ? ['user-data:store'] : [],
                ...(serverStorage ? { acknowledgeStorage: true } : {}),
                sensitiveData: true,
              },
              {
                sourceId: 'official',
                extensionId: 'app.velvetproject.protocol-deovr',
                version: '0.1.0',
                permissions: ['catalog:read'],
                sensitiveData: false,
              },
            ],
          },
        },
      ]);
      expect(screen.getAllByText(/Installed and enabled/)).toHaveLength(2);
      fireEvent.click(screen.getByRole('button', { name: 'Done' }));
      await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    }
  );

  it('does not include user data when the administrator selects another plugin', async () => {
    const commands = stubServer();
    mount();
    await screen.findByRole('checkbox', { name: 'Install User data' });
    expect(screen.getByRole('button', { name: 'Install and enable 0 plugins' })).toBeDisabled();
    fireEvent.click(screen.getByRole('checkbox', { name: 'Install DeoVR' }));
    fireEvent.click(screen.getByRole('button', { name: 'Install and enable 1 plugin' }));
    await screen.findByRole('list', { name: 'Plugin setup results' });
    const [confirm] = commands as { body: { selections: { extensionId: string }[] } }[];
    expect(confirm.body.selections.map((selection) => selection.extensionId)).toEqual([
      'app.velvetproject.protocol-deovr',
    ]);
  });

  it('shows Installing and ignores Escape while the install is pending', async () => {
    const commands = stubServer();
    const serverFetch = globalThis.fetch;
    let releaseConfirm: () => void = () => {};
    const confirmGate = new Promise<void>((resolve) => {
      releaseConfirm = resolve;
    });
    vi.stubGlobal('fetch', async (request: Request) => {
      if (new URL(request.url).pathname === '/api/v1/plugins/setup/confirm') await confirmGate;
      return serverFetch(request);
    });
    mount();
    fireEvent.click(await screen.findByRole('checkbox', { name: 'Install DeoVR' }));
    fireEvent.click(screen.getByRole('button', { name: 'Install and enable 1 plugin' }));

    const installing = await screen.findByRole('button', { name: 'Installing…' });
    expect(installing).toBeDisabled();
    fireEvent.keyDown(installing, { key: 'Escape' });
    expect(screen.getByRole('dialog', { name: 'Set up plugins' })).toBeInTheDocument();
    expect(commands.some((command) => command.path === '/api/v1/plugins/setup/skip')).toBe(false);

    releaseConfirm();
    await screen.findByRole('list', { name: 'Plugin setup results' });
    expect(commands.map((command) => command.path)).toEqual(['/api/v1/plugins/setup/confirm']);
  });

  it('records "Later" as a skip and closes without installing', async () => {
    const commands = stubServer();
    mount();
    fireEvent.click(await screen.findByRole('button', { name: 'Later' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(commands).toEqual([{ path: '/api/v1/plugins/setup/skip', body: null }]);
  });

  it('explains when no plugins are available yet and still lets the step finish', async () => {
    const commands = stubServer({ plugins: [] });
    mount();
    expect(await screen.findByText(/No plugins are available yet/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Continue' }));
    await waitFor(() =>
      expect(commands).toEqual([{ path: '/api/v1/plugins/setup/skip', body: null }])
    );
  });

  it('shows an unreachable catalog as an error with Retry, not as no plugins', async () => {
    const commands = stubServer({ catalogStatus: [503, 200] });
    mount();
    expect(await screen.findByText('The plugin catalog could not be loaded.')).toBeInTheDocument();
    expect(screen.getByText(/official/)).toBeInTheDocument();
    expect(screen.queryByText(/No plugins are available yet/)).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Install and enable/ })).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    expect(await screen.findByRole('checkbox', { name: 'Install User data' })).not.toBeChecked();
    expect(commands).toEqual([]);
  });

  it('closes a failed catalog without using up the one-time step', async () => {
    const commands = stubServer({ catalogStatus: 503 });
    mount();
    await screen.findByText('The plugin catalog could not be loaded.');
    fireEvent.click(screen.getByRole('button', { name: 'Close plugin setup' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(commands).toEqual([]);
  });

  it('closes the plugin list without recording a skip', async () => {
    const commands = stubServer();
    mount();
    await screen.findByRole('checkbox', { name: 'Install User data' });
    fireEvent.click(screen.getByRole('button', { name: 'Close plugin setup' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(commands).toEqual([]);
  });

  it('names the sources a partial catalog is missing and offers Retry', async () => {
    const commands = stubServer({ plugins: [deovr], failedSources: ['community'] });
    mount();
    expect(
      await screen.findByText(
        'Some plugin sources could not be reached, so their plugins are not listed: community'
      )
    ).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'Install DeoVR' })).not.toBeChecked();
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await waitFor(() => expect(screen.getByRole('button', { name: 'Retry' })).not.toBeDisabled());
    expect(commands).toEqual([]);
  });

  it('does not call a partial catalog with no plugins empty', async () => {
    stubServer({ plugins: [], failedSources: ['official'] });
    mount();
    expect(
      await screen.findByText(
        'Some plugin sources could not be reached, so their plugins are not listed: official'
      )
    ).toBeInTheDocument();
    expect(screen.queryByText(/No plugins are available yet/)).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Retry' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Later' })).toBeInTheDocument();
  });

  it('stays hidden once the step is finished or a plugin is installed', async () => {
    const fetchMock = vi.fn(async () => json({ state: 'pending', offer: false }));
    vi.stubGlobal('fetch', fetchMock);
    mount();
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });
});
