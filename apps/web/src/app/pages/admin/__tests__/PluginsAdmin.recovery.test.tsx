import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import PluginsAdmin from '../PluginsAdmin';
const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
afterEach(() => vi.unstubAllGlobals());
it('disables a stuck migration, reviews fresh abort evidence after busy/conflict, and enables separately', async () => {
  const timestamp = '2026-11-06T15:04:05.123456789Z';
  let token = 'b'.repeat(64),
    state = 'migrating',
    resolved = false,
    attempts = 0;
  const actions: string[] = [],
    bodies: unknown[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (request: Request) => {
      const path = new URL(request.url).pathname;
      if (path.endsWith('/disable')) {
        actions.push('disable');
        state = 'disabled';
        return json({});
      }
      if (path.endsWith('/invocation/abort')) {
        actions.push('abort');
        bodies.push(await request.json());
        attempts++;
        if (attempts === 1) return json({ error: { code: 'extension_recovery_busy' } }, 409);
        if (attempts === 2) {
          token = 'c'.repeat(64);
          return json({ error: { code: 'extension_recovery_conflict' } }, 409);
        }
        resolved = true;
        return json({ outcome: 'aborted_preserving_effects', stateAtResolution: 'disabled' });
      }
      if (path.endsWith('/enable')) {
        actions.push('enable');
        state = 'enabled';
        return json({});
      }
      if (path === '/api/v1/extensions')
        return json({
          items: [
            {
              manifest: {
                id: 'app.velvetproject.people-identification',
                name: 'People fixture',
                version: '1.0',
                permissions: ['tasks:run'],
                migrations: [],
              },
              digest: 'a'.repeat(64),
              state,
              updatedAt: timestamp,
              grantedPermissions: ['tasks:run'],
              appliedMigrations: [],
              ...(state === 'disabled' && !resolved
                ? {
                    invocationRecovery: {
                      status: 'required',
                      phase: 'resume',
                      journalToken: token,
                    },
                  }
                : {}),
            },
          ],
        });
      return json({ items: [] });
    })
  );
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
  fireEvent.click(await screen.findByRole('button', { name: 'Disable plugin' }));
  await screen.findByRole('button', { name: 'Abort unfinished invocation' });
  expect(screen.getByRole('switch', { name: 'Enable People fixture' })).toBeDisabled();
  for (let index = 0; index < 3; index++) {
    fireEvent.click(screen.getByRole('button', { name: 'Abort unfinished invocation' }));
    const dialog = screen.getByRole('dialog', { name: 'Abort unfinished invocation' });
    const confirm = within(dialog).getByRole('button', { name: 'Abort and keep effects' });
    expect(confirm).toBeDisabled();
    expect(
      within(dialog).getByText(/Existing plugin data and broker changes are kept/)
    ).toBeInTheDocument();
    fireEvent.click(
      within(dialog).getByRole('checkbox', {
        name: 'I acknowledge that effects are preserved and work may be incomplete.',
      })
    );
    fireEvent.click(confirm);
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  }
  expect(bodies).toEqual(
    ['b', 'b', 'c'].map((letter) => ({
      expectedDigest: 'a'.repeat(64),
      expectedUpdatedAt: timestamp,
      journalToken: letter.repeat(64),
      acknowledgePreservedEffects: true,
    }))
  );
  expect(actions).toEqual(['disable', 'abort', 'abort', 'abort']);
  const enable = screen.getByRole('switch', { name: 'Enable People fixture' });
  await waitFor(() => expect(enable).not.toBeDisabled());
  expect(enable).toHaveAttribute('aria-checked', 'false');
  fireEvent.click(enable);
  await waitFor(() => expect(actions.at(-1)).toBe('enable'));
});

it('shows a quarantined event subscriber and requires explicit discard acknowledgment', async () => {
  const submitted: unknown[] = [];
  let resolved = false;
  vi.stubGlobal(
    'fetch',
    vi.fn(async (request: Request) => {
      const path = new URL(request.url).pathname;
      if (path.endsWith('/events/gap/resolve')) {
        submitted.push(await request.json());
        resolved = true;
        return json({});
      }
      if (path === '/api/v1/extensions')
        return json({
          items: [
            {
              manifest: {
                id: 'app.velvetproject.events',
                name: 'Events fixture',
                version: '1.0',
                permissions: ['events:read'],
                migrations: [],
              },
              digest: 'a'.repeat(64),
              state: 'enabled',
              updatedAt: '2026-11-06T15:04:05Z',
              grantedPermissions: ['events:read'],
              appliedMigrations: [],
              eventQueueGap: {
                reason: 'retained_bytes',
                firstEventDigest: 'b'.repeat(64),
                firstSequence: 37,
                detectedAt: '2026-11-06T15:04:05Z',
                pendingCount: 36,
                deadCount: 1,
                retainedBytes: 33554432,
                ...(resolved ? { resolvedAt: '2026-11-06T15:05:00Z' } : {}),
              },
            },
          ],
        });
      return json({ items: [] });
    })
  );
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
  expect(await screen.findByText(/Event delivery is paused for this plugin/)).toBeInTheDocument();
  fireEvent.click(screen.getByRole('button', { name: 'Review event delivery gap' }));
  const dialog = screen.getByRole('dialog', { name: 'Resolve event delivery gap' });
  const confirm = within(dialog).getByRole('button', {
    name: 'Discard queued events and resume delivery',
  });
  expect(confirm).toBeDisabled();
  fireEvent.click(
    within(dialog).getByRole('checkbox', {
      name: /I acknowledge that these events will be discarded/,
    })
  );
  fireEvent.click(confirm);
  await waitFor(() =>
    expect(submitted).toEqual([
      {
        expectedFirstEventDigest: 'b'.repeat(64),
        acknowledgeDiscardedEvents: true,
      },
    ])
  );
  expect(
    await screen.findByText(/A previous event delivery gap was acknowledged/)
  ).toBeInTheDocument();
});
