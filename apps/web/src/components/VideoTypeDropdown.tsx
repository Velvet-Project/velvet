import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  CubeTransparentIcon,
  ComputerDesktopIcon,
  DevicePhoneMobileIcon,
  VideoCameraIcon,
} from '@heroicons/react/24/outline';
import { useSettings } from '../app/context/SettingsProvider';
import type { VRFilter } from '../types/filters';
import { t } from '@lingui/core/macro';

export type VideoMode = VRFilter | 'clips';

interface VideoTypeOption {
  value: VideoMode;
  label: string;
  Icon: React.ComponentType<React.ComponentProps<'svg'>>;
}

const getVideoTypeOptions = (includeClips: boolean): VideoTypeOption[] => {
  const options: VideoTypeOption[] = [
    { value: 'all', label: t`All`, Icon: VideoCameraIcon },
    { value: 'no-vr', label: t`Standard`, Icon: ComputerDesktopIcon },
    { value: 'vr-only', label: t`VR`, Icon: CubeTransparentIcon },
  ];
  if (includeClips) options.push({ value: 'clips', label: t`Clips`, Icon: DevicePhoneMobileIcon });
  return options;
};

export const VideoTypeSegments = React.memo(function VideoTypeSegments({
  value,
  onChange,
  isFilm,
}: {
  value: VideoMode;
  onChange: (value: VideoMode) => void;
  isFilm: boolean;
}) {
  const name = React.useId();
  return (
    <fieldset className="mb-2 flex w-full min-w-0 rounded-lg bg-noir-850 p-1 sm:w-fit">
      <legend className="sr-only">{t`Video type`}</legend>
      {getVideoTypeOptions(!isFilm).map(({ value: mode, label, Icon }) => (
        <label
          key={mode}
          className="relative flex min-h-11 flex-auto cursor-pointer items-center justify-center gap-1.5 rounded-md px-1 text-xs font-medium text-pearl-300 hover:bg-noir-800 has-[:checked]:bg-crimson-600 has-[:checked]:text-white has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-crimson-300 min-[400px]:text-sm sm:px-4"
        >
          <input
            className="sr-only"
            type="radio"
            name={name}
            value={mode}
            checked={mode === value}
            onChange={() => onChange(mode)}
          />
          <Icon aria-hidden="true" className="hidden size-4 min-[375px]:block" />
          {label}
        </label>
      ))}
    </fieldset>
  );
});

const VideoTypeDropdown: React.FC<{
  showClips?: boolean;
  clipsActive?: boolean;
  onClipsChange?: (active: boolean) => void;
}> = ({ showClips = false, clipsActive = false, onClipsChange }) => {
  const { vrFilter, setVRFilter } = useSettings();
  const [isOpen, setIsOpen] = useState(false);
  const containerRef = useRef<HTMLDivElement>(null);
  const buttonRef = useRef<HTMLButtonElement>(null);
  const videoTypeOptions = getVideoTypeOptions(showClips);
  const selected = clipsActive ? 'clips' : vrFilter;
  const currentOption = videoTypeOptions.find((option) => option.value === selected);
  const currentLabel = currentOption?.label ?? t`All`;
  const CurrentIcon = currentOption?.Icon ?? VideoCameraIcon;

  const handleToggle = useCallback(() => {
    setIsOpen((prev) => !prev);
  }, []);

  const handleSelect = useCallback(
    (value: VideoMode) => {
      if (value !== 'clips') setVRFilter(value);
      if (clipsActive !== (value === 'clips')) onClipsChange?.(value === 'clips');
      setIsOpen(false);
      buttonRef.current?.focus();
    },
    [setVRFilter, clipsActive, onClipsChange]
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

  return (
    <div ref={containerRef} className="relative" onKeyDown={handleKeyDown}>
      <button
        ref={buttonRef}
        type="button"
        onClick={handleToggle}
        aria-haspopup="listbox"
        aria-expanded={isOpen}
        aria-label={t`Video type: ${currentLabel}`}
        className="flex h-11 w-11 items-center justify-center rounded-lg text-pearl-300 transition-colors duration-150 hover:bg-noir-700 hover:text-pearl-100"
      >
        <CurrentIcon className="h-[18px] w-[18px]" />
      </button>

      {isOpen && (
        <ul
          role="listbox"
          aria-label={t`Video type`}
          className="absolute end-0 z-50 mt-2 w-36 overflow-hidden rounded-lg border border-noir-700 bg-noir-800 shadow-lg animate-fade-in"
        >
          {videoTypeOptions.map(({ value, label, Icon }) => {
            const isSelected = selected === value;
            return (
              <li
                key={value}
                role="option"
                aria-selected={isSelected}
                onClick={() => handleSelect(value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault();
                    handleSelect(value);
                  }
                }}
                tabIndex={0}
                className={`flex min-h-[44px] cursor-pointer items-center gap-3 px-3 text-sm transition-colors duration-100 ${
                  isSelected
                    ? 'bg-noir-700 text-pearl-100'
                    : 'text-pearl-300 hover:bg-noir-700 hover:text-pearl-100'
                }`}
              >
                <Icon className="h-4 w-4" />
                <span>{label}</span>
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
};

export default VideoTypeDropdown;
