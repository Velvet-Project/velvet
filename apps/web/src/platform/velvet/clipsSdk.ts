import {
  deleteClip as sdkDeleteClip,
  listClips as sdkListClips,
  putClip as sdkPutClip,
  type Clip,
  type ClipInput,
} from './generated';
import { VelvetSdkError } from './sdkTransport';
import {
  readForAccount,
  writeForAccount,
  type AccountCollectionGate,
} from './accountCollectionCalls';
import { captureAccount, type AccountToken } from '../../modules/user-data/accountState';
import { randomUUID } from '../../utils/randomUUID';

// Saved clips are user data: Core forwards each call to the user-data plugin
// (home-rails.v8) and holds none of it. They exist only where the plugin serves them; there is no
// browser copy. Every call is made for one account, captured before any await (see
// accountCollectionCalls), and every write sends the clips clear generation. Core answers each
// clip under the scene it now reads as, so after a scene identity merge a clip names the
// surviving scene.
export type { Clip, ClipInput };

/**
 * Whether the server stores clips for this person: user data is available and its plugin serves
 * home-rails.v8. A failed read is not available.
 */
export const clipsAvailable = async (): Promise<boolean> => {
  const { readUserDataCapability, readUserDataStatus } = await import('./userDataCapability');
  try {
    if ((await readUserDataCapability()) !== true) return false;
    return (await readUserDataStatus())?.clipsAvailable === true;
  } catch {
    return false;
  }
};

// Checked before every call: an older plugin answers user_data_upgrade_required, which the shared
// user-data gate would take as all user data being unavailable, so it is never asked.
const gate: AccountCollectionGate = {
  available: clipsAvailable,
  unavailable: () =>
    new VelvetSdkError('Clips are unavailable.', 'clips_unavailable', {
      status: 503,
      method: 'GET',
    }),
};

/** `account`'s clips. */
export const listClips = async (account: AccountToken): Promise<Clip[]> =>
  (
    await readForAccount(account, gate, (options) =>
      sdkListClips({ ...options, throwOnError: true })
    )
  ).items;

/**
 * Saves (creates, renames or replaces) one clip under clipId for `account`, the account the person
 * acted as (captured now when not given). A new clip past the account's limit is refused with 409
 * clip_limit_reached.
 */
export const putClip = (
  clipId: string,
  body: ClipInput,
  account: AccountToken = captureAccount()
): Promise<Clip> =>
  writeForAccount(account, gate, 'clips', (query, options) =>
    sdkPutClip({ path: { clipId }, query, body, ...options, throwOnError: true })
  );

export const deleteClip = (
  clipId: string,
  account: AccountToken = captureAccount()
): Promise<void> =>
  writeForAccount(account, gate, 'clips', (query, options) =>
    sdkDeleteClip({ path: { clipId }, query, ...options, throwOnError: true })
  ).then(() => undefined);

/** A new clip's ID, chosen by the client as playlist IDs are. */
export const newClipId = (): string => randomUUID();
