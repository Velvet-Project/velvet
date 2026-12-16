import React from 'react';
import { useNavigate } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';
import {
  getSettingsSectionLabel,
  isSettingsSectionId,
  type SettingsSectionId,
} from './settingsSections';

interface SettingsSectionNavProps {
  sections: SettingsSectionId[];
  targetSection?: SettingsSectionId;
}

const SettingsSectionNav: React.FC<SettingsSectionNavProps> = ({ sections, targetSection }) => {
  const navigate = useNavigate();
  const currentId = targetSection ?? sections[0];
  const choose = (id: SettingsSectionId) => {
    void navigate({
      to: '/settings',
      hash: id,
      replace: true,
      resetScroll: false,
      hashScrollIntoView: false,
    });
  };
  return (
    <nav aria-label={t`Settings sections`} className="sticky top-0 z-10 bg-noir-900 p-3">
      <select
        aria-label={t`Settings sections`}
        className="min-h-[44px] w-full rounded-md border border-noir-700 bg-noir-850 px-3 lg:hidden"
        value={currentId}
        onChange={(event) => {
          const id = event.target.value;
          if (isSettingsSectionId(id)) choose(id);
        }}
      >
        {sections.map((id) => (
          <option key={id} value={id}>
            {getSettingsSectionLabel(id)}
          </option>
        ))}
      </select>
      <ul className="-mx-4 hidden lg:flex gap-1 overflow-x-auto px-4 pb-1 lg:mx-0 lg:flex-col lg:overflow-visible lg:px-0 lg:pb-0">
        {sections.map((id) => {
          const isActive = currentId === id;
          return (
            <li key={id} className="flex-shrink-0">
              {/* A plain anchor: the router's Link marks every same-page link aria-current="page". */}
              <a
                href={`/settings#${id}`}
                aria-current={isActive ? 'location' : undefined}
                onClick={(event) => {
                  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey) {
                    return;
                  }
                  event.preventDefault();
                  choose(id);
                }}
                className={`flex min-h-[44px] items-center whitespace-nowrap rounded-md px-3 text-sm transition-colors duration-150 focus-visible:outline focus-visible:outline-2 focus-visible:outline-crimson-400 lg:rounded-s-none lg:border-s-2 ${
                  isActive
                    ? 'bg-noir-800 text-pearl-50 lg:border-crimson-500'
                    : 'text-pearl-400 hover:bg-noir-850 hover:text-pearl-100 lg:border-transparent'
                }`}
              >
                {getSettingsSectionLabel(id)}
              </a>
            </li>
          );
        })}
      </ul>
    </nav>
  );
};

export default SettingsSectionNav;
