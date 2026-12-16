import React, { useState, useRef, useEffect, useCallback } from 'react';
import { useSettings } from '../app/context/SettingsProvider';
import { useAppLocale } from '../i18n/LinguiAppProvider';
import { NeutralCategoryIcon } from './icons/CategoryIcons';
import { categoryIconMap } from './icons/categoryIconMap';
import { useDiscreetMode } from '../modules/discreet/discreetMode';
import type { ContentFilter } from '../types/filters';
import { t } from '@lingui/core/macro';

interface CategoryOption {
  value: ContentFilter;
  label: string;
}

const getCategoryOptions = (): CategoryOption[] => [
  { value: 'all', label: t`All` },
  { value: 'straight', label: t`Straight` },
  { value: 'gay', label: t`Gay` },
  { value: 'trans', label: t`Trans` },
];

const ContentCategoryDropdown: React.FC = () => {
  const { contentCategory, setContentCategory, sessionMode } = useSettings();
  const discreet = useDiscreetMode();
  const { locale } = useAppLocale();
  const [isOpen, setIsOpen] = useState(false);
  const containerRef = useRef<HTMLDivElement>(null);
  const buttonRef = useRef<HTMLButtonElement>(null);
  const useNeutralGayIcon = locale.startsWith('ar');
  const getCategoryIcon = useCallback(
    (value: ContentFilter) =>
      useNeutralGayIcon && value === 'gay' ? NeutralCategoryIcon : categoryIconMap[value],
    [useNeutralGayIcon]
  );

  const CurrentIcon = getCategoryIcon(contentCategory);

  const handleToggle = useCallback(() => {
    setIsOpen((prev) => !prev);
  }, []);

  const handleSelect = useCallback(
    (value: ContentFilter) => {
      setContentCategory(value);
      setIsOpen(false);
      buttonRef.current?.focus();
    },
    [setContentCategory]
  );

  const handleKeyDown = useCallback(
    (e: React.KeyboardEvent<HTMLDivElement>) => {
      if (!isOpen) return;
      if (e.key === 'Escape') {
        setIsOpen(false);
        buttonRef.current?.focus();
      }
    },
    [isOpen]
  );

  useEffect(() => {
    if (!isOpen) return;
    const handleClickOutside = (e: MouseEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setIsOpen(false);
      }
    };
    document.addEventListener('mousedown', handleClickOutside);
    return () => {
      document.removeEventListener('mousedown', handleClickOutside);
    };
  }, [isOpen]);

  const categoryOptions = getCategoryOptions();
  const currentLabel =
    categoryOptions.find((opt) => opt.value === contentCategory)?.label ?? t`All`;

  return (
    <div
      ref={containerRef}
      data-category={
        discreet || useNeutralGayIcon || sessionMode === 'ghost' ? undefined : contentCategory
      }
      className="relative"
      onKeyDown={handleKeyDown}
    >
      <button
        ref={buttonRef}
        type="button"
        onClick={handleToggle}
        aria-haspopup="listbox"
        aria-expanded={isOpen}
        aria-label={t`Content type: ${currentLabel}`}
        className="flex items-center justify-center w-11 h-11 rounded-lg text-pearl-300 hover:text-pearl-100 hover:bg-noir-700 transition-colors duration-150"
      >
        <CurrentIcon size={18} />
      </button>

      {isOpen && (
        <ul
          role="listbox"
          aria-label={t`Content type`}
          className="absolute end-0 mt-2 w-36 bg-noir-800 border border-noir-700 rounded-lg shadow-lg animate-fade-in z-50 overflow-hidden"
        >
          {categoryOptions.map((option) => {
            const Icon = getCategoryIcon(option.value);
            const isSelected = contentCategory === option.value;
            return (
              <li
                key={option.value}
                role="option"
                aria-selected={isSelected}
                onClick={() => handleSelect(option.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault();
                    handleSelect(option.value);
                  }
                }}
                tabIndex={0}
                className={`flex items-center gap-3 px-3 min-h-[44px] cursor-pointer text-sm transition-colors duration-100 ${
                  isSelected
                    ? 'text-pearl-100 bg-noir-700'
                    : 'text-pearl-300 hover:text-pearl-100 hover:bg-noir-700'
                }`}
              >
                <Icon size={16} />
                <span>{option.label}</span>
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
};

export default ContentCategoryDropdown;
