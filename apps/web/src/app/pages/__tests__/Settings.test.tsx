import React from 'react';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { Outlet, useLocation, useRouter, type AnyRouter } from '@tanstack/react-router';
import userEvent from '@testing-library/user-event';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { APP_LOCALES, APP_LOCALE_LABELS } from '../../../i18n/runtime';
import { trackHistoryActions } from '../../../platform/router/historyActions';
import { queryClient } from '../../../platform/query/client';
import { queryKeys } from '../../../platform/query/keys';
import Settings from '../Settings';

const mockSetMotionPreference = vi.fn();
const mockSetThumbnailSize = vi.fn();
const mockSetVideoPreviewEnabled = vi.fn();
const mockSetVideoPlayerType = vi.fn();
const mockSetEasterEggsEnabled = vi.fn();
const mockSetBlurImagesEnabled = vi.fn();
const mockSetContentCategory = vi.fn();
const mockSetVRFilter = vi.fn();
const mockSetWatchedSceneVisibility = vi.fn();
const mockSetRecommendationMode = vi.fn();
const mockAddExcludedEntity = vi.fn();
const mockRemoveExcludedEntity = vi.fn();
const mockSetLocale = vi.fn();
let mockEasterEggsEnabled = false;
let mockWatchedSceneVisibility = 'show';
let mockRecommendationMode = 'account';
let mockVersionInfo: { version: string } | null = null;
let mockUser: Record<string, unknown> | null = null;
const mockSearchVelvetCatalog = vi.fn();

// Settings → Help shows while this sign-in may send a problem report.
const problemReports = vi.hoisted(() => ({ enabled: false }));
vi.mock('../../../modules/diagnostics/openProblemReport', () => ({
  useProblemReportsEnabled: () => problemReports.enabled,
}));
vi.mock('../../../components/settings/HelpSettings', () => ({
  default: () => <p>Report a problem…</p>,
}));
vi.mock('../../context/SettingsProvider', () => ({
  useSettings: () => ({
    motionPreference: 'device',
    setMotionPreference: mockSetMotionPreference,
    thumbnailSize: 'medium',
    setThumbnailSize: mockSetThumbnailSize,
    videoPreviewEnabled: true,
    setVideoPreviewEnabled: mockSetVideoPreviewEnabled,
    easterEggsEnabled: mockEasterEggsEnabled,
    setEasterEggsEnabled: mockSetEasterEggsEnabled,
    blurImagesEnabled: false,
    setBlurImagesEnabled: mockSetBlurImagesEnabled,
    contentCategory: 'all',
    setContentCategory: mockSetContentCategory,
    vrFilter: 'all',
    setVRFilter: mockSetVRFilter,
    watchedSceneVisibility: mockWatchedSceneVisibility,
    setWatchedSceneVisibility: mockSetWatchedSceneVisibility,
    videoPlayerType: 'vidstack',
    setVideoPlayerType: mockSetVideoPlayerType,
    recommendationMode: mockRecommendationMode,
    setRecommendationMode: mockSetRecommendationMode,
    excludedEntities: {
      scenes: [{ id: 'scene-1', name: 'Blocked Scene' }],
      studios: [{ id: 'studio-1', name: 'Blocked Studio' }],
      performers: [{ id: 'performer-1', name: 'Blocked Performer' }],
      tags: [{ id: 'tag-1', name: 'Blocked Tag' }],
    },
    addExcludedEntity: mockAddExcludedEntity,
    removeExcludedEntity: mockRemoveExcludedEntity,
  }),
}));

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ isAuthenticated: true, user: mockUser }),
}));

vi.mock('../../../i18n/LinguiAppProvider', () => ({
  useAppLocale: () => ({
    locale: 'en',
    availableLocales: APP_LOCALES,
    labels: APP_LOCALE_LABELS,
    isSwitchingLocale: false,
    setLocale: mockSetLocale,
  }),
}));

vi.mock('../../../hooks/useVersion', () => ({
  useVersion: () => ({ versionInfo: mockVersionInfo }),
}));

vi.mock('../../../components/DeviceTokenManager', () => ({
  default: () => <div data-testid="device-token-manager" />,
}));
vi.mock('../../../components/DevicePairingPanel', () => ({
  default: () => <div data-testid="device-pairing-panel" />,
}));

vi.mock('../../../components/settings/SyncConsentSettings', () => ({
  default: () => <div data-testid="sync-consent" />,
}));

vi.mock('../../../components/settings/ModuleAvailabilitySettings', () => ({
  default: () => <div data-testid="module-availability" />,
}));

vi.mock('../../../platform/velvet/catalogViewModels', () => ({
  getDefaultVelvetLibraryId: vi.fn().mockResolvedValue('library-1'),
}));

vi.mock('../../../platform/velvet/catalogDiscoverySdk', () => ({
  searchVelvetCatalog: (...args: unknown[]) => mockSearchVelvetCatalog(...args),
}));

const renderSettings = ({
  path = '/settings',
  showModuleAvailability = false,
}: { path?: string; showModuleAvailability?: boolean } = {}) =>
  render(
    <TanStackRouterTestProvider initialEntries={[path]}>
      <Settings showModuleAvailability={showModuleAvailability} />
    </TanStackRouterTestProvider>
  );

// The app router records Back/Forward; this layout does the same for the test router and
// keeps a handle on it so a test can navigate.
let testRouter: AnyRouter | null = null;
const TrackingLayout = () => {
  const router = useRouter();
  trackHistoryActions(router.history);
  testRouter = router;
  return <Outlet />;
};
const SettingsRoute = () =>
  useLocation({ select: (location) => location.pathname }) === '/settings' ? (
    <Settings showModuleAvailability={false} />
  ) : (
    <p>Home page</p>
  );
const renderWithHistory = (initialEntries: string[]) =>
  render(
    <TanStackRouterTestProvider initialEntries={initialEntries} layout={<TrackingLayout />}>
      <SettingsRoute />
    </TanStackRouterTestProvider>
  );
const navigateTo = async (to: string, hash?: string) => {
  await act(async () => {
    await testRouter?.navigate({ to, hash } as never);
  });
};
const privacyHeading = () => screen.getByRole('heading', { level: 2, name: 'Privacy' });
const syncFrames = () =>
  vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) => {
    callback(0);
    return 1;
  });

const section = (name: string): HTMLElement => screen.getByRole('region', { name });

const sectionLinks = (): string[] =>
  within(screen.getByRole('navigation', { name: 'Settings sections' }))
    .getAllByRole('link')
    .map((heading) => heading.textContent ?? '');

describe('Settings page', () => {
  beforeEach(() => {
    mockEasterEggsEnabled = false;
    mockWatchedSceneVisibility = 'show';
    mockRecommendationMode = 'account';
    queryClient.removeQueries({ queryKey: queryKeys.userDataStatus() });
    mockVersionInfo = null;
    mockUser = null;
    vi.clearAllMocks();
    mockSearchVelvetCatalog.mockReset();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    delete (Element.prototype as Partial<Element>).scrollIntoView;
  });

  it('groups the settings into sections in page order', async () => {
    mockVersionInfo = { version: '1.2.3' };
    renderSettings({ showModuleAvailability: true });

    expect(await screen.findByRole('heading', { level: 1, name: 'Settings' })).toBeTruthy();
    expect(sectionLinks()).toEqual([
      'Playback',
      'Browsing',
      'Accessibility',
      'Privacy',
      'Language',
      'Devices & sync',
      'About',
    ]);
    // Section ids, labels and controls never share an element id.
    const ids = Array.from(document.querySelectorAll('[id]'), (element) => element.id);
    expect(ids.filter((id, index) => ids.indexOf(id) !== index)).toEqual([]);
  });

  it('lets keyboard users open Accessibility and choose a motion preference', async () => {
    const user = userEvent.setup();
    renderSettings();
    const link = await screen.findByRole('link', { name: 'Accessibility' });
    link.focus();
    await user.keyboard('{Enter}');
    await waitFor(() =>
      expect(screen.getByRole('heading', { name: 'Accessibility' })).toHaveFocus()
    );

    const motion = within(section('Accessibility')).getByRole('group', { name: 'Motion' });
    const matchDevice = within(motion).getByRole('button', { name: 'Match my device' });
    expect(matchDevice).toHaveAttribute('aria-pressed', 'true');
    await user.tab();
    expect(matchDevice).toHaveFocus();
    await user.tab();
    expect(within(motion).getByRole('button', { name: 'Reduce motion' })).toHaveFocus();
    await user.keyboard(' ');
    expect(mockSetMotionPreference).toHaveBeenLastCalledWith('reduce');
    await user.tab();
    expect(within(motion).getByRole('button', { name: 'Allow motion' })).toHaveFocus();
    await user.keyboard('{Enter}');
    expect(mockSetMotionPreference).toHaveBeenLastCalledWith('allow');
  });

  it('keeps every existing control reachable in its new section', async () => {
    mockVersionInfo = { version: '1.2.3' };
    renderSettings({ showModuleAvailability: true });
    await screen.findByRole('region', { name: 'Playback' });

    const playback = section('Playback');
    expect(within(playback).getByRole('button', { name: 'Full player' })).toBeTruthy();
    expect(within(playback).getByRole('button', { name: 'Browser player' })).toBeTruthy();
    expect(within(playback).getByRole('switch', { name: 'Toggle video preview' })).toBeTruthy();
    expect(within(playback).getByRole('heading', { name: 'Interactive playback' })).toBeTruthy();
    expect(within(playback).getByRole('combobox', { name: 'Driver' })).toBeTruthy();

    fireEvent.click(within(playback).getByRole('button', { name: 'Browser player' }));
    fireEvent.click(within(playback).getByRole('switch', { name: 'Toggle video preview' }));

    // Browsing: content type, video type, watched scenes, thumbnail size, personalization.
    fireEvent.click(screen.getByRole('link', { name: 'Browsing' }));
    await screen.findByRole('region', { name: 'Browsing' });
    const browsing = section('Browsing');
    for (const name of ['Straight', 'Gay', 'Trans', 'VR', 'Small', 'Large']) {
      expect(within(browsing).getByRole('button', { name })).toBeTruthy();
    }
    expect(within(browsing).getAllByRole('button', { name: 'All' })).toHaveLength(2);
    expect(within(browsing).getByRole('group', { name: 'Content type' })).toBeTruthy();
    expect(within(browsing).getByRole('group', { name: 'Video type' })).toBeTruthy();
    expect(within(browsing).getByRole('group', { name: 'Watched scenes' })).toBeTruthy();
    expect(within(browsing).getByRole('group', { name: 'Thumbnail size' })).toBeTruthy();
    expect(within(browsing).getByRole('button', { name: 'Show watched scenes' })).toBeTruthy();
    expect(within(browsing).getByRole('button', { name: 'Hide watched scenes' })).toBeTruthy();
    expect(within(browsing).getByRole('switch', { name: 'Personalization' })).toBeTruthy();

    fireEvent.click(within(browsing).getByRole('button', { name: 'Gay' }));
    fireEvent.click(
      within(within(browsing).getByRole('group', { name: 'Video type' })).getByRole('button', {
        name: 'Standard',
      })
    );
    fireEvent.click(within(browsing).getByRole('button', { name: 'Hide watched scenes' }));
    fireEvent.click(within(browsing).getByRole('switch', { name: 'Personalization' }));

    // Privacy: discreet mode, blur images, blocked content.
    fireEvent.click(screen.getByRole('link', { name: 'Privacy' }));
    await screen.findByRole('region', { name: 'Privacy' });
    const privacy = section('Privacy');
    expect(within(privacy).getByRole('switch', { name: 'Discreet mode' })).toBeTruthy();
    expect(within(privacy).getByRole('switch', { name: 'Blur images' })).toBeTruthy();
    expect(within(privacy).getByText('Blocked content')).toBeTruthy();
    expect(within(privacy).getByLabelText('Block scenes')).toBeTruthy();
    expect(within(privacy).getByLabelText('Block performers')).toBeTruthy();
    expect(within(privacy).getByLabelText('Block tags')).toBeTruthy();
    for (const name of [
      'Remove blocked scene Blocked Scene',
      'Remove blocked studio Blocked Studio',
      'Remove blocked performer Blocked Performer',
      'Remove blocked tag Blocked Tag',
    ]) {
      expect(within(privacy).getByRole('button', { name })).toBeTruthy();
    }

    fireEvent.click(within(privacy).getByRole('switch', { name: 'Blur images' }));
    fireEvent.click(
      within(privacy).getByRole('button', { name: 'Remove blocked scene Blocked Scene' })
    );

    // Language: one select with every locale.
    fireEvent.click(screen.getByRole('link', { name: 'Language' }));
    await screen.findByRole('region', { name: 'Language' });
    const language = within(section('Language')).getByRole('combobox', { name: 'App language' });
    expect(within(language).getAllByRole('option')).toHaveLength(APP_LOCALES.length);

    // Devices & sync: settings sync and media player tokens.
    fireEvent.click(screen.getByRole('link', { name: 'Devices & sync' }));
    await screen.findByRole('region', { name: 'Devices & sync' });
    const devices = section('Devices & sync');
    expect(within(devices).getByRole('heading', { name: 'Settings sync' })).toBeTruthy();
    expect(within(devices).getByRole('heading', { name: 'Media player tokens' })).toBeTruthy();
    expect(within(devices).getByTestId('device-token-manager')).toBeTruthy();

    // About: version and module availability.
    fireEvent.click(screen.getByRole('link', { name: 'About' }));
    await screen.findByRole('region', { name: 'About' });
    const about = section('About');
    expect(within(about).getByRole('button', { name: /Version/ })).toBeTruthy();
    expect(within(about).getByTestId('module-availability')).toBeTruthy();

    // Back button.
    expect(screen.getByRole('link', { name: 'Back to home' })).toHaveAttribute('href', '/');

    expect(mockSetVideoPlayerType).toHaveBeenCalledWith('native');
    expect(mockSetVideoPreviewEnabled).toHaveBeenCalledWith(false);
    expect(mockSetBlurImagesEnabled).toHaveBeenCalledWith(true);
    expect(mockSetContentCategory).toHaveBeenCalledWith('gay');
    expect(mockSetVRFilter).toHaveBeenCalledWith('no-vr');
    expect(mockSetWatchedSceneVisibility).toHaveBeenCalledWith('hide');
    expect(mockSetRecommendationMode).toHaveBeenCalledWith('off');
    expect(mockRemoveExcludedEntity).toHaveBeenCalledWith('scenes', 'scene-1');
  });

  it.each([
    ['hide', 'off', true],
    ['hide', 'account', false],
    ['show', 'off', false],
  ])(
    'says that watched scenes are not hidden: %s with personalization %s: %s',
    async (visibility, mode, said) => {
      mockWatchedSceneVisibility = visibility;
      mockRecommendationMode = mode;
      renderSettings({ path: '/settings#browsing' });

      const group = await screen.findByRole('group', { name: 'Watched scenes' });
      expect(within(group).getByRole('button', { name: 'Hide watched scenes' })).toBeEnabled();
      expect(
        screen.queryAllByText('Watched scenes are not hidden while Personalization is off.')
      ).toHaveLength(said ? 1 : 0);
      expect(screen.queryAllByText(/^Choose whether discovery lists include/)).toHaveLength(
        said ? 0 : 1
      );
    }
  );

  it.each([
    ['hide', { available: true, watchedFilterAvailable: false }, true],
    ['hide', { available: true, watchedFilterAvailable: true }, false],
    ['hide', { available: false }, false],
    ['show', { available: true, watchedFilterAvailable: false }, false],
  ])('says how far %s reaches with %o: %s', async (visibility, status, limited) => {
    mockWatchedSceneVisibility = visibility;
    queryClient.setQueryData(queryKeys.userDataStatus(), status);
    renderSettings({ path: '/settings#browsing' });

    await screen.findByRole('heading', { level: 2, name: 'Browsing' });
    expect(screen.queryAllByText(/^Only your 100 most recently watched/)).toHaveLength(
      limited ? 1 : 0
    );
    expect(screen.queryAllByText(/^Choose whether discovery lists include/)).toHaveLength(
      limited ? 0 : 1
    );
  });

  it('claims to hide nothing while personalization is off', async () => {
    mockWatchedSceneVisibility = 'hide';
    mockRecommendationMode = 'off';
    queryClient.setQueryData(queryKeys.userDataStatus(), { available: true });
    renderSettings({ path: '/settings#browsing' });

    await screen.findByRole('heading', { level: 2, name: 'Browsing' });
    expect(screen.queryByText(/^Only your 100 most recently watched/)).toBeNull();
  });

  it('applies a thumbnail size at once, with no save button', async () => {
    const user = userEvent.setup();
    renderSettings({ path: '/settings#browsing' });

    const group = await screen.findByRole('group', { name: 'Thumbnail size' });
    expect(within(group).getByRole('button', { name: 'Standard' })).toHaveAttribute(
      'aria-pressed',
      'true'
    );

    await user.click(within(group).getByRole('button', { name: 'Large' }));

    expect(mockSetThumbnailSize).toHaveBeenCalledWith('large');
    expect(screen.queryByRole('button', { name: /save display settings/i })).toBeNull();
    expect(screen.queryByRole('button', { name: /reset display settings/i })).toBeNull();
  });

  it('switches language from one select that names each language in itself', async () => {
    const user = userEvent.setup();
    renderSettings({ path: '/settings#language' });

    const select = await screen.findByRole('combobox', { name: 'App language' });
    expect(select).toHaveValue('en');
    for (const locale of APP_LOCALES) {
      const option = within(select).getByRole('option', { name: APP_LOCALE_LABELS[locale] });
      expect(option).toHaveAttribute('lang', locale);
    }
    expect(within(select).getByRole('option', { name: 'English (UK)' })).toHaveValue('en-GB');

    await user.selectOptions(select, 'ar');
    expect(mockSetLocale).toHaveBeenCalledWith('ar');
    await user.selectOptions(select, 'he');
    expect(mockSetLocale).toHaveBeenCalledWith('he');
  });

  it('lets users search and add blocked scenes, performers, and tags from settings', async () => {
    const user = userEvent.setup();

    mockSearchVelvetCatalog.mockImplementation(
      (_libraryId: string, input: { kinds?: string[] }) => {
        const result =
          input.kinds?.[0] === 'scene'
            ? { id: 'scene-2', title: 'Search Scene' }
            : input.kinds?.[0] === 'performer'
              ? { id: 'performer-2', title: 'Search Performer' }
              : { id: 'tag-2', title: 'Search Tag' };
        return Promise.resolve({ items: [result], total: 1, nextCursor: null });
      }
    );

    renderSettings({ path: '/settings#privacy' });
    // The page focuses the section's heading one frame after it opens. Typing begun before that would be cut off.
    await waitFor(() => expect(privacyHeading()).toHaveFocus());

    await user.type(screen.getByLabelText('Block scenes'), 'Search');
    await user.click(await screen.findByRole('button', { name: 'Block scene Search Scene' }));

    await user.type(screen.getByLabelText('Block performers'), 'Search');
    await user.click(
      await screen.findByRole('button', { name: 'Block performer Search Performer' })
    );

    await user.type(screen.getByLabelText('Block tags'), 'Search');
    await user.click(await screen.findByRole('button', { name: 'Block tag Search Tag' }));

    expect(mockAddExcludedEntity).toHaveBeenNthCalledWith(1, 'scenes', {
      id: 'scene-2',
      name: 'Search Scene',
    });
    expect(mockAddExcludedEntity).toHaveBeenNthCalledWith(2, 'performers', {
      id: 'performer-2',
      name: 'Search Performer',
    });
    expect(mockAddExcludedEntity).toHaveBeenNthCalledWith(3, 'tags', {
      id: 'tag-2',
      name: 'Search Tag',
    });
  });

  it('shows the result of the last word typed when answers are slow and out of order', async () => {
    const user = userEvent.setup();
    const answers = new Map<string, () => void>();
    mockSearchVelvetCatalog.mockImplementation(
      (_libraryId: string, { query }: { query: string }) =>
        new Promise((resolve) => {
          const item = { id: query, title: `Found ${query}` };
          answers.set(query, () => resolve({ items: [item], total: 1, nextCursor: null }));
        })
    );
    renderSettings({ path: '/settings#privacy' });
    await waitFor(() => expect(privacyHeading()).toHaveFocus());

    await user.type(screen.getByLabelText('Block scenes'), 'Sear');
    await waitFor(() => expect([...answers.keys()]).toEqual(['Se', 'Sea', 'Sear']));
    expect(screen.getByText('Searching...')).toBeInTheDocument();
    await act(async () => answers.get('Sear')?.());
    await act(async () => answers.get('Se')?.());
    await act(async () => answers.get('Sea')?.());
    expect(screen.getByRole('button', { name: 'Block scene Found Sear' })).toBeInTheDocument();
    expect(screen.getAllByRole('button', { name: /^Block scene/ })).toHaveLength(1);
    expect(screen.queryByText('Searching...')).toBeNull();
  });

  it('hides the Arabic flag easter egg unless the setting is enabled', async () => {
    const { rerender } = renderSettings({ path: '/settings#language' });

    const arabic = await screen.findByRole('option', { name: APP_LOCALE_LABELS.ar });
    expect(arabic.textContent).not.toContain('🏳️‍🌈');

    mockEasterEggsEnabled = true;
    rerender(
      <TanStackRouterTestProvider initialEntries={['/settings#language']}>
        <Settings showModuleAvailability={false} />
      </TanStackRouterTestProvider>
    );

    expect((await screen.findByRole('option', { name: /🏳️‍🌈/ })).textContent).toBe(
      `${APP_LOCALE_LABELS.ar} 🏳️‍🌈`
    );
  });

  it('keeps easter eggs hidden until the version row is tapped repeatedly', async () => {
    mockVersionInfo = { version: '1.2.3' };
    renderSettings({ path: '/settings#about' });

    const versionButton = await screen.findByRole('button', { name: 'Version 1.2.3' });
    expect(screen.queryByRole('switch', { name: 'Toggle easter eggs' })).toBeNull();

    for (let i = 0; i < 5; i += 1) {
      fireEvent.click(versionButton);
    }

    fireEvent.click(within(section('About')).getByRole('switch', { name: 'Toggle easter eggs' }));

    expect(mockSetEasterEggsEnabled).toHaveBeenCalledWith(true);
  });

  it('shows Help, in page order, only while this sign-in may send a report', async () => {
    mockVersionInfo = { version: '1.2.3' };
    const { unmount } = renderSettings({ showModuleAvailability: true });
    await screen.findByRole('region', { name: 'Playback' });
    expect(screen.queryByRole('region', { name: 'Help' })).toBeNull();
    unmount();

    problemReports.enabled = true;
    renderSettings({ path: '/settings#help', showModuleAvailability: true });
    const help = await screen.findByRole('region', { name: 'Help' });
    expect(await within(help).findByText('Report a problem…')).toBeTruthy();
    expect(sectionLinks().slice(-2)).toEqual(['Help', 'About']);
    problemReports.enabled = false;
  });

  // Settings holds only the viewer's own preferences. Client policy and People
  // Identification are under Administration, so no account, an administrator's included, sees an
  // Administration section or its links here. About a second.
  it('shows no Administration section, even to administrators', async () => {
    for (const user of [mockUser, { authDisabled: true }]) {
      mockUser = user;
      const { unmount } = renderSettings();
      await screen.findByRole('region', { name: 'Playback' });
      expect(screen.queryByRole('region', { name: 'Administration' })).toBeNull();
      expect(screen.queryByRole('link', { name: 'Administration' })).toBeNull();
      expect(screen.queryByRole('link', { name: /Client policy/ })).toBeNull();
      expect(screen.queryByRole('link', { name: /People Identification/ })).toBeNull();
      unmount();
    }
  });

  it('keeps credits available independently of module availability', async () => {
    renderSettings({ path: '/settings#about', showModuleAvailability: false });
    const about = await screen.findByRole('region', { name: 'About' });
    expect(within(about).getByRole('link', { name: 'Open-source credits' })).toHaveAttribute(
      'href',
      '/licenses.txt'
    );
    expect(screen.queryByTestId('module-availability')).toBeNull();
  });

  it('lists the sections as deep links and moves focus to the chosen one', async () => {
    const scrollIntoView = vi.fn();
    Element.prototype.scrollIntoView = scrollIntoView;
    mockVersionInfo = { version: '1.2.3' };
    renderSettings();

    const nav = await screen.findByRole('navigation', { name: 'Settings sections' });
    const links = within(nav).getAllByRole('link');
    expect(screen.getAllByRole('heading', { level: 2 })).toHaveLength(1);
    expect(links.map((link) => link.getAttribute('href'))).toEqual([
      '/settings#playback',
      '/settings#browsing',
      '/settings#accessibility',
      '/settings#privacy',
      '/settings#language',
      '/settings#devices',
      '/settings#about',
    ]);
    expect(within(nav).getByRole('link', { name: 'Playback' })).toHaveAttribute(
      'aria-current',
      'location'
    );

    fireEvent.click(within(nav).getByRole('link', { name: 'Privacy' }));
    await screen.findByRole('region', { name: 'Privacy' });

    expect(within(nav).getByRole('link', { name: 'Privacy' })).toHaveAttribute(
      'aria-current',
      'location'
    );
    expect(within(nav).getByRole('link', { name: 'Playback' })).not.toHaveAttribute('aria-current');
    await waitFor(() =>
      expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Privacy' }))
    );
    expect(scrollIntoView).toHaveBeenCalled();
  });

  it('opens at the section named in the link, such as /settings#privacy', async () => {
    const scrollIntoView = vi.fn();
    Element.prototype.scrollIntoView = scrollIntoView;
    vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) => {
      callback(0);
      return 1;
    });
    renderSettings({ path: '/settings#privacy' });

    const heading = await screen.findByRole('heading', { level: 2, name: 'Privacy' });
    await act(async () => {});

    expect(document.activeElement).toBe(heading);
    expect(scrollIntoView.mock.contexts[0]).toBe(document.getElementById('settings-panel'));
    expect(
      within(screen.getByRole('navigation', { name: 'Settings sections' })).getByRole('link', {
        name: 'Privacy',
      })
    ).toHaveAttribute('aria-current', 'location');
  });

  it('focuses the section a hash change names while the page is open', async () => {
    const scrollIntoView = vi.fn();
    Element.prototype.scrollIntoView = scrollIntoView;
    syncFrames();
    renderWithHistory(['/settings']);
    await screen.findByRole('heading', { level: 2, name: 'Playback' });
    expect(scrollIntoView).not.toHaveBeenCalled();

    await navigateTo('/settings', 'privacy');

    await waitFor(() => expect(document.activeElement).toBe(privacyHeading()));
    expect(scrollIntoView.mock.contexts.at(-1)).toBe(document.getElementById('settings-panel'));
    expect(
      within(screen.getByRole('navigation', { name: 'Settings sections' })).getByRole('link', {
        name: 'Privacy',
      })
    ).toHaveAttribute('aria-current', 'location');
  });

  it('keeps the restored position when Back returns to a section link', async () => {
    const scrollIntoView = vi.fn();
    Element.prototype.scrollIntoView = scrollIntoView;
    syncFrames();
    renderWithHistory(['/settings#privacy', '/']);
    await screen.findByText('Home page');

    await act(async () => {
      testRouter?.history.back();
    });
    await screen.findByRole('heading', { level: 2, name: 'Privacy' });
    await act(async () => {});

    expect(scrollIntoView).not.toHaveBeenCalled();
    expect(document.activeElement).not.toBe(privacyHeading());

    // A new link to the same section still opens it.
    await navigateTo('/');
    await navigateTo('/settings', 'privacy');
    await waitFor(() => expect(document.activeElement).toBe(privacyHeading()));
    expect(scrollIntoView).toHaveBeenCalled();
  });

  it('marks the first section when the link names one this account cannot see', async () => {
    const scrollIntoView = vi.fn();
    Element.prototype.scrollIntoView = scrollIntoView;
    syncFrames();
    // Help shows only while problem reports may be sent, which they may not here.
    renderSettings({ path: '/settings#help' });

    const nav = await screen.findByRole('navigation', { name: 'Settings sections' });
    await act(async () => {});
    expect(screen.queryByRole('region', { name: 'Help' })).toBeNull();
    expect(within(nav).getByRole('link', { name: 'Playback' })).toHaveAttribute(
      'aria-current',
      'location'
    );
    expect(
      within(nav)
        .getAllByRole('link')
        .filter((link) => link.hasAttribute('aria-current'))
    ).toHaveLength(1);
    expect(scrollIntoView).not.toHaveBeenCalled();
  });
});
