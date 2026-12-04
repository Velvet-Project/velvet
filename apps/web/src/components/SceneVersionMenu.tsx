import React, { useEffect, useId, useRef, useState } from 'react';
import { RectangleStackIcon } from '@heroicons/react/24/outline';

import { t } from '@lingui/core/macro';

/** The Auto entry's value: the server picks the version. */
export const AUTO_VERSION = -2;

export interface SceneVersionOption {
  label: string;
  value: number;
  /** The Auto entry; its label shows the current quality. */
  auto?: boolean;
}

interface SceneVersionMenuProps {
  files: SceneVersionOption[];
  activeFileIndex: number;
  /** The quality playing now, shown on the Auto entry. */
  autoQuality?: string;
  onSelectVersion: (index: number) => void;
  className?: string;
}

const RESOLUTION_PATTERN = /^(\d{3,4})p$/i;

const getVersionDisplayParts = (label: string) => {
  const tokens = label.split(/\s+/).filter(Boolean);
  const resolution = tokens.find((token) => RESOLUTION_PATTERN.test(token));
  const resolutionMatch = resolution?.match(RESOLUTION_PATTERN);
  const resolutionValue = resolutionMatch ? Number(resolutionMatch[1]) : 0;
  const labeled4K = tokens.some((token) => /^4k$/i.test(token));

  return {
    badge: resolutionValue >= 2160 || labeled4K ? '4K' : resolutionValue >= 720 ? 'HD' : undefined,
  };
};

const SceneVersionMenu: React.FC<SceneVersionMenuProps> = ({
  files,
  activeFileIndex,
  autoQuality,
  onSelectVersion,
  className = '',
}) => {
  const [isOpen, setIsOpen] = useState(false);
  const menuId = useId();
  const rootRef = useRef<HTMLDivElement | null>(null);

  const optionLabel = (file: SceneVersionOption) =>
    file.auto ? (autoQuality ? t`Auto · ${autoQuality}` : t`Auto`) : file.label;
  const activeFile = files.find((file) => file.value === activeFileIndex);
  const activeLabel = activeFile ? optionLabel(activeFile) : '';
  const activeVersion = getVersionDisplayParts(activeLabel);

  useEffect(() => {
    if (!isOpen) {
      return;
    }

    const handlePointerDown = (event: PointerEvent) => {
      if (!rootRef.current?.contains(event.target as Node)) {
        setIsOpen(false);
      }
    };

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setIsOpen(false);
      }
    };

    document.addEventListener('pointerdown', handlePointerDown);
    document.addEventListener('keydown', handleKeyDown);

    return () => {
      document.removeEventListener('pointerdown', handlePointerDown);
      document.removeEventListener('keydown', handleKeyDown);
    };
  }, [isOpen]);

  if (files.length <= 1) {
    return null;
  }

  return (
    <div
      ref={rootRef}
      className={`relative inline-flex items-center ${className}`}
      onPointerDown={(event) => event.stopPropagation()}
    >
      <button
        type="button"
        aria-label={activeLabel ? `Version: ${activeLabel}` : t`Version`}
        data-scene-version-trigger=""
        aria-haspopup="listbox"
        aria-expanded={isOpen}
        aria-controls={menuId}
        onClick={() => setIsOpen((open) => !open)}
        className="vds-button group !h-10 !w-auto min-w-10 !rounded-full !px-2.5 text-pearl-50 transition-colors hover:!bg-white/15 focus:outline-none focus-visible:ring-2 focus-visible:ring-crimson-500"
      >
        <span className="flex items-center gap-1.5">
          <RectangleStackIcon aria-hidden="true" className="h-5 w-5 text-pearl-50" />
          {activeVersion.badge ? (
            <span className="rounded-[2px] bg-crimson-600 px-1 py-[1px] text-[9px] font-black uppercase leading-none tracking-normal text-pearl-50">
              {activeVersion.badge}
            </span>
          ) : null}
        </span>
      </button>

      {isOpen ? (
        <div
          id={menuId}
          role="listbox"
          aria-label={t`Version`}
          className="absolute bottom-full end-0 z-[90] mb-3 max-h-[60vh] w-[min(22rem,calc(100vw-2rem))] overflow-y-auto rounded-xl border border-white/10 bg-noir-950/85 p-2 text-start shadow-2xl shadow-black/70 backdrop-blur-xl"
        >
          <div className="px-3 pb-2 pt-2 text-[11px] font-bold uppercase tracking-[0.18em] text-pearl-400">
            {t`Version`}
          </div>
          <div className="space-y-0.5">
            {files.map((file) => {
              const isActive = file.value === activeFileIndex;

              return (
                <button
                  key={file.value}
                  type="button"
                  role="option"
                  aria-selected={isActive}
                  onClick={() => {
                    onSelectVersion(file.value);
                    setIsOpen(false);
                  }}
                  className={`flex min-h-12 w-full items-center justify-between gap-4 rounded-lg px-3 py-2 text-start text-sm font-semibold transition-colors ${
                    isActive
                      ? 'bg-white/[0.12] text-pearl-50'
                      : 'text-pearl-200 hover:bg-white/10 hover:text-pearl-50'
                  }`}
                >
                  <span className="min-w-0 truncate">{optionLabel(file)}</span>
                  {isActive ? (
                    <span className="rounded-md bg-white/15 px-2 py-0.5 text-xs font-semibold text-pearl-100">
                      {t`Playing`}
                    </span>
                  ) : null}
                </button>
              );
            })}
          </div>
        </div>
      ) : null}
    </div>
  );
};

export default SceneVersionMenu;
