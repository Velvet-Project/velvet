import React, { useMemo, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  createSortedRowModel,
  flexRender,
  rowSortingFeature,
  sortFn_basic,
  tableFeatures,
  useTable,
  type ColumnDef,
  type SortingState,
} from '@tanstack/react-table';
import { getFormattingLocale } from '../../i18n/formattingLocale';
import { useVisibilityPolling } from '../../hooks/useVisibilityPolling';
import {
  jellyfinStatsQueryOptions,
  type JellyfinClientInfo,
} from '../../platform/query/jellyfinStatsQueryOptions';
import { t } from '@lingui/core/macro';
import { useAppLocale } from '../../i18n/LinguiAppProvider';

interface ConnectedClientsTableProps {
  clients: JellyfinClientInfo[];
}

const getConnectedClientCellClassName = (columnId: string) => {
  switch (columnId) {
    case 'client':
      return 'px-4 py-3';
    case 'device':
      return 'px-4 py-3 text-pearl-300';
    case 'version':
    case 'ip':
      return 'px-4 py-3 text-pearl-400 font-mono text-sm';
    case 'userId':
    case 'lastSeen':
      return 'px-4 py-3 text-pearl-400 text-sm';
    case 'requestCount':
      return 'px-4 py-3 text-center';
    case 'activeDuration':
      return 'px-4 py-3 text-pearl-400 text-sm font-mono';
    default:
      return 'px-4 py-3';
  }
};

const getHeaderAriaSort = (sortDirection: false | 'asc' | 'desc') => {
  if (sortDirection === 'asc') return 'ascending';
  if (sortDirection === 'desc') return 'descending';
  return undefined;
};

const connectedClientsFeatures = tableFeatures({
  rowSortingFeature,
  sortedRowModel: createSortedRowModel(),
});

const ConnectedClientsTable: React.FC<ConnectedClientsTableProps> = ({ clients }) => {
  const [sorting, setSorting] = useState<SortingState>([]);

  const columns = useMemo<ColumnDef<typeof connectedClientsFeatures, JellyfinClientInfo>[]>(
    () => [
      {
        accessorKey: 'client',
        enableSorting: false,
        header: () => t`Client`,
        cell: ({ row }) => <span className="font-medium text-white">{row.original.client}</span>,
      },
      {
        accessorKey: 'device',
        enableSorting: false,
        header: () => t`Device`,
      },
      {
        accessorKey: 'version',
        enableSorting: false,
        header: () => t`Version`,
        cell: ({ row }) => (row.original.version !== 'Unknown' ? row.original.version : '-'),
      },
      {
        accessorKey: 'ip',
        enableSorting: false,
        header: () => t`IP`,
      },
      {
        accessorKey: 'userId',
        enableSorting: false,
        header: () => t`User`,
        cell: ({ row }) => row.original.userId || '-',
      },
      {
        accessorKey: 'requestCount',
        enableSorting: true,
        sortFn: sortFn_basic,
        sortDescFirst: true,
        header: () => t`Requests`,
        cell: ({ row }) => (
          <span className="bg-crimson-600/20 text-crimson-300 px-2 py-1 rounded text-sm font-mono">
            {row.original.requestCount}
          </span>
        ),
      },
      {
        accessorKey: 'lastSeen',
        enableSorting: false,
        header: () => t`Last Activity`,
        cell: ({ row }) => (
          <>
            <div>{row.original.lastSeenAgo}</div>
            <div
              className="text-xs text-pearl-500 truncate max-w-[150px]"
              title={row.original.lastPath}
            >
              {row.original.lastPath}
            </div>
          </>
        ),
      },
      {
        accessorKey: 'activeDuration',
        enableSorting: false,
        header: () => t`Duration`,
      },
    ],
    []
  );

  const table = useTable({
    features: connectedClientsFeatures,
    data: clients,
    columns,
    state: { sorting },
    onSortingChange: setSorting,
    getRowId: (row, index) => `${row.client}-${row.ip}-${row.firstSeen}-${index}`,
  });

  return (
    <div className="overflow-x-auto">
      <table className="w-full">
        <thead>
          {table.getHeaderGroups().map((headerGroup) => (
            <tr key={headerGroup.id} className="bg-noir-850/50 text-start text-sm text-pearl-400">
              {headerGroup.headers.map((header) => {
                const sortDirection = header.column.getIsSorted();

                return (
                  <th
                    key={header.id}
                    className="px-4 py-3"
                    aria-sort={getHeaderAriaSort(sortDirection)}
                  >
                    {header.isPlaceholder ? null : header.column.getCanSort() ? (
                      <button
                        type="button"
                        aria-label={t`Sort by Requests`}
                        onClick={header.column.getToggleSortingHandler()}
                        className="inline-flex items-center text-start font-medium text-pearl-400 transition-colors hover:text-white"
                      >
                        {flexRender(header.column.columnDef.header, header.getContext())}
                      </button>
                    ) : (
                      flexRender(header.column.columnDef.header, header.getContext())
                    )}
                  </th>
                );
              })}
            </tr>
          ))}
        </thead>
        <tbody className="divide-y divide-gray-800">
          {table.getRowModel().rows.map((row) => (
            <tr key={row.id} className="hover:bg-noir-850/30 transition-colors">
              {row.getAllCells().map((cell) => (
                <td key={cell.id} className={getConnectedClientCellClassName(cell.column.id)}>
                  {flexRender(cell.column.columnDef.cell, cell.getContext())}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
};

/**
 * Hidden Stats Page - Shows connected Jellyfin clients
 * Access via /_stats route
 */
const Stats: React.FC = () => {
  const { locale } = useAppLocale();
  const { data, error, isLoading: loading, refetch } = useQuery(jellyfinStatsQueryOptions());
  const [autoRefresh, setAutoRefresh] = useState(true);
  const refreshTimerRef = useRef<number | null>(null);

  const pollingControllers = useMemo(
    () =>
      autoRefresh && !error
        ? [
            {
              interval: 5000,
              startPolling: (interval: number) => {
                if (refreshTimerRef.current !== null) {
                  window.clearInterval(refreshTimerRef.current);
                }
                refreshTimerRef.current = window.setInterval(() => {
                  void refetch();
                }, interval);
              },
              stopPolling: () => {
                if (refreshTimerRef.current !== null) {
                  window.clearInterval(refreshTimerRef.current);
                  refreshTimerRef.current = null;
                }
              },
              refetch,
            },
          ]
        : [],
    [autoRefresh, refetch, error]
  );

  useVisibilityPolling(pollingControllers, { minHiddenMs: 5000 });

  const formatUptime = (seconds: number) => {
    const days = Math.floor(seconds / 86400);
    const hours = Math.floor((seconds % 86400) / 3600);
    const minutes = Math.floor((seconds % 3600) / 60);
    const secs = Math.floor(seconds % 60);

    if (days > 0) return `${days}d ${hours}h ${minutes}m`;
    if (hours > 0) return `${hours}h ${minutes}m ${secs}s`;
    if (minutes > 0) return `${minutes}m ${secs}s`;
    return `${secs}s`;
  };

  if (loading && !data) {
    return (
      <div className="min-h-screen bg-noir-950 flex items-center justify-center">
        <div className="text-white text-xl">{t`Loading server activity...`}</div>
      </div>
    );
  }

  if (error && !data) {
    return (
      <div className="min-h-screen bg-noir-950 flex items-center justify-center">
        <div className="text-red-400 text-xl">
          {error.message === 'integration_disabled'
            ? t`Jellyfin activity is unavailable on this server.`
            : t`We couldn’t load server activity.`}
        </div>
      </div>
    );
  }

  return (
    <div className="min-h-screen bg-noir-950 text-white p-6">
      <div className="max-w-7xl mx-auto">
        {/* Header */}
        <div className="flex items-center justify-between mb-8">
          <div>
            <h1 className="text-3xl font-bold text-crimson-400">{t`Server Stats`}</h1>
            <p className="text-pearl-400 mt-1">{t`Connected Jellyfin/Emby clients`}</p>
          </div>
          <div className="flex items-center gap-4">
            <label className="flex items-center gap-2 text-sm text-pearl-400">
              <input
                type="checkbox"
                checked={autoRefresh}
                onChange={(e) => setAutoRefresh(e.target.checked)}
                className="rounded bg-noir-850 border-noir-600"
              />

              {t`Auto-refresh (5s)`}
            </label>
            <button
              onClick={() => void refetch()}
              className="px-4 py-2 bg-crimson-600 hover:bg-crimson-500 rounded-lg text-sm font-medium transition-colors"
            >
              {t`Refresh`}
            </button>
          </div>
        </div>

        {data && (
          <>
            {/* Server Info */}
            <div className="grid grid-cols-1 md:grid-cols-4 gap-4 mb-8">
              <div className="bg-noir-900 rounded-lg p-4 border border-noir-800">
                <div className="text-pearl-400 text-sm">{t`Server Time`}</div>
                <div className="text-xl font-mono mt-1">
                  {new Date(data.serverTime).toLocaleTimeString(getFormattingLocale(locale))}
                </div>
              </div>
              <div className="bg-noir-900 rounded-lg p-4 border border-noir-800">
                <div className="text-pearl-400 text-sm">{t`Uptime`}</div>
                <div className="text-xl font-mono mt-1">{formatUptime(data.uptime)}</div>
              </div>
              <div className="bg-noir-900 rounded-lg p-4 border border-noir-800">
                <div className="text-pearl-400 text-sm">{t`Active Now`}</div>
                <div className="text-xl font-mono mt-1 text-green-400">{data.stats.activeNow}</div>
              </div>
              <div className="bg-noir-900 rounded-lg p-4 border border-noir-800">
                <div className="text-pearl-400 text-sm">{t`Active (30m)`}</div>
                <div className="text-xl font-mono mt-1">{data.stats.active30m}</div>
              </div>
            </div>

            {/* Stats by Client/Device */}
            <div className="grid grid-cols-1 md:grid-cols-2 gap-6 mb-8">
              <div className="bg-noir-900 rounded-lg p-6 border border-noir-800">
                <h2 className="text-lg font-semibold mb-4 text-crimson-300">{t`By Client`}</h2>
                <div className="space-y-2">
                  {Object.entries(data.stats.byClient).length > 0 ? (
                    Object.entries(data.stats.byClient).map(([client, count]) => (
                      <div key={client} className="flex justify-between items-center">
                        <span className="text-pearl-300">{client}</span>
                        <span className="bg-noir-850 px-3 py-1 rounded-md text-sm font-mono">
                          {count}
                        </span>
                      </div>
                    ))
                  ) : (
                    <div className="text-pearl-500 italic">{t`No active clients`}</div>
                  )}
                </div>
              </div>
              <div className="bg-noir-900 rounded-lg p-6 border border-noir-800">
                <h2 className="text-lg font-semibold mb-4 text-crimson-300">{t`By Device`}</h2>
                <div className="space-y-2">
                  {Object.entries(data.stats.byDevice).length > 0 ? (
                    Object.entries(data.stats.byDevice).map(([device, count]) => (
                      <div key={device} className="flex justify-between items-center">
                        <span className="text-pearl-300">{device}</span>
                        <span className="bg-noir-850 px-3 py-1 rounded-md text-sm font-mono">
                          {count}
                        </span>
                      </div>
                    ))
                  ) : (
                    <div className="text-pearl-500 italic">{t`No active devices`}</div>
                  )}
                </div>
              </div>
            </div>

            {/* Connected Clients Table */}
            <div className="bg-noir-900 rounded-lg border border-noir-800 overflow-hidden">
              <div className="p-4 border-b border-noir-800">
                <h2 className="text-lg font-semibold text-crimson-300">
                  {t`Connected Clients (`}
                  {data.clients.length})
                </h2>
              </div>

              {data.clients.length > 0 ? (
                <ConnectedClientsTable clients={data.clients} />
              ) : (
                <div className="p-8 text-center text-pearl-500">
                  {t`No clients connected in the last 30 minutes`}
                </div>
              )}
            </div>

            {/* User Agent Details (Expandable) */}
            {data.clients.length > 0 && (
              <details className="mt-6 bg-noir-900 rounded-lg border border-noir-800">
                <summary className="p-4 cursor-pointer text-crimson-300 hover:text-crimson-200">
                  {t`User Agent Details`}
                </summary>
                <div className="p-4 border-t border-noir-800 space-y-3">
                  {data.clients.map((client, idx) => (
                    <div key={idx} className="text-sm">
                      <span className="text-crimson-400 font-medium">
                        {client.client} ({client.device}):
                      </span>
                      <code className="block mt-1 text-pearl-400 bg-noir-850 p-2 rounded text-xs break-all">
                        {client.userAgent}
                      </code>
                    </div>
                  ))}
                </div>
              </details>
            )}
          </>
        )}
      </div>
    </div>
  );
};

export default Stats;
