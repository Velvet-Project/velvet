import { getFormattingLocale } from '../../../i18n/formattingLocale';
import PolicyImage from '../../../components/PolicyImage';
// src/pages/sfw/SFWContacts.tsx
import React, { useMemo } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useSFWSearch } from '../../../components/sfw/SFWContext';
import { getProxyPath } from '../../../utils/media';
import { listEntityViews } from '../../../platform/velvet/catalogViewModels';
import { queryKeys } from '../../../platform/query/keys';
import { plural, t } from '@lingui/core/macro';
import { useAppLocale } from '../../../i18n/LinguiAppProvider';

interface Performer {
  id: string;
  name?: string | null;
  image_path?: string;
  sceneCount?: number;
  gender?: string;
  country?: string;
}

const ContactRow: React.FC<{ performer: Performer }> = ({ performer }) => {
  const avatarUrl = performer.image_path ? getProxyPath(performer.image_path) : null;
  const contactName = performer.name?.trim() || 'Unknown contact';
  const initials = contactName
    .split(' ')
    .slice(0, 2)
    .map((n) => n[0])
    .join('')
    .toUpperCase();
  const emailAddress =
    contactName === 'Unknown contact'
      ? 'unknown@contacts.com'
      : contactName.toLowerCase().replace(/\s+/g, '.') + '@contacts.com';

  return (
    <div className="flex items-center gap-4 px-6 py-3 border-b border-gray-100 hover:bg-gray-50 transition-colors cursor-default">
      {/* Avatar */}
      <div className="h-10 w-10 rounded-full flex-shrink-0 overflow-hidden bg-gray-200 flex items-center justify-center">
        {avatarUrl ? (
          <PolicyImage src={avatarUrl} alt={contactName} className="h-full w-full object-cover" />
        ) : (
          <span className="text-gray-600 text-sm font-medium">{initials}</span>
        )}
      </div>

      {/* Name and email */}
      <div className="flex-1 min-w-0">
        <div className="text-sm font-medium text-gray-900 truncate">{contactName}</div>
        <div className="text-xs text-gray-500 truncate">{emailAddress}</div>
      </div>

      {/* Scene count as "messages" */}
      {performer.sceneCount !== undefined && performer.sceneCount > 0 && (
        <div className="flex-shrink-0 text-xs text-gray-400 tabular-nums">
          {plural(performer.sceneCount, { one: '# message', other: '# messages' })}
        </div>
      )}
    </div>
  );
};

const SFWContacts: React.FC = () => {
  const { searchQuery } = useSFWSearch();
  const { locale } = useAppLocale();

  const { data, isLoading: loading } = useQuery({
    queryKey: queryKeys.performers({ sort: 'name', direction: 'ASC', per_page: 100, page: 1 }),
    queryFn: ({ signal }) =>
      listEntityViews('performer', null, signal, 50).then((page) => ({
        findPerformers: { count: page.entities.length, performers: page.entities as Performer[] },
      })),
  });

  const performers: Performer[] = useMemo(() => {
    const all: Performer[] = data?.findPerformers?.performers || [];
    if (!searchQuery) return all;
    const q = searchQuery.toLowerCase();
    return all.filter((p) => p.name?.toLowerCase().includes(q));
  }, [data, searchQuery]);

  // Group alphabetically
  const groups = useMemo(() => {
    const grouped: Record<string, Performer[]> = {};
    performers.forEach((p) => {
      const letter = p.name?.[0]?.toUpperCase() || '#';
      if (!grouped[letter]) grouped[letter] = [];
      grouped[letter].push(p);
    });
    return Object.entries(grouped).sort(([a], [b]) => a.localeCompare(b));
  }, [performers]);

  return (
    <div className="flex flex-col h-full">
      {/* Contacts header */}
      <div className="px-6 py-3 bg-gray-50 border-b border-gray-200 flex-shrink-0">
        <h2 className="text-sm font-medium text-gray-700">
          {t`Contacts`}
          {data?.findPerformers?.count ? (
            <span className="ms-2 text-gray-400 font-normal">
              ({data.findPerformers.count.toLocaleString(getFormattingLocale(locale))})
            </span>
          ) : null}
        </h2>
      </div>

      <div className="flex-1 overflow-y-auto">
        {loading ? (
          <div className="flex items-center justify-center py-12 text-gray-400 text-sm">
            {t`Loading contacts...`}
          </div>
        ) : performers.length === 0 ? (
          <div className="flex flex-col items-center justify-center py-12 text-gray-400">
            <span className="text-sm">{t`No contacts yet`}</span>
          </div>
        ) : (
          groups.map(([letter, groupPerformers]) => (
            <div key={letter}>
              <div className="px-6 py-1.5 bg-gray-50 border-b border-gray-100">
                <span className="text-xs font-semibold text-gray-500 uppercase tracking-wide">
                  {letter}
                </span>
              </div>
              {groupPerformers.map((performer) => (
                <ContactRow key={performer.id} performer={performer} />
              ))}
            </div>
          ))
        )}
      </div>
    </div>
  );
};

export default SFWContacts;
