import { queryOptions } from '@tanstack/react-query';
import { queryKeys } from './keys';

export interface ClientApp {
  slug: string;
  name: string;
  contract: string;
  apiVersion: string;
}

const fetchClientApps = async (signal?: AbortSignal): Promise<ClientApp[]> => {
  const response = await fetch('/api/client-apps', {
    signal,
    credentials: 'same-origin',
    headers: { Accept: 'application/json' },
  });
  if (!response.ok) return [];
  const body = (await response.json()) as { items?: ClientApp[] };
  return Array.isArray(body.items) ? body.items : [];
};

export const clientAppsQueryOptions = (viewerId: string | undefined, enabled: boolean) =>
  queryOptions({
    queryKey: queryKeys.clientApps(viewerId),
    queryFn: ({ signal }) => fetchClientApps(signal),
    enabled: enabled && Boolean(viewerId),
    staleTime: 60_000,
    retry: false,
  });
