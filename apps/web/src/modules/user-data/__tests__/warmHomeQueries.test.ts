import { afterEach, expect, it, vi } from 'vitest';
import { queryClient } from '../../../platform/query/client';
import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';
import { warmHomeQueries } from '../module';

afterEach(() => {
  queryClient.clear();
  vi.unstubAllGlobals();
});

it('leaves libraries alone when there is no authenticated session', async () => {
  const request = vi.fn(async () => Response.json({ authenticated: false }));
  vi.stubGlobal('fetch', request);
  await warmHomeQueries();
  expect(request).toHaveBeenCalledTimes(1);
  expect(request).toHaveBeenCalledWith('/auth/user', expect.anything());
});

it('shares the warmed library list with Home', async () => {
  const request = vi.fn(async (input: Request | string) =>
    input === '/auth/user'
      ? Response.json({ authenticated: true, user: { id: 'viewer' } })
      : Response.json({ items: [{ id: 'library' }], nextCursor: null })
  );
  vi.stubGlobal('fetch', request);
  await warmHomeQueries();
  expect(await queryClient.fetchQuery(librariesQueryOptions())).toEqual([{ id: 'library' }]);
  expect(request).toHaveBeenCalledTimes(2);
});
