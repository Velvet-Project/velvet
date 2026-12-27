import { queryOptions } from '@tanstack/react-query';
import {
  getSystemInfo,
  getUserDataConsent,
  setUserDataConsent,
  type UserDataCapabilities,
} from './generated';
import { callVelvetSdk, VelvetSdkError } from './sdkTransport';
import { queryClient } from '../query/client';
import { queryKeys } from '../query/keys';
import { accountEpoch, observeOfflineUserData } from '../../modules/user-data/accountState';
import { accountSubject, accountPin } from '../query/accountSubject';
import { isUnavailableUserDataResponse } from '../../modules/user-data/userDataAvailability';
import type { SessionUser } from '../query/sessionAuthQueryOptions';

// Shared by user-data reads and writes. Unknown or older server capabilities stay browser-only.
// Recheck after 30 seconds so enabling the plugin or finishing handoff recovers.
export const userDataCapabilityQueryOptions = () =>
  queryOptions({
    queryKey: queryKeys.userDataCapability(),
    staleTime: 30_000,
    retry: false,
    queryFn: async (): Promise<boolean | null> => {
      try {
        return (await readUserDataStatus())?.available ?? null;
      } catch {
        return null;
      }
    },
  });

type PersonalStatus = UserDataCapabilities & { syncPin?: string };

export const changeSyncConsent = (expectedAccount: string, enabled: boolean, erase = false) =>
  callVelvetSdk(() =>
    setUserDataConsent({ body: { enabled, expectedAccount, erase }, throwOnError: true })
  );

// Signed-out and device sessions can use the browser-only plugin. An outage
// must still propagate so the client does not mistake it for a storage choice.
// Undefined: the session was refused, so the choice is not known.
async function readSyncChoice(user: SessionUser | null | undefined) {
  if (user === null || user?.authDisabled || user?.tokenId) return null;
  try {
    return await callVelvetSdk(() => getUserDataConsent({ throwOnError: true }));
  } catch (error) {
    if (error instanceof VelvetSdkError && (error.status === 401 || error.status === 403))
      return error.status === 401 ? undefined : null;
    throw error;
  }
}

// Core's user-data capabilities (system info `userData`), as every user-data feature reads them.
export const userDataStatusQueryOptions = (staleTime = 30_000) =>
  queryOptions({
    queryKey: queryKeys.userDataStatus(),
    staleTime,
    retry: false,
    queryFn: async ({ client }) => {
      const epoch = accountEpoch();
      const user = client.getQueryData<SessionUser | null>(queryKeys.session());
      const subject = accountSubject(user);
      const info = await callVelvetSdk(() => getSystemInfo({ throwOnError: true }));
      // Startup reads this before mounting the header. Seed only a missing name,
      // never an edited or invalidated one, and ignore responses across sign-out.
      if (info && epoch === accountEpoch() && !client.getQueryState(queryKeys.serverName())) {
        client.setQueryData(queryKeys.serverName(), info.serverName?.trim() ?? '');
      }
      let choice: Awaited<ReturnType<typeof readSyncChoice>> = null;
      let status: PersonalStatus | null = info?.userData ?? null;
      if (status?.consentRequired && status.syncOffered) {
        // Public discovery cannot authorize a write. Only the caller's private
        // choice can, and an account switch while loading retires that answer.
        choice = await readSyncChoice(user);
        const pin = accountPin(client.getQueryData<SessionUser | null>(queryKeys.session()));
        if (epoch !== accountEpoch() || (choice && pin && choice.accountPin !== pin)) return null;
        status = choice
          ? {
              ...choice.capabilities,
              syncPin: choice.accountPin,
              consentRequired: true,
              syncOffered: true,
            }
          : { ...status, available: false, syncOffered: false };
      }
      // A refused answer says nothing about what the server holds.
      observeOfflineUserData(choice === undefined ? null : status, subject);
      return status;
    },
  });
// Read activation and storage authority together. Fresh operations must observe failures,
// rather than turning an outage into a cached disabled/browser-storage decision.
export const readUserDataStatus = (staleTime = 30_000) =>
  queryClient.fetchQuery(userDataStatusQueryOptions(staleTime));

export const userDataActivationQueryOptions = () =>
  queryOptions({
    queryKey: queryKeys.userDataActivation(),
    staleTime: 30_000,
    retry: false,
    queryFn: async () => {
      try {
        return (await readUserDataStatus())?.enabled === true;
      } catch {
        return false;
      }
    },
  });

export const readUserDataActivation = () =>
  queryClient.fetchQuery({
    ...userDataActivationQueryOptions(),
    staleTime: 0,
    queryFn: async () => {
      try {
        return (await readUserDataStatus(0))?.enabled === true;
      } catch {
        return false;
      }
    },
  });

export const readUserDataCapability = () =>
  queryClient.fetchQuery(userDataCapabilityQueryOptions());

export const withUserData = async <T>(
  request: () => Promise<T>,
  resource?: 'resume',
  keepalive = false
): Promise<T> => {
  const key = resource ? [...queryKeys.userDataCapability(), resource, accountEpoch()] : null;
  const unavailableSince = key ? queryClient.getQueryData<number>(key) : undefined;
  if (
    (unavailableSince !== undefined && Date.now() - unavailableSince < 30_000) ||
    (keepalive
      ? queryClient.getQueryData(userDataCapabilityQueryOptions().queryKey)
      : await readUserDataCapability()) !== true
  ) {
    throw new VelvetSdkError('User data is unavailable.', 'user_data_unavailable', {
      status: 503,
      method: 'GET',
    });
  }
  try {
    return await request();
  } catch (error) {
    // This endpoint can make just the resume path wait for recovery.
    if (key && isUnavailableUserDataResponse(error)) queryClient.setQueryData(key, Date.now());
    throw error;
  }
};
