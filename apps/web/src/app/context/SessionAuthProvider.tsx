/* eslint-disable react-refresh/only-export-components */
import React, {
  createContext,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useLayoutEffect,
  useSyncExternalStore,
} from 'react';
import { type QueryClient, useQuery, useQueryClient } from '@tanstack/react-query';
import { signInPreferences } from '../../modules/user-data/module';
import { loadPreferencesFromCore } from '../../utils/userPreferences';
import { hydrateViewingHistory } from '../../modules/user-data/viewingHistory';
import { learnClearGenerationsAtSignIn } from '../../modules/user-data/clearGenerations';
import { configService } from '../../config/runtime';
import { ACCOUNT_DATA_QUERY_ROOTS, queryKeys } from '../../platform/query/keys';
import { retireAccountQueries, retireUnwatchedScenes } from '../../platform/query/accountQueries';
import {
  forgetAccountDigest,
  forgetUnsentResume,
  knownSubjectDigest,
  lastAccountDigest,
  publishAccountChange,
  resolveAccountDigest,
  subscribeAccountChanges,
} from '../../modules/user-data/accountBuckets';
import {
  beginSessionVerification,
  sessionAuthQueryOptions,
  sessionVerifying,
  subscribeSessionVerification,
  type SessionUser,
} from '../../platform/query/sessionAuthQueryOptions';
import { ACCOUNT_CHECK_EVENT } from '../../platform/auth/accountCheck';
import { sanitizeBrowserReturnTo } from '../../platform/auth/returnTo';
import { clearLoginAttempt } from '../../platform/auth/loginAttempt';
import { submitLogout } from '../../platform/auth/logout';
import { clearPlaybackSessions } from '../../platform/velvet/playbackCleanup';
import { accountPin, accountSubject } from '../../platform/query/accountSubject';
import { forgetLinkProvenance, linkProvenanceViewer } from '../../platform/query/linkProvenance';
import { hasAdminAccess } from '../../platform/admin/access';
import {
  beginOfflineLogout,
  observeOfflineAccount,
  retireOfflineAccount,
  finishOfflineAccountRetirement,
  accountEpoch,
  subscribeAccountEpoch,
} from '../../modules/user-data/accountSync';
import { signingOut } from '../../modules/user-data/accountState';
import SignOutWatch from '../../components/SignOutWatch';

const debugLog = (...args: unknown[]) => {
  if (import.meta.env.DEV) {
    console.log(...args);
  }
};

interface SessionAuthContextType {
  user: SessionUser | null;
  isAuthenticated: boolean;
  isLoading: boolean;
  initialUserDataPending?: boolean;
  login: (returnTo?: string) => void;
  logout: () => void;
}

const SessionAuthContext = createContext<SessionAuthContextType | undefined>(undefined);

// A retirement is a session fact: the session is verified again before anything treats it as
// signed in or out. The cached session is kept until /auth/user answers (protected routes wait
// meanwhile); a lookup that fails then answers signed-out rather than the retired account.
const verifySession = (
  client: QueryClient,
  reason: 'retirement' | 'check' | 'account-change'
): void => {
  const wasVerifying = sessionVerifying();
  const requiresFreshAnswer = reason !== 'check';
  if (requiresFreshAnswer || !wasVerifying) beginSessionVerification();
  const filters = { queryKey: queryKeys.session() };
  // A lookup that already settled can still be finishing in the query cache. It can no
  // longer see the new generation, so cancel it before refetching for newer evidence.
  if (requiresFreshAnswer && !wasVerifying) void client.cancelQueries(filters);
  void client.invalidateQueries(filters, { cancelRefetch: false });
};

export const SessionAuthProvider: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const client = useQueryClient();
  const [loadedUser, setLoadedUser] = React.useState<string | null>(null);
  const migratedUserId = useRef<string | null>(null);

  const authDisabled = configService.getConfigSync().VITE_DISABLE_AUTH === 'true';
  const sessionQuery = useQuery({ ...sessionAuthQueryOptions(), enabled: !authDisabled });
  const user = useMemo(
    () =>
      authDisabled
        ? {
            id: 'dev-user',
            email: 'local@localhost',
            name: 'Local User',
            authDisabled: true,
          }
        : (sessionQuery.data ?? null),
    [authDisabled, sessionQuery.data]
  );
  const verifying = useSyncExternalStore(
    subscribeSessionVerification,
    sessionVerifying,
    sessionVerifying
  );
  // Signing out, the session stays unknown until the page is gone, so no route acts on it.
  const leaving = useSyncExternalStore(subscribeAccountEpoch, signingOut, signingOut);
  const isLoading = !authDisabled && (sessionQuery.isPending || verifying || leaving);
  // A retirement moves the account epoch; the session is then observed again even when a
  // refetch returns the very same user object. While it is verified, or signing out, it is not.
  const accountEpochNow = useSyncExternalStore(subscribeAccountEpoch, accountEpoch, accountEpoch);
  useLayoutEffect(() => {
    if (!isLoading) observeOfflineAccount(accountSubject(user), accountPin(user));
  }, [isLoading, user, accountEpochNow]);

  useLayoutEffect(
    () =>
      subscribeAccountEpoch(() => {
        for (const root of ACCOUNT_DATA_QUERY_ROOTS) retireAccountQueries(client, root);
        retireUnwatchedScenes(client);
      }),
    [client]
  );

  // Link provenance is administrator-only. When the account or its role changes,
  // drop provenance-bearing answers cached for the previous one.
  const provenanceViewer = linkProvenanceViewer(accountSubject(user), hasAdminAccess(user));
  const previousProvenanceViewer = useRef<string | null>(null);
  useEffect(() => {
    if (isLoading) return;
    if (
      previousProvenanceViewer.current !== null &&
      previousProvenanceViewer.current !== provenanceViewer
    ) {
      void forgetLinkProvenance(client);
    }
    previousProvenanceViewer.current = provenanceViewer;
  }, [client, isLoading, provenanceViewer]);

  useEffect(() => {
    const pageHide = (event: PageTransitionEvent) => {
      // A BFCache document retains its mounted player; do not revoke its source.
      if (!event.persisted) clearPlaybackSessions();
    };
    window.addEventListener('pagehide', pageHide);
    return () => {
      window.removeEventListener('pagehide', pageHide);
      clearPlaybackSessions();
    };
  }, [user?.id]);

  useEffect(() => {
    if (user) clearLoginAttempt();
  }, [user]);

  useEffect(() => {
    const denied = () => {
      clearPlaybackSessions();
      retireOfflineAccount();
      verifySession(client, 'retirement');
    };
    const check = (event: Event) =>
      verifySession(
        client,
        event instanceof CustomEvent && event.detail === 'account-change'
          ? 'account-change'
          : 'check'
      );
    window.addEventListener('velvet-account-denied', denied);
    window.addEventListener(ACCOUNT_CHECK_EVENT, check);
    return () => {
      window.removeEventListener('velvet-account-denied', denied);
      window.removeEventListener(ACCOUNT_CHECK_EVENT, check);
    };
  }, [client]);

  useEffect(() => {
    if (!user?.id || user.authDisabled) {
      forgetAccountDigest();
      return;
    }
    // Bootstrap already verified and initialized the bucket on a fresh tab.
    const subject = accountSubject(user);
    if (subject && lastAccountDigest() && knownSubjectDigest(subject) === lastAccountDigest())
      return;
    void resolveAccountDigest().catch(() => {
      console.warn('The current account could not be verified.');
    });
  }, [user]);

  useEffect(
    () =>
      subscribeAccountChanges(() => {
        retireOfflineAccount();
        void forgetLinkProvenance(client);
        verifySession(client, 'retirement');
      }),
    [client]
  );

  // Sign-in reads the account's chosen home. Browser-only collections stay local;
  // uploading them requires a deliberate storage/import action, never a login effect.
  useEffect(() => {
    if (user && user.id && !user.authDisabled && migratedUserId.current !== user.id) {
      migratedUserId.current = user.id;
      // Run in the background (don't block UI)
      const loadAccountUserData = async () => {
        try {
          // Generation discovery guards writes. Account-bound reads can run alongside
          // it, while initialization still waits for all three before reporting ready.
          await Promise.all([
            learnClearGenerationsAtSignIn(),
            signInPreferences(loadPreferencesFromCore),
            hydrateViewingHistory(),
          ]);
          debugLog('Account user data loaded');
        } catch {
          console.warn('Account user data could not be loaded.');
        }
      };
      void loadAccountUserData().finally(() => {
        if (migratedUserId.current === user.id) setLoadedUser(user.id);
      });
    }
  }, [user]);

  const login = (returnTo?: string) => {
    const nextReturnTo = sanitizeBrowserReturnTo(returnTo);
    window.location.href =
      nextReturnTo === '/'
        ? '/auth/login'
        : `/auth/login?returnTo=${encodeURIComponent(nextReturnTo)}`;
  };

  const logout = () => {
    // Retired until the sign-out completes: the account the session names (even while it is
    // being verified and already retired here) is not observed again. One sign-out per page,
    // whichever path began it (a second click, or an expired session): only the first submits.
    if (!beginOfflineLogout(accountSubject(user))) return;
    clearPlaybackSessions();
    publishAccountChange();
    forgetUnsentResume();
    void finishOfflineAccountRetirement()
      .catch(() => console.warn('Private account cleanup will need to be retried.'))
      .finally(submitLogout);
  };

  return (
    <SessionAuthContext.Provider
      value={{
        user,
        isAuthenticated: !!user,
        isLoading,
        initialUserDataPending: Boolean(user?.id && !user.authDisabled && loadedUser !== user.id),
        login,
        logout,
      }}
    >
      <SignOutWatch leaving={leaving}>{children}</SignOutWatch>
    </SessionAuthContext.Provider>
  );
};

export const useSessionAuth = () => {
  const context = useContext(SessionAuthContext);
  if (!context) {
    throw new Error('useSessionAuth must be used within a SessionAuthProvider');
  }
  return context;
};
