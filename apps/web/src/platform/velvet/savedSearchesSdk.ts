import {
  deleteSavedSearch as sdkDeleteSavedSearch,
  listSavedSearches as sdkListSavedSearches,
  putSavedSearch as sdkPutSavedSearch,
  type SavedSearch,
  type SavedSearchInput,
} from './generated';
import { VelvetSdkError } from './sdkTransport';
import {
  readForAccount,
  writeForAccount,
  type AccountCollectionGate,
} from './accountCollectionCalls';
import { captureAccount, type AccountToken } from '../../modules/user-data/accountState';
import { randomUUID } from '../../utils/randomUUID';

// Saved searches are user data: Core forwards each call to the user-data plugin
// (home-rails.v7) and holds none of it. They exist only where the plugin serves them; there is no
// browser copy. Every call is made for one account, captured before any await (see
// accountCollectionCalls), and every write sends the saved_searches clear generation.
export type { SavedSearch, SavedSearchInput };

/**
 * Whether the server stores saved searches for this person: user data is available and its
 * plugin serves home-rails.v7. A failed read is not available.
 */
export const savedSearchesAvailable = async (): Promise<boolean> => {
  const { readUserDataCapability, readUserDataStatus } = await import('./userDataCapability');
  try {
    if ((await readUserDataCapability()) !== true) return false;
    return (await readUserDataStatus())?.savedSearchesAvailable === true;
  } catch {
    return false;
  }
};

// Checked before every call: an older plugin answers user_data_upgrade_required, which the shared
// user-data gate would take as all user data being unavailable, so it is never asked.
const gate: AccountCollectionGate = {
  available: savedSearchesAvailable,
  unavailable: () =>
    new VelvetSdkError('Saved searches are unavailable.', 'saved_searches_unavailable', {
      status: 503,
      method: 'GET',
    }),
};

/**
 * Whether the server stores saved searches of the search page (home-rails.v12). Without it, a
 * catalog search is saved as a Scenes search, as before.
 */
export const searchSavedSearchesAvailable = async (staleTime?: number): Promise<boolean> => {
  const { readUserDataStatus } = await import('./userDataCapability');
  try {
    return (
      (await savedSearchesAvailable()) &&
      (await readUserDataStatus(staleTime))?.searchSavedSearchesAvailable === true
    );
  } catch {
    return false;
  }
};

// The pages this client reopens. The server leaves out other pages' saved searches, so an older
// client never receives a page it cannot open.
const READABLE_PAGES: SavedSearch['page'][] = ['scenes', 'performers', 'search'];

/** `account`'s saved searches. */
export const listSavedSearches = async (account: AccountToken): Promise<SavedSearch[]> =>
  (
    await readForAccount(account, gate, (options) =>
      sdkListSavedSearches({ ...options, query: { page: READABLE_PAGES }, throwOnError: true })
    )
  ).items;

/**
 * Saves (creates, renames or replaces) one saved search under savedSearchId for `account`, the
 * account the person acted as (captured now when not given). A new one past the account's limit
 * is refused with 409 saved_search_limit_reached.
 */
export const putSavedSearch = (
  savedSearchId: string,
  body: SavedSearchInput,
  account: AccountToken = captureAccount()
): Promise<SavedSearch> =>
  writeForAccount(account, gate, 'saved_searches', (query, options) =>
    sdkPutSavedSearch({ path: { savedSearchId }, query, body, ...options, throwOnError: true })
  );

export const deleteSavedSearch = (
  savedSearchId: string,
  account: AccountToken = captureAccount()
): Promise<void> =>
  writeForAccount(account, gate, 'saved_searches', (query, options) =>
    sdkDeleteSavedSearch({ path: { savedSearchId }, query, ...options, throwOnError: true })
  ).then(() => undefined);

/** A new saved search's ID, chosen by the client as playlist IDs are. */
export const newSavedSearchId = (): string => randomUUID();
