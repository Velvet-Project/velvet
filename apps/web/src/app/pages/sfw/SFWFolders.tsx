import { getFormattingLocale } from '../../../i18n/formattingLocale';
import { useAccountKey } from '../../../platform/query/accountQueries';
// src/pages/sfw/SFWFolders.tsx
import React from 'react';
import { FolderIcon } from '@heroicons/react/24/outline';
import { useSFWSearch } from '../../../components/sfw/SFWContext';
import { useQueryPlaylistFolders } from '../../../platform/query/playlistFoldersQueryOptions';
import { t } from '@lingui/core/macro';
import { useAppLocale } from '../../../i18n/LinguiAppProvider';

const SFWFolders: React.FC = () => {
  const { searchQuery } = useSFWSearch();
  const { locale } = useAppLocale();
  const account = useAccountKey();
  const {
    data: playlists = [],
    isLoading: loading,
    isError,
    refetch,
  } = useQueryPlaylistFolders(account);

  const q = searchQuery.toLowerCase();
  const filtered = q
    ? playlists.filter(
        (p) => p.name.toLowerCase().includes(q) || p.description?.toLowerCase().includes(q)
      )
    : playlists;

  return (
    <div className="flex flex-col h-full">
      {/* Header */}
      <h2 className="px-6 py-3 bg-gray-50 border-b border-gray-200 shrink-0 text-sm font-medium text-gray-700">
        {t`Folders`}
        {playlists.length > 0 && (
          <span className="ms-2 text-gray-400 font-normal">
            ({playlists.length.toLocaleString(getFormattingLocale(locale))})
          </span>
        )}
      </h2>

      <div className="flex-1 overflow-y-auto">
        {loading ? (
          <div className="py-12 text-center text-gray-400 text-sm">{t`Loading folders...`}</div>
        ) : isError ? (
          <div role="alert" className="p-6 text-gray-700">
            {t`Folders could not be loaded.`}
            <button
              type="button"
              className="min-h-11 px-3 text-blue-700"
              onClick={() => void refetch()}
            >{t`Try again`}</button>
          </div>
        ) : filtered.length === 0 ? (
          <div className="flex flex-col items-center justify-center py-12 text-gray-400">
            <FolderIcon className="h-8 w-8 mb-2 opacity-40" />
            <span className="text-sm">{q ? t`No matching folders` : t`No folders yet`}</span>
          </div>
        ) : (
          filtered.map((playlist) => {
            return (
              <div
                key={playlist.id}
                className="w-full flex items-center gap-4 px-6 py-3 border-b border-gray-100  text-start"
              >
                <FolderIcon aria-hidden="true" className="h-5 w-5 shrink-0 text-blue-500" />
                {/* Name + description */}
                <div className="flex-1 min-w-0">
                  <span className="text-sm font-medium text-gray-800 truncate block">
                    {playlist.name}
                  </span>
                  {playlist.description && (
                    <span className="text-xs text-gray-400 truncate block">
                      {playlist.description}
                    </span>
                  )}
                </div>

                {/* Item count badge */}
                {playlist.itemCount > 0 && (
                  <span className="shrink-0 text-center min-w-5 h-5 px-1.5 rounded-full bg-blue-100 text-blue-700 text-xs font-medium tabular-nums">
                    {playlist.itemCount}
                  </span>
                )}
              </div>
            );
          })
        )}
      </div>
    </div>
  );
};

export default SFWFolders;
