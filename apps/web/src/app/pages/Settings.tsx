import React, { useEffect, useRef, useState } from 'react';
import { Link, useLocation, useRouter } from '@tanstack/react-router';
import { ChevronLeftIcon } from '@heroicons/react/24/outline';
import { useSettings } from '../context/SettingsProvider';
import type { ThumbnailSize } from '../context/SettingsProvider';
import { useSessionAuth } from '../context/SessionAuthProvider';
import { useVersion } from '../../hooks/useVersion';
import { isDownloadsEnabled } from '../../utils/userPreferences';
import { useCollectionsAvailability } from '../context/CollectionsProvider';
import { getSettingsCapabilities } from '../../platform/settings/capabilities';
import type { ContentFilter, VRFilter } from '../../types/filters';
import DeviceTokenManager from '../../components/DeviceTokenManager';
import DevicePairingPanel from '../../components/DevicePairingPanel';
import PersonalizationPinPrompt from '../../components/PersonalizationPinPrompt';
import { usePersonalizationToggle } from '../../hooks/usePersonalizationToggle';
import TimedActionPluginSettings from '../../modules/interactive/TimedActionPluginSettings';
import AccountSyncSettings from '../../components/settings/AccountSyncSettings';
import ModuleAvailabilitySettings from '../../components/settings/ModuleAvailabilitySettings';
import DiscreetModeSettings from '../../components/settings/DiscreetModeSettings';
import BlockedContentSettings from '../../components/settings/BlockedContentSettings';
import LanguageSettings from '../../components/settings/LanguageSettings';
import SettingsSectionNav from '../../components/settings/SettingsSectionNav';
import {
  SettingsCard,
  SettingsChoiceGroup,
  SettingsSection,
  SettingsSwitchRow,
  settingsGroupHeadingClass,
} from '../../components/settings/SettingsControls';
import {
  isSettingsSectionId,
  revealSettingsSection,
  settingsSectionElementId,
} from '../../components/settings/settingsSections';
import type { SettingsSectionId } from '../../components/settings/settingsSections';
import { useProblemReportsEnabled } from '../../modules/diagnostics/openProblemReport';
import { isHistoryTraversal } from '../../platform/router/historyActions';

import { t } from '@lingui/core/macro';

// Settings → Help loads on its own: most visits never need it.
const HelpSettings = React.lazy(() => import('../../components/settings/HelpSettings'));

interface SettingsProps {
  showModuleAvailability?: boolean;
}

/**
 * Settings, grouped by what the viewer is doing: Playback, Browsing, Accessibility, Privacy, Language,
 * Devices & sync, Help and About. Only the viewer's own preferences: the server's administration,
 * Client policy and People Identification included, is under Administration. Every control applies its change as
 * soon as it is used. Each section is a deep link target (`/settings#privacy`).
 */
const Settings: React.FC<SettingsProps> = ({ showModuleAvailability = true }) => {
  const {
    motionPreference,
    setMotionPreference,
    thumbnailSize,
    setThumbnailSize,
    videoPreviewEnabled,
    setVideoPreviewEnabled,
    easterEggsEnabled,
    setEasterEggsEnabled,
    blurImagesEnabled,
    setBlurImagesEnabled,
    contentCategory,
    setContentCategory,
    vrFilter,
    setVRFilter,
    watchedSceneVisibility,
    setWatchedSceneVisibility,
    videoPlayerType,
    setVideoPlayerType,
    recommendationMode,
  } = useSettings();
  const { isAuthenticated } = useSessionAuth();
  const { versionInfo } = useVersion();
  const router = useRouter();
  const hash = useLocation({ select: (location) => location.hash });
  const locationKey = useLocation({
    select: (location) => location.state.__TSR_key ?? location.href,
  });
  // The navigation whose section was already revealed, and a section the list scrolled to itself.
  const revealedKeyRef = useRef<string | null>(null);
  const chosenSectionRef = useRef<SettingsSectionId | null>(null);
  const [showEasterEggControls, setShowEasterEggControls] = useState(easterEggsEnabled);
  const versionTapCountRef = useRef(0);
  const versionTapTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const { available: collectionsEnabled } = useCollectionsAvailability();
  const settingsCapabilities = getSettingsCapabilities({
    collectionsEnabled,
    downloadsEnabled: isDownloadsEnabled(),
    isAuthenticated,
    recommendationMode,
    videoPlayerType,
  });
  const showAbout = Boolean(versionInfo) || showModuleAvailability;
  // Help offers Report a problem, only while this sign-in may send one.
  const showHelp = useProblemReportsEnabled();
  const sections: SettingsSectionId[] = [
    'playback',
    'browsing',
    'accessibility',
    'privacy',
    'language',
    'devices',
    ...(showHelp ? (['help'] as const) : []),
    ...(showAbout ? (['about'] as const) : []),
  ];
  const targetSection = isSettingsSectionId(hash) && sections.includes(hash) ? hash : undefined;

  const playerOptions: Array<{ value: 'vidstack' | 'native'; label: string; title: string }> = [
    {
      value: 'vidstack',
      label: t`Full player`,
      title: t`Vidstack with advanced playback controls.`,
    },
    {
      value: 'native',
      label: t`Browser player`,
      title: t`Native playback using your browser’s controls.`,
    },
  ];
  const contentCategoryOptions: Array<{ value: ContentFilter; label: string }> = [
    { value: 'all', label: t`All` },
    { value: 'straight', label: t`Straight` },
    { value: 'gay', label: t`Gay` },
    { value: 'trans', label: t`Trans` },
  ];
  const videoTypeOptions: Array<{ value: VRFilter; label: string }> = [
    { value: 'all', label: t`All` },
    { value: 'vr-only', label: t`VR` },
    { value: 'no-vr', label: t`No VR` },
  ];
  const watchedSceneVisibilityOptions = [
    { value: 'show' as const, label: t`Show watched scenes` },
    { value: 'hide' as const, label: t`Hide watched scenes` },
  ];
  const thumbnailSizeOptions: Array<{ value: ThumbnailSize; label: string }> = [
    { value: 'small', label: t`Small` },
    { value: 'medium', label: t`Standard` },
    { value: 'large', label: t`Large` },
  ];

  // Switching personalization back on goes through Core's personalization PIN.
  const personalization = usePersonalizationToggle();

  useEffect(
    () => () => {
      if (versionTapTimerRef.current) {
        clearTimeout(versionTapTimerRef.current);
      }
    },
    []
  );

  // A navigation to `/settings#<section>` (a fresh load, a link from another page or a hash
  // change on this one) opens that section with focus on its heading, once it is rendered.
  // Back and Forward keep the position the router restores instead.
  useEffect(() => {
    if (!targetSection || revealedKeyRef.current === locationKey) return;
    revealedKeyRef.current = locationKey;
    if (chosenSectionRef.current === targetSection) {
      chosenSectionRef.current = null;
      return;
    }
    if (isHistoryTraversal(router.history)) return;
    // After the router's own scroll handling for this navigation.
    window.requestAnimationFrame(() => {
      if (document.getElementById(settingsSectionElementId(targetSection))) {
        revealSettingsSection(targetSection, { focus: true, smooth: false });
      }
    });
  }, [locationKey, router, targetSection]);

  const handleVersionTap = () => {
    versionTapCountRef.current += 1;

    if (versionTapTimerRef.current) {
      clearTimeout(versionTapTimerRef.current);
    }

    if (versionTapCountRef.current >= 5) {
      versionTapCountRef.current = 0;
      setShowEasterEggControls(true);
      return;
    }

    versionTapTimerRef.current = setTimeout(() => {
      versionTapCountRef.current = 0;
    }, 3000);
  };

  return (
    <div className="min-h-screen bg-noir-950">
      <div className="mx-auto max-w-5xl px-4 py-6">
        <div className="flex items-center gap-3">
          <Link
            to="/"
            className="-ms-2 flex min-h-[44px] min-w-[44px] items-center justify-center text-pearl-400 transition-colors duration-200 hover:text-pearl-100"
            aria-label={t`Back to home`}
          >
            <ChevronLeftIcon className="rtl:-scale-x-100 h-5 w-5" />
          </Link>
          <h1 className="font-display text-xl font-semibold tracking-tight text-pearl-50">
            {t`Settings`}
          </h1>
        </div>

        <div className="mt-4 lg:mt-6 lg:grid lg:grid-cols-[12rem_minmax(0,1fr)] lg:items-start lg:gap-10">
          <SettingsSectionNav
            sections={sections}
            targetSection={targetSection}
            onChooseSection={(id) => {
              chosenSectionRef.current = id;
            }}
          />

          <div className="mt-6 max-w-2xl space-y-10 lg:mt-0">
            <SettingsSection id="playback">
              <SettingsCard>
                <SettingsChoiceGroup
                  label={t`Player`}
                  description={t`Use the full player for advanced controls. Try the browser player if playback fails.`}
                  options={playerOptions}
                  value={videoPlayerType}
                  onChange={setVideoPlayerType}
                />
                <SettingsSwitchRow
                  label={t`Hover previews`}
                  description={t`Play a short preview when you hover over a scene.`}
                  checked={videoPreviewEnabled}
                  onChange={setVideoPreviewEnabled}
                  switchLabel={t`Toggle video preview`}
                />
              </SettingsCard>
              <TimedActionPluginSettings />
            </SettingsSection>

            <SettingsSection id="browsing">
              <SettingsCard>
                <SettingsChoiceGroup
                  label={t`Content type`}
                  description={t`Choose the content type used by browse and search surfaces.`}
                  options={contentCategoryOptions}
                  value={contentCategory}
                  onChange={setContentCategory}
                  columnsClassName="grid-cols-2 sm:grid-cols-4"
                />
                <SettingsChoiceGroup
                  label={t`Video type`}
                  description={t`Choose whether video lists show VR scenes, non-VR scenes, or both.`}
                  options={videoTypeOptions}
                  value={vrFilter}
                  onChange={setVRFilter}
                  columnsClassName="grid-cols-3"
                />
                <SettingsChoiceGroup
                  label={t`Watched scenes`}
                  description={t`Choose whether discovery lists include scenes from your viewing history.`}
                  options={watchedSceneVisibilityOptions}
                  value={watchedSceneVisibility}
                  onChange={setWatchedSceneVisibility}
                  columnsClassName="grid-cols-1 sm:grid-cols-2"
                />
                <SettingsChoiceGroup
                  label={t`Thumbnail size`}
                  description={t`Choose how compact scene grids and recommendation feeds should feel.`}
                  options={thumbnailSizeOptions}
                  value={thumbnailSize}
                  onChange={setThumbnailSize}
                  columnsClassName="grid-cols-3"
                />
                <SettingsSwitchRow
                  label={t`Personalization`}
                  description={t`Use viewing history and saved items for personalized recommendations. Turning this off stops recording what you watch and hides personalization; your viewing history and collection are kept.`}
                  checked={recommendationMode !== 'off'}
                  onChange={() => void personalization.toggle()}
                  disabled={personalization.isBusy && !personalization.isPromptOpen}
                >
                  <PersonalizationPinPrompt
                    gate={personalization}
                    idPrefix="settings"
                    variant="page"
                  />
                </SettingsSwitchRow>
              </SettingsCard>
            </SettingsSection>

            <SettingsSection id="accessibility">
              <SettingsCard>
                <SettingsChoiceGroup
                  label={t`Motion`}
                  description={t`Control animations and automatic video previews.`}
                  options={[
                    { value: 'device', label: t`Match my device` },
                    { value: 'reduce', label: t`Reduce motion` },
                    { value: 'allow', label: t`Allow motion` },
                  ]}
                  value={motionPreference}
                  onChange={setMotionPreference}
                  columnsClassName="grid-cols-1 sm:grid-cols-3"
                />
              </SettingsCard>
            </SettingsSection>

            <SettingsSection id="privacy">
              <SettingsCard>
                <DiscreetModeSettings />
                <SettingsSwitchRow
                  label={t`Blur images`}
                  description={t`Blur thumbnails and preview imagery until you choose to reveal them.`}
                  checked={blurImagesEnabled}
                  onChange={setBlurImagesEnabled}
                />
                <BlockedContentSettings />
              </SettingsCard>
            </SettingsSection>

            <SettingsSection id="language">
              <SettingsCard>
                <LanguageSettings easterEggsEnabled={easterEggsEnabled} />
              </SettingsCard>
            </SettingsSection>

            <SettingsSection id="devices">
              <AccountSyncSettings />
              {settingsCapabilities.canManageDeviceTokens && (
                <section className="space-y-2" aria-labelledby="media-player-tokens-heading">
                  <h3 id="media-player-tokens-heading" className={settingsGroupHeadingClass}>
                    {t`Media player tokens`}
                  </h3>
                  <DevicePairingPanel />
                  <DeviceTokenManager />
                </section>
              )}
            </SettingsSection>

            {showHelp && (
              <SettingsSection id="help">
                {/* Report a problem to this server's administrator */}
                <React.Suspense fallback={null}>
                  <HelpSettings />
                </React.Suspense>
              </SettingsSection>
            )}

            {showAbout && (
              <SettingsSection id="about">
                {versionInfo && (
                  <SettingsCard>
                    <div className="py-2">
                      <button
                        type="button"
                        onClick={handleVersionTap}
                        className="flex min-h-[44px] w-full cursor-default select-none items-center justify-between gap-4 text-start"
                      >
                        <span className="text-sm text-pearl-200">{t`Version`}</span>{' '}
                        <span className="font-mono text-sm text-pearl-500">
                          {versionInfo.version}
                        </span>
                      </button>
                    </div>
                    {showEasterEggControls && (
                      <SettingsSwitchRow
                        label={t`Easter eggs`}
                        description={t`Enable playful hidden UI surprises.`}
                        checked={easterEggsEnabled}
                        onChange={setEasterEggsEnabled}
                        switchLabel={t`Toggle easter eggs`}
                      />
                    )}
                  </SettingsCard>
                )}
                {showModuleAvailability && <ModuleAvailabilitySettings />}
              </SettingsSection>
            )}
          </div>
        </div>
      </div>
    </div>
  );
};

export default Settings;
