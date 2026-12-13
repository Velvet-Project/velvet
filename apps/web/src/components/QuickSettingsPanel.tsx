import React, { Suspense, lazy } from 'react';
import { useNavigate } from '@tanstack/react-router';
import { useSessionAuth } from '../app/context/SessionAuthProvider';
import { useSettings } from '../app/context/SettingsProvider';
import type { PersonalizationToggle } from '../hooks/usePersonalizationToggle';
import { hasAdminAccess } from '../platform/admin/access';

// Shown only while Core asks for the PIN (or after a failed one), so it loads then.
const PersonalizationPinPrompt = lazy(() => import('./PersonalizationPinPrompt'));

import { t } from '@lingui/core/macro';

export default function QuickSettingsPanel({
  onClose,
  personalization,
}: {
  onClose: () => void;
  personalization: PersonalizationToggle;
}) {
  const { isAuthenticated, user } = useSessionAuth();
  const { blurImagesEnabled, setBlurImagesEnabled, recommendationMode } = useSettings();
  const navigate = useNavigate();

  return (
    <div
      id="quick-settings-dialog"
      className="absolute end-0 mt-2 w-[calc(100vw-24px)] sm:w-72 bg-noir-800 border border-noir-700 rounded-lg shadow-dropdown z-50 transition-all duration-150 ease-smooth max-h-[calc(100dvh-100px)] overflow-y-auto"
      style={{ maxWidth: 'min(calc(100vw - 24px), 18rem)' }}
      role="dialog"
      aria-modal="false"
      aria-labelledby="quick-settings-menu-label"
    >
      <div className="p-4 space-y-4">
        <h3
          id="quick-settings-menu-label"
          className="text-pearl-100 font-medium text-sm font-display"
        >
          {t`Quick Settings`}
        </h3>

        {/* Blur images toggle */}
        <div className="flex items-center justify-between min-h-[44px]">
          <label id="quick-settings-blur-images-label" className="text-xs text-pearl-400">
            {t`Blur images`}
          </label>
          <button
            onClick={() => setBlurImagesEnabled(!blurImagesEnabled)}
            className={`relative inline-flex h-7 w-12 items-center rounded-full transition-all duration-200 ${
              blurImagesEnabled ? 'bg-crimson-600' : 'bg-noir-600'
            }`}
            aria-checked={blurImagesEnabled}
            aria-labelledby="quick-settings-blur-images-label"
            role="switch"
          >
            <span
              className={`inline-block h-4 w-4 transform rounded-full bg-pearl-50 transition-transform duration-200 ${
                blurImagesEnabled
                  ? 'translate-x-6 rtl:-translate-x-6'
                  : 'translate-x-1 rtl:-translate-x-1'
              }`}
            />
          </button>
        </div>

        {/* Personalization toggle — PIN-gated re-enable */}
        <div className="space-y-3 pt-2 border-t border-noir-700">
          <div className="flex items-center justify-between gap-3 min-h-[44px]">
            <div className="flex-1">
              <label
                id="quick-settings-personalization-label"
                className="text-xs text-pearl-300 font-medium"
              >
                {t`Personalization`}
              </label>
              <p className="text-xs text-pearl-500 mt-0.5">
                {recommendationMode === 'off'
                  ? 'Disabled'
                  : isAuthenticated
                    ? 'Synced with your account'
                    : 'Saved on this device'}
              </p>
            </div>
            <button
              onClick={() => void personalization.toggle()}
              disabled={personalization.isBusy && !personalization.isPromptOpen}
              className={`relative inline-flex h-7 w-12 items-center rounded-full transition-all duration-200 flex-shrink-0 ${
                recommendationMode !== 'off' ? 'bg-crimson-600' : 'bg-noir-600'
              }`}
              aria-checked={recommendationMode !== 'off'}
              aria-labelledby="quick-settings-personalization-label"
              role="switch"
            >
              <span
                className={`inline-block h-4 w-4 transform rounded-full bg-pearl-50 transition-transform duration-200 ${
                  recommendationMode !== 'off'
                    ? 'translate-x-6 rtl:-translate-x-6'
                    : 'translate-x-1 rtl:-translate-x-1'
                }`}
              />
            </button>
          </div>

          {/* PIN prompt — shown when Core requires the PIN to re-enable personalization */}
          {(personalization.isPromptOpen || personalization.error) && (
            <Suspense fallback={null}>
              <PersonalizationPinPrompt gate={personalization} idPrefix="quick-settings" />
            </Suspense>
          )}
        </div>

        {/* Links to full settings and administration */}
        <div className="pt-3 border-t border-noir-700">
          {hasAdminAccess(user) && (
            <button
              onClick={() => {
                onClose();
                navigate({ to: '/admin' });
              }}
              className="mb-2 flex min-h-[44px] w-full items-center justify-center rounded-lg bg-noir-850 px-3 py-3 text-xs text-pearl-300 transition-colors hover:bg-noir-700 hover:text-pearl-100"
            >
              {t`Administration`}
            </button>
          )}
          <button
            onClick={() => {
              onClose();
              navigate({ to: '/settings' });
            }}
            className="w-full flex items-center justify-center px-3 py-3 min-h-[44px] text-xs text-pearl-300 hover:text-pearl-100 bg-noir-850 hover:bg-noir-700 rounded-lg transition-all duration-200"
          >
            {t`All Settings`}
          </button>
        </div>
      </div>
    </div>
  );
}
