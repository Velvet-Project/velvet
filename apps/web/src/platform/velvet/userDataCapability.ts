import { queryOptions } from '@tanstack/react-query';
import { getSystemInfo } from './generated';
import { callVelvetSdk, VelvetSdkError } from './sdkTransport';
import { queryClient } from '../query/client';
import { queryKeys } from '../query/keys';
import { accountEpoch, observeOfflineUserData } from '../../modules/user-data/accountState';
import { accountSubject } from '../query/accountSubject';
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

// Core's user-data capabilities (system info `userData`), as every user-data feature reads them.
export const userDataStatusQueryOptions = (staleTime = 30_000) =>
  queryOptions({
    queryKey: queryKeys.userDataStatus(),
    staleTime,
    retry: false,
    queryFn: async ({ client }) => {
      const epoch = accountEpoch();
      const subject = accountSubject(
        queryClient.getQueryData<SessionUser | null>(queryKeys.session())
      );
      const info = await callVelvetSdk(() => getSystemInfo({ throwOnError: true }));
      // Startup reads this before mounting the header. Seed only a missing name,
      // never an edited or invalidated one, and ignore responses across sign-out.
      if (info && epoch === accountEpoch() && !client.getQueryState(queryKeys.serverName())) {
        client.setQueryData(queryKeys.serverName(), info.serverName?.trim() ?? '');
      }
      const status = info?.userData ?? null;
      observeOfflineUserData(status, subject);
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
