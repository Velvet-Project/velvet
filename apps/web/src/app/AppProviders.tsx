import React from 'react';
import ReleaseFollowingPoller from '../components/ReleaseFollowingPoller';
import { PersistQueryClientProvider } from '@tanstack/react-query-persist-client';
import { SessionAuthProvider } from './context/SessionAuthProvider';
import { SettingsProvider } from './context/SettingsProvider';
import { SurfaceProvider } from './context/SurfaceProvider';
import { CollectionsProvider } from './context/CollectionsProvider';
import { FavoritesProvider } from './context/FavoritesProvider';
import { queryClient } from '../platform/query/client';
import { createQueryPersistenceOptions } from '../platform/query/persistence';
import { LinguiAppProvider } from '../i18n/LinguiAppProvider';
import { ClientPolicyProvider } from './context/ClientPolicyProvider';
import { SceneCardProgressProvider } from './context/SceneCardProgressProvider';

const queryPersistenceOptions = createQueryPersistenceOptions({
  appVersion: import.meta.env.VITE_APP_VERSION || import.meta.env.MODE || 'unknown',
  buildId: import.meta.env.VITE_BUILD_ID,
});

export const AppProviders: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  return (
    <LinguiAppProvider>
      <SurfaceProvider>
        <PersistQueryClientProvider client={queryClient} persistOptions={queryPersistenceOptions}>
          <SessionAuthProvider>
            <ClientPolicyProvider>
              <SettingsProvider>
                <CollectionsProvider>
                  <ReleaseFollowingPoller />
                  <FavoritesProvider>
                    <SceneCardProgressProvider>{children}</SceneCardProgressProvider>
                  </FavoritesProvider>
                </CollectionsProvider>
              </SettingsProvider>
            </ClientPolicyProvider>
          </SessionAuthProvider>
        </PersistQueryClientProvider>
      </SurfaceProvider>
    </LinguiAppProvider>
  );
};
