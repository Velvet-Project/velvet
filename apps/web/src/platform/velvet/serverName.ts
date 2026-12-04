import { queryOptions, useQuery } from '@tanstack/react-query';
import { queryKeys } from '../query/keys';
import { useDiscreetMode } from '../../modules/discreet/discreetMode';

// The administrator-set server name. Core answers it to signed-in callers only. The SDK loads
// with the first read, so the app shell does not carry it.
export const serverNameQueryOptions = () =>
  queryOptions({
    queryKey: queryKeys.serverName(),
    staleTime: 5 * 60_000,
    retry: false,
    queryFn: async ({ signal }): Promise<string> =>
      (await import('./serverNameSdk')).readServerName(signal),
  });

/**
 * The name to show for this server: its server name when one is set, else the brand. A server name
 * can identify its owner, so discreet mode shows the brand instead.
 */
export const useServerDisplayName = (brandName: string, signedIn: boolean): string => {
  const discreet = useDiscreetMode();
  const serverName = useQuery({ ...serverNameQueryOptions(), enabled: signedIn && !discreet }).data;
  return !discreet && signedIn && serverName ? serverName : brandName;
};
