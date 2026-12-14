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
    return { home: await resolveUserDataHome() };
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
    const { librariesQueryOptions } = await import('../../platform/velvet/librarySelection');
    await queryClient.prefetchQuery(librariesQueryOptions());
  } catch {
    // The mounted queries own retries and error UI.
  }
}
