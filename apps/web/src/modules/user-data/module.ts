import { accountPin, accountSubject } from '../../platform/query/accountSubject';
import { queryKeys } from '../../platform/query/keys';
import { userDataCapabilityQueryOptions } from '../../platform/velvet/userDataCapability';
import { captureAccount, observeOfflineAccount } from './accountState';
import { queryClient } from '../../platform/query/client';
import { getAuthenticatedSessionUser } from '../../platform/query/sessionAuthQueryOptions';
import { resolveUserDataHome, type UserDataHome } from './userDataHome';

export const USER_DATA_EXTENSION_ID = 'app.velvetproject.user-data';

export interface UserDataModuleState {
  /** Where the session's account collections live. */
  home: UserDataHome;
}

/**
 * Resolves the session's account and where its user data lives before the app renders, so
 * synchronous readers use the right account bucket from the first frame. User data is read
 * and written through Velvet Core's typed operations; the web never calls the user-data
 * plugin's resources directly.
 */
export const bootstrapUserDataModule = async (): Promise<UserDataModuleState> => {
  try {
    // System capabilities are public. Start them alongside the first cookie check.
    void queryClient.prefetchQuery(userDataCapabilityQueryOptions());
    const initial = captureAccount();
    // Load the query code while verifying the cookie. Only warmHomeQueries
    // may send the account-bound requests after verification and config.
    if (location.pathname === '/') {
      void Promise.all([
        import('../../platform/velvet/librarySelection'),
        import('../../platform/query/continueWatchingQueryOptions'),
        import('./clearGenerations'),
      ]).catch(() => {});
    }
    const home = await resolveUserDataHome((user) => {
      // Reuse only the final, verified answer on a fresh tab. Never replace an
      // existing session query or cross a sign-out while startup was pending.
      if (
        initial.settled ||
        initial.signal.aborted ||
        queryClient.getQueryState(queryKeys.session())
      )
        return;
      observeOfflineAccount(accountSubject(user), accountPin(user));
      queryClient.setQueryData(queryKeys.session(), user);
    });
    return { home };
  } catch {
    console.warn('User data could not be located; this browser keeps it for now.');
    return { home: 'browser' };
  }
};

// Start the same queries the session provider and Home will observe while the shell
// loads and IndexedDB restores. Never wait for speculative work to render the app.
export async function warmHomeQueries(): Promise<void> {
  try {
    if (!(await getAuthenticatedSessionUser())) return;
    const account = captureAccount();
    const libraries = import('../../platform/velvet/librarySelection').then(
      ({ librariesQueryOptions }) => queryClient.prefetchQuery(librariesQueryOptions())
    );
    const resume =
      account.settled && account.subject
        ? import('../../platform/query/continueWatchingQueryOptions').then(
            ({ continueWatchingQueryOptions }) => {
              if (!account.signal.aborted)
                return queryClient.prefetchQuery(
                  continueWatchingQueryOptions({ source: 'core' }, account)
                );
            }
          )
        : undefined;
    await Promise.all([libraries, resume]);
  } catch {
    // The mounted queries own retries and error UI.
  }
}
