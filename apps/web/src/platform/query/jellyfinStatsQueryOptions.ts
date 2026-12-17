import { queryOptions } from '@tanstack/react-query';

import { queryKeys } from './keys';

export interface JellyfinClientInfo {
  client: string;
  device: string;
  version: string;
  ip: string;
  userId: string | null;
  requestCount: number;
  lastPath: string;
  firstSeen: string;
  lastSeen: string;
  lastSeenAgo: string;
  activeDuration: string;
  userAgent: string;
}

export interface JellyfinStatsData {
  serverTime: string;
  uptime: number;
  stats: {
    activeNow: number;
    active5m: number;
    active30m: number;
    totalTracked: number;
    byClient: Record<string, number>;
    byDevice: Record<string, number>;
  };
  clients: JellyfinClientInfo[];
}

const fetchJellyfinStats = async (): Promise<JellyfinStatsData> => {
  const response = await fetch('/jellyfin/_stats');

  if (response.status === 404 || response.headers?.get('content-type')?.includes('text/html')) {
    throw new Error('integration_disabled');
  }
  if (!response.ok) {
    throw new Error('Failed to fetch stats');
  }

  return (await response.json()) as JellyfinStatsData;
};

export const jellyfinStatsQueryOptions = () =>
  queryOptions({
    queryKey: queryKeys.jellyfinStats(),
    queryFn: fetchJellyfinStats,
    retry: false,
    staleTime: 5_000,
  });
