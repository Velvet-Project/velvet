import { render, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { describe, expect, it, vi } from 'vitest';

import { queryClient as appQueryClient } from '../../../platform/query/client';
import { queryKeys } from '../../../platform/query/keys';
import {
  forgetLinkProvenance,
  isLinkProvenanceQuery,
} from '../../../platform/query/linkProvenance';

vi.mock('../../../platform/velvet/playbackCleanup', () => ({ clearPlaybackSessions: vi.fn() }));
vi.mock('../../../utils/favorites', () => ({
  hydrateFavoritesCache: vi.fn(async () => ({})),
  moveBrowserFavoritesToCore: vi.fn(async () => false),
}));
vi.mock('../../../utils/userPreferences', () => ({
  loadPreferencesFromCore: vi.fn(async () => ({})),
  migratePreferencesToCore: vi.fn(async () => undefined),
}));
vi.mock('../../../modules/user-data/viewingHistory', () => ({
  hydrateViewingHistory: vi.fn(async () => undefined),
  moveBrowserHistoryToCore: vi.fn(async () => false),
}));
vi.mock('../../../platform/query/playlistQueryOptions', () => ({
  moveBrowserPlaylistsToCore: vi.fn(async () => false),
}));
vi.mock('../../../config/runtime', () => ({
  configService: { getConfigSync: () => ({ VITE_DISABLE_AUTH: 'false' }) },
}));

const provenance = [
  {
    id: 'performer-1',
    name: 'Performer',
    linkSource: { kind: 'provider', providerName: 'StashDB', noLongerReturned: false },
  },
];

const sessionResponse = (roles: string[]) =>
  new Response(
    JSON.stringify({
      authenticated: true,
      user: { id: 'user-1', sub: 'user-1', issuer: 'https://id.example', name: 'User', roles },
    }),
    { status: 200, headers: { 'Content-Type': 'application/json' } }
  );

describe('link provenance cache', () => {
  it('names the queries that carry provenance and drops only those', async () => {
    expect(
      isLinkProvenanceQuery(queryKeys.canonicalSceneRelationships('scene-1', 'performer'))
    ).toBe(true);
    expect(isLinkProvenanceQuery(queryKeys.sceneLinkReviews('library-1', 'p', 'scene-1'))).toBe(
      true
    );
    expect(isLinkProvenanceQuery(queryKeys.canonicalScene('scene-1'))).toBe(false);
    const client = new QueryClient();
    client.setQueryData(queryKeys.canonicalSceneRelationships('scene-1', 'performer'), provenance);
    client.setQueryData(queryKeys.canonicalScene('scene-1'), { id: 'scene-1' });
    await forgetLinkProvenance(client);
    expect(client.getQueryData(queryKeys.canonicalSceneRelationships('scene-1', 'performer'))).toBe(
      undefined
    );
    expect(client.getQueryData(queryKeys.canonicalScene('scene-1'))).toEqual({ id: 'scene-1' });
  });

  it('drops cached provenance when the signed-in account stops being an administrator', async () => {
    let roles = ['admin'];
    global.fetch = vi.fn(async () => sessionResponse(roles));
    appQueryClient.clear();
    const { SessionAuthProvider } = await import('../SessionAuthProvider');
    render(
      <QueryClientProvider client={appQueryClient}>
        <SessionAuthProvider>
          <div>ready</div>
        </SessionAuthProvider>
      </QueryClientProvider>
    );
    await waitFor(() => expect(appQueryClient.getQueryData(queryKeys.session())).toBeTruthy());
    const key = queryKeys.canonicalSceneRelationships('scene-1', 'performer');
    appQueryClient.setQueryData(key, provenance);

    roles = ['user'];
    await appQueryClient.invalidateQueries({ queryKey: queryKeys.session() });
    await waitFor(() => expect(appQueryClient.getQueryData(key)).toBe(undefined));
  });

  it('drops cached provenance when another tab reports an account change', async () => {
    // This tab's session answer stays the same, so only the cross-tab signal can drop it.
    global.fetch = vi.fn(async () => sessionResponse(['admin']));
    appQueryClient.clear();
    const { SessionAuthProvider } = await import('../SessionAuthProvider');
    const { publishAccountChange } = await import('../../../modules/user-data/accountBuckets');
    const view = render(
      <QueryClientProvider client={appQueryClient}>
        <SessionAuthProvider>
          <div>ready</div>
        </SessionAuthProvider>
      </QueryClientProvider>
    );
    await waitFor(() => expect(appQueryClient.getQueryData(queryKeys.session())).toBeTruthy());
    const key = queryKeys.canonicalSceneRelationships('scene-1', 'performer');
    const reviews = queryKeys.sceneLinkReviews('library-1', 'provider-1', 'scene-1');
    appQueryClient.setQueryData(key, provenance);
    appQueryClient.setQueryData(reviews, []);

    publishAccountChange();
    await waitFor(() => expect(appQueryClient.getQueryData(key)).toBe(undefined));
    expect(appQueryClient.getQueryData(reviews)).toBe(undefined);
    view.unmount();
  });
});
