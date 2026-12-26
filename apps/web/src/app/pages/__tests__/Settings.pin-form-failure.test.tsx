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

// The form's file is gone, as after an update or offline.
const formFile = vi.hoisted(() => ({ requests: 0 }));
vi.mock('../../../components/PersonalizationPinPrompt', () => {
  formFile.requests += 1;
  throw new TypeError('Failed to fetch dynamically imported module');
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

it('shows why the switch failed without loading the PIN form', async () => {
  answerStatus(() => {
    throw new TypeError('Failed to fetch');
  });
  await pressSwitch();
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Couldn’t reach the server. Check your connection and try again.'
  );
  expect(screen.getByRole('switch', { name: 'Personalization' })).not.toBeChecked();
  expect(formFile.requests).toBe(0);
});

it('keeps Settings open and personalization off when the PIN form cannot load', async () => {
  answerStatus(pinRequired);
  await pressSwitch();
  expect(await screen.findByRole('alert')).toHaveTextContent('The PIN form could not be loaded.');
  expect(screen.getByRole('switch', { name: 'Personalization' })).not.toBeChecked();
  expect(screen.queryByLabelText('Personalization PIN')).toBeNull();
  expect(mockSetRecommendationMode).not.toHaveBeenCalled();

  // Pressing the switch again still reports a server that is gone by now.
  answerStatus(() => {
    throw new TypeError('Failed to fetch');
  });
  await pressSwitch();
  expect(await screen.findByText(/Couldn’t reach the server/)).toBeInTheDocument();
  expect(mockSetRecommendationMode).not.toHaveBeenCalled();
});

it('reloads the page only when asked to', async () => {
  const reload = vi.fn();
  vi.stubGlobal('location', { ...window.location, href: window.location.href, reload });
  answerStatus(pinRequired);
  await pressSwitch();
  const button = await screen.findByRole('button', { name: 'Reload page' });
  expect(reload).not.toHaveBeenCalled();
  fireEvent.click(button);
  await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
});
