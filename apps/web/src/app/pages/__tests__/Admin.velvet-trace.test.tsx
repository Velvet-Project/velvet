import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { i18n } from '@lingui/core';
import { I18nProvider } from '@lingui/react';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import Admin from '../Admin';

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: { roles: ['admin'] }, isLoading: false }),
}));

describe('Admin Velvet cutover trace', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    window.history.replaceState(null, '', '/');
  });

  it.each([
    ['is loading', () => new Promise<Response>(() => {}), 'Loading library…'],
    ['failed', async () => new Response('{}', { status: 503 }), 'The library could not be loaded.'],
    [
      'is empty',
      async () => new Response(JSON.stringify({ items: [], nextCursor: null })),
      /^Add a library in/,
    ],
  ])('never asks to select a library while the list %s', async (_state, answer, text) => {
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL) =>
        new URL((input as Request).url).pathname === '/api/v1/libraries'
          ? answer()
          : Promise.resolve(new Response('{}', { status: 503 }))
      )
    );
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <I18nProvider i18n={i18n}>
          <TanStackRouterTestProvider initialEntries={['/admin']}>
            <Admin />
          </TanStackRouterTestProvider>
        </I18nProvider>
      </QueryClientProvider>
    );
    fireEvent.click(await screen.findByRole('link', { name: 'Processing' }));
    await waitFor(() =>
      expect(screen.getAllByText(text).some((node) => !node.closest('[hidden]'))).toBe(true)
    );
    fireEvent.click(screen.getAllByRole('link', { name: 'Review inbox' })[0]);
    const inbox = (await screen.findByRole('heading', { name: 'Review inbox' })).closest(
      'section'
    )!;
    expect(await within(inbox).findByText(text)).toBeVisible();
    expect(screen.queryByText(/^Select a library/)).toBeNull();
    if (_state === 'is empty')
      expect(within(inbox).getByRole('link', { name: 'Library' })).toHaveAttribute(
        'href',
        '#libraries'
      );
    if (_state !== 'failed') return;
    // Try again selects the library, and the section goes on by itself.
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) =>
        new URL((input as Request).url).pathname === '/api/v1/libraries'
          ? new Response(
              JSON.stringify({
                items: [{ id: 'library-1', name: 'Library', createdAt: 'now', updatedAt: 'now' }],
                nextCursor: null,
              })
            )
          : new Response('{}', { status: 503 })
      )
    );
    fireEvent.click(await within(inbox).findByRole('button', { name: 'Try again' }));
    await waitFor(() => expect(within(inbox).queryByText(text)).toBeNull());
    expect(
      await within(inbox).findByRole('combobox', { name: /filter|show|status/i })
    ).toBeVisible();
  });

  it('assembles operations without issuing a Stash route, ID, path, or credential request', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const request = input as Request;
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/libraries') {
        return new Response(
          JSON.stringify({
            items: [{ id: 'library-1', name: 'Library', createdAt: 'now', updatedAt: 'now' }],
            nextCursor: null,
          })
        );
      }
      if (path === '/api/v1/libraries/library-1/catalog-import' && request.method === 'POST') {
        return new Response(
          JSON.stringify({
            applied: false,
            resumed: false,
            sceneCount: 1,
            entityCount: 0,
            imageCount: 0,
            galleryCount: 0,
            conflicts: [],
            missingBlobSha256: [],
            resolvedLocations: 0,
            metadataLookupCount: 0,
          }),
          { headers: { 'Content-Type': 'application/json' } }
        );
      }
      return new Response(
        JSON.stringify({ error: { code: 'unavailable', message: 'Temporarily unavailable.' } }),
        { status: 503 }
      );
    });
    vi.stubGlobal('fetch', fetchMock);
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <I18nProvider i18n={i18n}>
          <TanStackRouterTestProvider initialEntries={['/admin']}>
            <Admin />
          </TanStackRouterTestProvider>
        </I18nProvider>
      </QueryClientProvider>
    );

    fireEvent.click(await screen.findByRole('link', { name: 'Import / export' }));
    // Wait for Import / export to select the library, which is what enables Preview import.
    const transfer = within(
      (await screen.findByRole('heading', { name: 'Import / export' })).closest('section')!
    );
    await waitFor(() =>
      expect(transfer.getByRole('button', { name: 'Download catalog backup' })).toBeEnabled()
    );
    // With one library, no section offers a choice of library.
    expect(screen.queryByRole('combobox', { name: 'Library', hidden: true })).toBeNull();
    expect(screen.getByRole('link', { name: 'Plugins' })).toHaveAttribute('href', '#plugins');
    fireEvent.click(screen.getByRole('link', { name: 'Plugins' }));
    expect(await screen.findByRole('heading', { name: 'Plugins' })).toBeInTheDocument();
    fireEvent.click(screen.getByRole('link', { name: 'Import / export' }));
    fireEvent.change(screen.getByLabelText('Import catalog backup'), {
      target: {
        files: [
          new File([JSON.stringify({ manifest: {}, scenes: [] })], 'catalog.json', {
            type: 'application/json',
          }),
        ],
      },
    });
    await screen.findByText('catalog.json');
    fireEvent.click(screen.getByText('Advanced import options'));
    fireEvent.change(screen.getByLabelText('Source ID remaps'), {
      target: { value: 'source-old=source-new' },
    });
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Preview import' })).not.toBeDisabled()
    );
    fireEvent.click(screen.getByRole('button', { name: 'Preview import' }));
    expect(await screen.findByRole('heading', { name: 'Import preview' })).toBeTruthy();
    for (const [input] of fetchMock.mock.calls) {
      const request = input as Request;
      const body = request.body ? await request.clone().text() : '';
      const serialized = `${request.url}\n${[...request.headers].map(([key, value]) => `${key}:${value}`).join('\n')}\n${body}`;
      expect(new URL(request.url).pathname).toMatch(/^\/api\/v1\//);
      expect(serialized).not.toMatch(/\/api\/graphql|\/media\/|stash-api-key|stash.*credential/i);
    }
  });
});
