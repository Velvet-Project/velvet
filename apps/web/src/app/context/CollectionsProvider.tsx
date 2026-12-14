import React, { createContext, useContext } from 'react';
import { useUserDataCollections } from '../../modules/user-data/userDataHome';
import { useSessionAuth } from './SessionAuthProvider';
import { useSettings } from './SettingsProvider';

interface CollectionsAvailability {
  initializing?: boolean;
  available: boolean;
  isLoading: boolean;
  retry?: () => void;
  throttled?: boolean;
  offline?: boolean;
  retryAt?: number;
}

const CollectionsContext = createContext<CollectionsAvailability>({
  available: false,
  isLoading: false,
});

// User Data Home owns availability; the provider shares it without an observer per card.
export function CollectionsProvider({ children }: { children: React.ReactNode }) {
  const { recommendationMode } = useSettings();
  const { initialUserDataPending, isLoading, user } = useSessionAuth();
  // Capability data can arrive before the initial session has an account to read for.
  const initializing = initialUserDataPending || (isLoading && !user);
  const availability = useUserDataCollections(recommendationMode !== 'off');
  return (
    <CollectionsContext.Provider value={{ ...availability, initializing }}>
      {children}
    </CollectionsContext.Provider>
  );
}

// No query observer per card: the application provider owns capability refreshes.
// eslint-disable-next-line react-refresh/only-export-components
export const useCollectionsAvailability = (): CollectionsAvailability =>
  useContext(CollectionsContext);
