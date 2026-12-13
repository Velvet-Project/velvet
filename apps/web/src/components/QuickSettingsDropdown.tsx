import React, { Suspense, lazy, useState, useRef, useEffect } from 'react';
import { useFocusTrap } from '../hooks/useFocusTrap';
import { usePersonalizationToggle } from '../hooks/usePersonalizationToggle';
import { CogIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';

const loadPanel = () => import('./QuickSettingsPanel');
const QuickSettingsPanel = lazy(loadPanel);
const warmPanel = () => {
  void loadPanel().catch(() => undefined);
};

// Mount inside Suspense so focus moves only once the controls exist.
function FocusedPanel(props: React.ComponentProps<typeof QuickSettingsPanel>) {
  const { containerRef } = useFocusTrap(true, props.onClose);
  return (
    <div ref={containerRef}>
      <QuickSettingsPanel {...props} />
    </div>
  );
}

const QuickSettingsDropdown: React.FC = () => {
  const [isOpen, setIsOpen] = useState(false);

  const personalization = usePersonalizationToggle();
  const { reset } = personalization;
  useEffect(() => {
    if (!isOpen) reset();
  }, [isOpen, reset]);
  const close = () => setIsOpen(false);
  const dropdownRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!isOpen) return;
    const handleClickOutside = (event: MouseEvent) => {
      if (dropdownRef.current && !dropdownRef.current.contains(event.target as Node)) {
        setIsOpen(false);
      }
    };
    document.addEventListener('mousedown', handleClickOutside);
    return () => document.removeEventListener('mousedown', handleClickOutside);
  }, [isOpen]);

  return (
    <div className="relative" ref={dropdownRef}>
      <button
        onFocus={warmPanel}
        onPointerEnter={warmPanel}
        onClick={() => setIsOpen(!isOpen)}
        className="p-2 min-h-[44px] min-w-[44px] flex items-center justify-center text-pearl-400 hover:text-pearl-100 transition-colors duration-200"
        aria-label={t`Quick Settings`}
        aria-haspopup="dialog"
        aria-expanded={isOpen}
        aria-controls="quick-settings-dialog"
      >
        <CogIcon className="h-5 w-5" />
      </button>

      {isOpen && (
        <Suspense fallback={<span role="status" className="sr-only">{t`Loading…`}</span>}>
          <FocusedPanel personalization={personalization} onClose={close} />
        </Suspense>
      )}
    </div>
  );
};

export default QuickSettingsDropdown;
