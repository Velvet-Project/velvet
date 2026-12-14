import {
  deleteSceneFavorite as sdkDeleteSceneFavorite,
  getSceneResume as sdkGetSceneResume,
  hideContinueItem as sdkHideContinueItem,
  listAccountContinue as sdkListAccountContinue,
  listAccountFavorites as sdkListAccountFavorites,
  putSceneFavorite as sdkPutSceneFavorite,
  putSceneResume as sdkPutSceneResume,
  type ContinueList,
  type FavoriteList,
  type ResumeInput,
  type SceneResume,
} from './generated';
import {
  accountBoundOptions,
  callVelvetSdk as callSdk,
  compatibleVelvetSignal,
  callVelvetSdkWithResponse,
  type VelvetSdkResponse,
  VelvetSdkError,
  type AccountBoundRequest,
} from './sdkTransport';
import { AccountChangedError, type AccountToken } from '../../modules/user-data/accountState';
import { isUnavailableUserDataResponse } from '../../modules/user-data/userDataAvailability';

const withUserData = async <T>(
  request: () => Promise<T>,
  resource?: 'resume',
  keepalive = false
): Promise<T> => (await import('./userDataCapability')).withUserData(request, resource, keepalive);

// Every write sends its category's clear generation (see modules/user-data/clearGenerations).
// Every write also names its account (expectedAccount): Core refuses it for another one.
const withClearGeneration = async <T>(
  category: 'resume' | 'scene_favorites',
  send: (query: { clearGeneration: number; expectedAccount?: string }) => Promise<T>,
  bound?: AccountBoundRequest,
  keepalive = false
): Promise<T> =>
  (await import('../../modules/user-data/clearGenerations')).withClearGeneration(category, send, {
    bound,
    keepalive,
  });

// User-data reads carry Core's account pin in the response. A cookie can switch before the
// account broadcast arrives, so accepting an answer also requires its pin to match.
const readForAccount = async <T>(
  signal: AbortSignal | undefined,
  account: AccountToken | undefined,
  request: (options: ReturnType<typeof accountBoundOptions>) => Promise<VelvetSdkResponse<T>>,
  allowMissing = false
): Promise<T> => {
  if (!account) return callSdk(() => request({ signal: compatibleVelvetSignal(signal) }));
  const { accountBoundRequest, answeredForAccount } =
    await import('../../modules/user-data/clearGenerations');
  const bound = accountBoundRequest(account);
  const options = accountBoundOptions(bound);
  const fetchBound = options.fetch;
  const { data, response } = await callVelvetSdkWithResponse(() =>
    request({
      ...options,
      fetch:
        fetchBound && allowMissing
          ? async (input, init) => {
              const answer = await fetchBound(input, init);
              // A 404 becomes an empty resume, so it too needs to answer for this account.
              if (answer.status === 404 && !answeredForAccount(account, answer))
                throw new AccountChangedError();
              return answer;
            }
          : fetchBound,
      signal: compatibleVelvetSignal(signal ?? bound.signal),
    })
  );
  bound.ensureCurrent();
  if (!answeredForAccount(account, response)) throw new AccountChangedError();
  return data;
};

// Velvet Core Continue and Favorites rails for the signed-in OIDC user. Signed-out
// and auth-disabled sessions keep these details as Browser-Stored Data instead.
export type { ContinueList, FavoriteList, ResumeInput, SceneResume };

// One Continue page; pass the previous page's nextCursor to read the next one.
export const listAccountContinue = (
  signal?: AbortSignal,
  page: { cursor?: string; limit?: number } = {},
  account?: AccountToken
): Promise<ContinueList> =>
  withUserData(() =>
    readForAccount(signal, account, (options) =>
      sdkListAccountContinue({
        priority: page.cursor ? 'auto' : 'high',
        query: { limit: page.limit ?? 20, ...(page.cursor ? { cursor: page.cursor } : {}) },
        ...options,
        throwOnError: true,
      })
    )
  );

// One Favorites page; pass the previous page's nextCursor to read the next one. `bound` binds
// the read to the account it is made for (see AccountBoundRequest).
export const listAccountFavorites = (
  signal?: AbortSignal,
  bound?: AccountBoundRequest,
  cursor?: string
): Promise<FavoriteList> =>
  withUserData(() =>
    callSdk(() =>
      sdkListAccountFavorites({
        query: { limit: 50, ...(cursor ? { cursor } : {}) },
        signal: compatibleVelvetSignal(signal),
        ...accountBoundOptions(bound),
        throwOnError: true,
      })
    )
  );

// Resolves null when Core holds no position for the scene. Other failures,
// including user_data_unavailable and user_data_upgrade_required, reject.
export const getSceneResume = (
  libraryId: string,
  sceneId: string,
  signal?: AbortSignal,
  account?: AccountToken
): Promise<SceneResume | null> =>
  withUserData(
    () =>
      readForAccount(
        signal,
        account,
        (options) =>
          sdkGetSceneResume({
            path: { libraryId, sceneId },
            ...options,
            throwOnError: true,
          }),
        true
      ),
    'resume'
  ).catch((error) => {
    if (error instanceof VelvetSdkError && error.status === 404) return null;
    throw error;
  });

// Resolves 'unavailable' when Core holds no user data for this sign-in, so the
// caller can keep the position in this browser instead; 'dropped' when a clear of resume
// points made since refused it (409 user_data_erased): it is kept nowhere.
export const putSceneResume = (
  libraryId: string,
  sceneId: string,
  body: ResumeInput,
  bound?: AccountBoundRequest,
  onDispatch?: () => void
): Promise<'saved' | 'unavailable' | 'dropped'> =>
  withUserData(
    () =>
      withClearGeneration(
        'resume',
        (query) =>
          callSdk(() =>
            sdkPutSceneResume({
              path: { libraryId, sceneId },
              query,
              body,
              ...accountBoundOptions(bound, onDispatch),
              keepalive: onDispatch !== undefined,
              throwOnError: true,
            })
          ),
        bound,
        onDispatch !== undefined
      ),
    'resume',
    onDispatch !== undefined
  )
    .then(() => 'saved' as const)
    .catch((error) => {
      if (isUnavailableUserDataResponse(error)) return 'unavailable' as const;
      if (error instanceof VelvetSdkError && error.code === 'user_data_erased')
        return 'dropped' as const;
      throw error;
    });

// Returns the resume generation Undo must use for the restored position.
export const hideContinueItem = (
  libraryId: string,
  sceneId: string,
  bound?: AccountBoundRequest
): Promise<number> =>
  withUserData(() =>
    withClearGeneration(
      'resume',
      async (query) => {
        await callSdk(() =>
          sdkHideContinueItem({
            path: { libraryId, sceneId },
            query,
            ...accountBoundOptions(bound),
            throwOnError: true,
          })
        );
        return query.clearGeneration;
      },
      bound
    )
  );

export const putSceneFavorite = (
  libraryId: string,
  sceneId: string,
  bound?: AccountBoundRequest
): Promise<void> =>
  withUserData(() =>
    withClearGeneration(
      'scene_favorites',
      (query) =>
        callSdk(() =>
          sdkPutSceneFavorite({
            path: { libraryId, sceneId },
            query,
            ...accountBoundOptions(bound),
            throwOnError: true,
          })
        ),
      bound
    )
  ).then(() => undefined);

// A removal names its account to Core (expectedAccount), which refuses it for another account.
export const deleteSceneFavorite = (
  libraryId: string,
  sceneId: string,
  bound?: AccountBoundRequest
): Promise<void> =>
  withUserData(() =>
    withClearGeneration(
      'scene_favorites',
      (query) =>
        callSdk(() =>
          sdkDeleteSceneFavorite({
            path: { libraryId, sceneId },
            query,
            ...accountBoundOptions(bound),
            throwOnError: true,
          })
        ),
      bound
    )
  ).then(() => undefined);
