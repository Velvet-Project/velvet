import React, { useEffect, useState } from 'react';
import { useNavigate } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';

import { useReducedMotion } from '../../platform/velvet/webMotionPolicy';
import { useAppScrollSurface } from '../../app/context/AppScrollSurfaceContext';
import {
  getSettingsSectionLabel,
  isSettingsSectionId,
  revealSettingsSection,
  settingsSectionElementId,
} from './settingsSections';
import type { SettingsSectionId } from './settingsSections';

/** How far below the scroll surface's top a section heading counts as the current section. */
const ACTIVE_OFFSET_PX = 96;

interface SettingsSectionNavProps {
  /** The sections the page renders, in order. */
  sections: SettingsSectionId[];
  /** The rendered section the URL names, if any. */
  targetSection?: SettingsSectionId;
  /** Called before the list scrolls to a section the viewer chose. */
  onChooseSection?: (id: SettingsSectionId) => void;
}

/**
 * The list of Settings sections: a sticky column beside the content on wide screens and a
 * compact section selector above it on phones. The section in view is marked
 * `aria-current`.
 */
const SettingsSectionNav: React.FC<SettingsSectionNavProps> = ({
  sections,
  targetSection,
  onChooseSection,
}) => {
  const surface = useAppScrollSurface();
  const reducedMotion = useReducedMotion();
  const navigate = useNavigate();
  const [activeId, setActiveId] = useState<SettingsSectionId | undefined>(
    () => targetSection ?? sections[0]
  );
  const sectionsKey = sections.join(' ');
  // A marker for a section that is not rendered (e.g. Administration for a non-admin) falls
  // back to the first rendered one.
  const currentId = activeId && sections.includes(activeId) ? activeId : sections[0];

  useEffect(() => {
    if (targetSection) setActiveId(targetSection);
  }, [targetSection]);

  useEffect(() => {
    const ids = sectionsKey.split(' ').filter(isSettingsSectionId);
    const target: HTMLElement | Window = surface ?? window;
    let frame = 0;

    const update = () => {
      frame = 0;
      const top = surface ? surface.getBoundingClientRect().top : 0;
      const atEnd = surface
        ? surface.scrollTop + surface.clientHeight >= surface.scrollHeight - 2
        : window.innerHeight + window.scrollY >= document.documentElement.scrollHeight - 2;
      if (atEnd && (surface ? surface.scrollTop > 0 : window.scrollY > 0)) {
        setActiveId(ids[ids.length - 1]);
        return;
      }
      let current = ids[0];
      for (const id of ids) {
        const element = document.getElementById(settingsSectionElementId(id));
        if (element && element.getBoundingClientRect().top - top <= ACTIVE_OFFSET_PX) {
          current = id;
        }
      }
      setActiveId(current);
    };
    const onScroll = () => {
      if (!frame) frame = window.requestAnimationFrame(update);
    };

    target.addEventListener('scroll', onScroll, { passive: true });
    // Opened at a restored position (Back/Forward): mark the section that is actually in view.
    if ((surface ? surface.scrollTop : window.scrollY) > 0) onScroll();
    return () => {
      target.removeEventListener('scroll', onScroll);
      if (frame) window.cancelAnimationFrame(frame);
    };
  }, [sectionsKey, surface]);

  const choose = (id: SettingsSectionId) => {
    setActiveId(id);
    // Choosing the section the URL already names does not change the URL.
    if (id !== targetSection) onChooseSection?.(id);
    void navigate({
      to: '/settings',
      hash: id,
      replace: true,
      resetScroll: false,
      hashScrollIntoView: false,
    });
    revealSettingsSection(id, { focus: true, smooth: !reducedMotion });
  };
  return (
    <nav aria-label={t`Settings sections`} className="lg:sticky lg:top-6">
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
