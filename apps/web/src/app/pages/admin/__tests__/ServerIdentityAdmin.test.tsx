import { fireEvent, render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, expect, it, vi } from 'vitest';
import ServerIdentityAdmin from '../ServerIdentityAdmin';
import { queryKeys } from '../../../../platform/query/keys';

afterEach(() => vi.restoreAllMocks());

it('loads the server name, keeps it to 64 characters, and saves it trimmed', async () => {
  const saved: unknown[] = [];
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const request =
      input instanceof Request
        ? input
        : new Request(new URL(String(input), 'http://localhost'), init);
    expect(new URL(request.url).pathname).toBe('/api/v1/admin/server-identity');
    if (request.method === 'PUT') {
      const body = await request.json();
      saved.push(body);
      return Response.json(body);
    }
    return Response.json({ serverName: 'Den' });
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(queryKeys.serverName(), 'Den');
  render(
    <QueryClientProvider client={client}>
      <ServerIdentityAdmin />
    </QueryClientProvider>
  );

  const name = await screen.findByRole('textbox', { name: 'Name' });
  expect(name).toHaveValue('Den');
  const save = screen.getByRole('button', { name: 'Save' });
  expect(save).toBeDisabled();

  fireEvent.change(name, { target: { value: 'é'.repeat(65) } });
  expect(name).toHaveAttribute('aria-invalid', 'true');
  expect(name).toHaveAccessibleDescription('Use at most 64 characters.');
  expect(save).toBeDisabled();

  fireEvent.change(name, { target: { value: '  Living room  ' } });
  expect(name).not.toHaveAttribute('aria-invalid');
  fireEvent.click(save);
  expect(await screen.findByRole('status')).toHaveTextContent('Saved');
  expect(saved).toEqual([{ serverName: 'Living room' }]);
  expect(name).toHaveValue('Living room');
  // The top bar reads the new name.
  expect(client.getQueryState(queryKeys.serverName())?.isInvalidated).toBe(true);
});
