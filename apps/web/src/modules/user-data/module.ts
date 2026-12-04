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
