import { getFormattingLocale } from '../../../i18n/formattingLocale';
import { useSettings } from '../../context/SettingsProvider';
import { canonicalVideoFilter } from '../../../utils/canonicalVideoFilter';
import PolicyImage from '../../../components/PolicyImage';
// src/pages/sfw/SFWSenders.tsx
import React, { useMemo } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useSFWSearch } from '../../../components/sfw/SFWContext';
import { getProxyPath } from '../../../utils/media';
import { BuildingOfficeIcon } from '@heroicons/react/24/outline';
import { listEntityViews } from '../../../platform/velvet/catalogViewModels';
import { queryKeys } from '../../../platform/query/keys';
import { plural, t } from '@lingui/core/macro';
import { useAppLocale } from '../../../i18n/LinguiAppProvider';

interface Studio {
  id: string;
  name?: string | null;
  image_path?: string;
  sceneCount?: number;
  details?: string;
}

const SenderRow: React.FC<{ studio: Studio }> = ({ studio }) => {
  const avatarUrl = studio.image_path ? getProxyPath(studio.image_path) : null;
  const senderName = studio.name?.trim() || 'Unknown sender';
  const initials = senderName.slice(0, 2).toUpperCase();
  const emailDomain =
    senderName === 'Unknown sender'
      ? 'unknown.com'
      : senderName.toLowerCase().replace(/[^a-z0-9]/g, '') + '.com';

  return (
    <div className="flex items-center gap-4 px-6 py-3 border-b border-gray-100 hover:bg-gray-50 transition-colors cursor-default">
      {/* Logo / Avatar */}
      <div className="h-10 w-10 rounded-lg flex-shrink-0 overflow-hidden bg-gray-100 border border-gray-200 flex items-center justify-center">
        {avatarUrl ? (
          <PolicyImage src={avatarUrl} alt={senderName} className="h-full w-full object-cover" />
        ) : (
          <span className="text-gray-600 text-xs font-semibold">{initials}</span>
        )}
      </div>

      {/* Name and domain */}
      <div className="flex-1 min-w-0">
        <div className="text-sm font-medium text-gray-900 truncate">{senderName}</div>
        <div className="text-xs text-gray-500 truncate">
          {t`noreply@`}
          {emailDomain}
        </div>
      </div>

      {/* Scene count as message count */}
      {studio.sceneCount !== undefined && studio.sceneCount > 0 && (
        <div className="flex-shrink-0 text-xs text-gray-400 tabular-nums">
          {plural(studio.sceneCount, { one: '# email', other: '# emails' })}
        </div>
      )}

      {/* Icon */}
      <BuildingOfficeIcon className="h-4 w-4 text-gray-300 flex-shrink-0" />
    </div>
  );
};

const SFWSenders: React.FC = () => {
  const { searchQuery } = useSFWSearch();
  const { vrFilter } = useSettings();
  const video = canonicalVideoFilter(vrFilter);
  const { locale } = useAppLocale();

  const { data, isLoading: loading } = useQuery({
    queryKey: queryKeys.studios({ sort: 'name', direction: 'ASC', per_page: 100, page: 1, video }),
    queryFn: ({ signal }) =>
      listEntityViews('studio', null, signal, 100, undefined, 'name', { video }).then((page) => ({
        findStudios: { count: page.entities.length, studios: page.entities as Studio[] },
      })),
  });

  const studios: Studio[] = useMemo(() => {
    const all: Studio[] = data?.findStudios?.studios || [];
    if (!searchQuery) return all;
    const q = searchQuery.toLowerCase();
    return all.filter((s) => s.name?.toLowerCase().includes(q));
  }, [data, searchQuery]);

  return (
    <div className="flex flex-col h-full">
      {/* Senders header */}
      <div className="px-6 py-3 bg-gray-50 border-b border-gray-200 flex-shrink-0">
        <h2 className="text-sm font-medium text-gray-700">
          {t`Senders`}
          {data?.findStudios?.count ? (
            <span className="ms-2 text-gray-400 font-normal">
              ({data.findStudios.count.toLocaleString(getFormattingLocale(locale))})
            </span>
          ) : null}
        </h2>
      </div>

      <div className="flex-1 overflow-y-auto">
        {loading ? (
          <div className="flex items-center justify-center py-12 text-gray-400 text-sm">
            {t`Loading senders...`}
          </div>
        ) : studios.length === 0 ? (
          <div className="flex flex-col items-center justify-center py-12 text-gray-400">
            <span className="text-sm">{t`No senders yet`}</span>
          </div>
        ) : (
          studios.map((studio) => <SenderRow key={studio.id} studio={studio} />)
        )}
      </div>
    </div>
  );
};

export default SFWSenders;
