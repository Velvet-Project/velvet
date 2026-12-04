import { queryOptions } from '@tanstack/react-query';
import { getServerIdentity, putServerIdentity, type ServerIdentity } from '../velvet/generated';
import { callVelvetSdk, compatibleVelvetSignal } from '../velvet/sdkTransport';
import { queryKeys } from '../query/keys';
import { defineAdminMutation } from './adminMutation';

export type { ServerIdentity };

/** The most characters a server name may have, as Core checks it. */
export const SERVER_NAME_MAX_LENGTH = 64;

export const serverIdentityQuery = () =>
  queryOptions({
    queryKey: queryKeys.serverIdentity(),
    queryFn: ({ signal }) =>
      callVelvetSdk(() =>
        getServerIdentity({ signal: compatibleVelvetSignal(signal), throwOnError: true })
      ),
  });

export const saveServerIdentityMutation = defineAdminMutation({
  mutationFn: (identity: ServerIdentity) =>
    callVelvetSdk(() => putServerIdentity({ body: identity, throwOnError: true })),
  onSuccess: (client, data) => {
    client.setQueryData(queryKeys.serverIdentity(), data);
    // The top bar shows the new name.
    return client.invalidateQueries({ queryKey: queryKeys.serverName() });
  },
});
