import React from 'react';
import { Link } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';
import { useAppLocale } from '../i18n/LinguiAppProvider';

export default function CollectionNavigation({
  active,
}: {
  active: 'collection' | 'releases' | 'lists';
}) {
  useAppLocale();
  return (
    <nav aria-label={t`My Collection`} className="mb-2 flex flex-wrap gap-2 sm:mb-6">
      {(
        [
          { key: 'collection', to: '/collection', label: t`Collection` },
          { key: 'releases', to: '/releases', label: t`New releases` },
          { key: 'lists', to: '/playlists', label: t`Lists` },
        ] as const
      ).map((section) => (
        <Link
          key={section.key}
          to={section.to}
          aria-current={active === section.key ? 'page' : undefined}
          className={`inline-flex min-h-[44px] items-center rounded-lg px-2 py-2 sm:px-4 text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 ${
            active === section.key
              ? 'bg-crimson-600 text-pearl-50'
              : 'bg-noir-800 text-pearl-400 hover:bg-noir-700 hover:text-pearl-200'
          }`}
        >
          {section.label}
        </Link>
      ))}
    </nav>
  );
}
