import { accountPin, accountSubject } from '../../platform/query/accountSubject';
import { queryKeys } from '../../platform/query/keys';
import { captureAccount, currentPin, observeOfflineAccount } from './accountState';
import { queryClient } from '../../platform/query/client';
import { getAuthenticatedSessionUser } from '../../platform/query/sessionAuthQueryOptions';
import { resolveUserDataHome, type UserDataHome } from './userDataHome';

// Only module exports are shared. No user, token or query response lives here.
const loadHomeCode = () =>
  Promise.all([
    import('../../platform/velvet/librarySelection'),
    import('../../platform/query/continueWatchingQueryOptions'),
    import('./clearGenerations'),
  ]);
let homeCode: ReturnType<typeof loadHomeCode> | undefined;

export const USER_DATA_EXTENSION_ID = 'app.velvetproject.user-data';

export interface UserDataModuleState {
  /** Where the session's account collections live. */
  home: UserDataHome;
}

/**
 * Resolves the session's account and where its user data lives. Home can start
 * rendering once the cookie is verified, before storage authority is known. User data is read
 * and written through Velvet Core's typed operations; the web never calls the user-data
 * plugin's resources directly.
 */
export const bootstrapUserDataModule = async (
  onHomeReady?: () => void
): Promise<UserDataModuleState> => {
  try {
    const initial = captureAccount();
    const authority = resolveUserDataHome((user) => {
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
      onHomeReady?.();
    }, Boolean(onHomeReady));
    if (location.pathname === '/') {
      homeCode = loadHomeCode();
      void homeCode.catch(() => {
        homeCode = undefined;
      });
    }
    return { home: await authority };
  } catch {
    console.warn('User data could not be located; this browser keeps it for now.');
    return { home: 'browser' };
  }
};

// Hand the provider exactly one sign-in read, even if it completed before mount.
// Keep only completion here. Preferences stay in the account's own cache.
let preferences: { epoch: number; ready?: Promise<void> } | undefined;

export function signInPreferences(load: () => Promise<unknown>): Promise<unknown> {
  const { epoch } = captureAccount();
  const ready = preferences?.epoch === epoch ? preferences.ready : undefined;
  preferences = { epoch };
  return ready ?? load();
}

async function warmPreferences(epoch: number) {
  const { loadPreferencesFromCore } = await import('../../utils/userPreferences');
  const account = captureAccount();
  if (account.epoch !== epoch || !account.settled || !currentPin() || preferences?.epoch === epoch)
    return;
  const ready = loadPreferencesFromCore().then(() => undefined);
  preferences = { epoch, ready };
  await ready;
}

// Start the same queries the session provider and Home will observe while the shell
// loads and IndexedDB restores. Never wait for speculative work to render the app.
export async function warmHomeQueries(): Promise<void> {
  try {
    if (!(await getAuthenticatedSessionUser())) return;
    const account = captureAccount();
    if (account.settled && account.subject && currentPin())
      void warmPreferences(account.epoch).catch(() => {
        if (preferences?.epoch === account.epoch && preferences.ready) preferences = undefined;
      });
    const [{ librariesQueryOptions }, { continueWatchingQueryOptions }, { warmSignInGenerations }] =
      await (homeCode ?? loadHomeCode());
    if (account.signal.aborted) return;
    const resume =
      account.settled && account.subject
        ? queryClient.prefetchQuery(continueWatchingQueryOptions({ source: 'core' }, account))
        : undefined;
    if (resume) warmSignInGenerations(account);
    const libraries = queryClient.prefetchQuery(librariesQueryOptions());
    await Promise.all([libraries, resume]);
  } catch {
    // The mounted queries own retries and error UI.
  }
}
