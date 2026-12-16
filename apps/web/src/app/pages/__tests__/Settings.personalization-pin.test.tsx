import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import { describePersonalizationPinFlow } from '../../../test/personalizationPinFlow';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import Settings from '../Settings';

const mockSetRecommendationMode = vi.fn();
let mockRecommendationMode = 'account';

vi.mock('../../context/SettingsProvider', () => ({
  useSettings: () => ({
    thumbnailSize: 'medium',
    setThumbnailSize: vi.fn(),
    videoPreviewEnabled: true,
    setVideoPreviewEnabled: vi.fn(),
    easterEggsEnabled: false,
    setEasterEggsEnabled: vi.fn(),
    blurImagesEnabled: false,
    setBlurImagesEnabled: vi.fn(),
    contentCategory: 'all',
    setContentCategory: vi.fn(),
    vrFilter: 'all',
    setVRFilter: vi.fn(),
    watchedSceneVisibility: 'show',
    setWatchedSceneVisibility: vi.fn(),
    videoPlayerType: 'vidstack',
    setVideoPlayerType: vi.fn(),
    recommendationMode: mockRecommendationMode,
    setRecommendationMode: mockSetRecommendationMode,
    excludedEntities: { scenes: [], studios: [], performers: [], tags: [] },
    addExcludedEntity: vi.fn(),
    removeExcludedEntity: vi.fn(),
  }),
}));

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ isAuthenticated: true }),
}));

vi.mock('../../../hooks/useVersion', () => ({
  useVersion: () => ({ versionInfo: null }),
}));

vi.mock('../../../components/DeviceTokenManager', () => ({
  default: () => <div data-testid="device-token-manager" />,
}));
vi.mock('../../../components/DevicePairingPanel', () => ({
  default: () => <div data-testid="device-pairing-panel" />,
}));

vi.mock('../../../platform/velvet/catalogViewModels', () => ({
  getDefaultVelvetLibraryId: vi.fn().mockResolvedValue('library-1'),
}));

vi.mock('../../../platform/velvet/catalogDiscoverySdk', () => ({
  searchVelvetCatalog: vi.fn().mockResolvedValue({ items: [] }),
}));

const renderSettings = () =>
  render(
    <TanStackRouterTestProvider initialEntries={['/settings#browsing']}>
      <Settings showModuleAvailability={false} />
    </TanStackRouterTestProvider>
  );

describe('Settings personalization', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockRecommendationMode = 'account';
  });

  it('turns personalization off at once, without asking Core for the PIN status', async () => {
    const fetchSpy = vi.fn(async () => new Response(null, { status: 404 }));
    vi.stubGlobal('fetch', fetchSpy);
    renderSettings();
    fireEvent.click(await screen.findByRole('switch', { name: 'Personalization' }));

    expect(mockSetRecommendationMode).toHaveBeenCalledWith('off');
    expect(
      fetchSpy.mock.calls.some(([input]) =>
        String(input instanceof Request ? input.url : input).includes('personalization-pin')
      )
    ).toBe(false);
  });

  describePersonalizationPinFlow('the Settings page', () => {
    mockRecommendationMode = 'off';
    return {
      showSwitch: async () => {
        renderSettings();
        await screen.findByRole('switch', { name: 'Personalization' });
      },
      switchName: 'Personalization',
      setRecommendationMode: mockSetRecommendationMode,
      enabledMode: 'account',
    };
  });
});
