import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, expect, it, vi } from 'vitest';

import { observeOfflineAccount } from '../../../modules/user-data/accountSync';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import Settings from '../Settings';

const mockSetRecommendationMode = vi.fn();
const mockRecommendationMode = 'off';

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

const file = vi.hoisted(() => Promise.withResolvers<void>());
vi.mock('../../../components/PersonalizationPinPrompt', async (original) => {
  await file.promise;
  return original<object>();
});

const answerStatus = (answer: () => Response) =>
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: Request | string) =>
      String(input instanceof Request ? input.url : input).includes('personalization-pin')
        ? answer()
        : new Response(null, { status: 404 })
    )
  );
const pinRequired = () =>
  new Response(JSON.stringify({ required: true }), {
    headers: { 'Content-Type': 'application/json' },
  });
const pressSwitch = async () =>
  fireEvent.click(await screen.findByRole('switch', { name: 'Personalization' }));

beforeEach(() => {
  localStorage.clear();
  observeOfflineAccount(null);
  mockSetRecommendationMode.mockClear();
  render(
    <TanStackRouterTestProvider initialEntries={['/settings#browsing']}>
      <Settings showModuleAvailability={false} />
    </TanStackRouterTestProvider>
  );
});

it('says that the PIN form is loading, then moves the focus into it', async () => {
  answerStatus(pinRequired);
  await pressSwitch();
  expect(await screen.findByText('Loading…')).toHaveAttribute('role', 'status');
  file.resolve();
  const field = await screen.findByLabelText('Personalization PIN');
  await waitFor(() => expect(field).toHaveFocus());
  expect(screen.queryByText('Loading…')).toBeNull();
});
