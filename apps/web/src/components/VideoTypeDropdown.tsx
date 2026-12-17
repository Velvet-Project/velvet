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

interface VideoTypeOption {
  value: VRFilter;
  label: string;
  Icon: React.ComponentType<React.ComponentProps<'svg'>>;
}

const getVideoTypeOptions = (includeClips: boolean): VideoTypeOption[] => {
  const options: VideoTypeOption[] = [
    { value: 'all', label: t`All`, Icon: VideoCameraIcon },
    { value: 'no-vr', label: t`Standard`, Icon: ComputerDesktopIcon },
    { value: 'vr-only', label: t`VR`, Icon: CubeTransparentIcon },
  ];
  if (includeClips)
    options.push({ value: 'clips', label: t`Verticals`, Icon: DevicePhoneMobileIcon });
  return options;
};

const VideoTypeDropdown: React.FC<{
  showClips?: boolean;
  clipsActive?: boolean;
  clearOrientation?: () => void;
}> = ({ showClips = true, clipsActive = false, clearOrientation }) => {
  const { vrFilter, setVRFilter } = useSettings();
  const [isOpen, setIsOpen] = useState(false);
  const containerRef = useRef<HTMLDivElement>(null);
  const buttonRef = useRef<HTMLButtonElement>(null);
  const videoTypeOptions = getVideoTypeOptions(showClips);
  const selected = clipsActive ? 'clips' : !showClips && vrFilter === 'clips' ? 'all' : vrFilter;
  const currentOption = videoTypeOptions.find((option) => option.value === selected);
  const currentLabel = currentOption?.label ?? t`All`;
  const CurrentIcon = currentOption?.Icon ?? VideoCameraIcon;

  const handleToggle = useCallback(() => {
    setIsOpen((prev) => !prev);
  }, []);

  const handleSelect = useCallback(
    (value: VRFilter) => {
      setVRFilter(value);
      if (clipsActive) clearOrientation?.();
      setIsOpen(false);
      buttonRef.current?.focus();
    },
    [setVRFilter, clipsActive, clearOrientation]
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
        title={currentLabel}
        className={`flex h-11 w-11 items-center justify-center rounded-lg transition-colors duration-150 ${
          selected === 'all'
            ? 'text-pearl-300 hover:bg-noir-700 hover:text-pearl-100'
            : 'bg-crimson-500/15 text-crimson-300 ring-1 ring-inset ring-crimson-400/50 hover:bg-crimson-500/25'
        }`}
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
