import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { TanStackRouterTestProvider } from '../../test/TanStackRouterTestProvider';
import { describePersonalizationPinFlow } from '../../test/personalizationPinFlow';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import QuickSettingsDropdown from '../QuickSettingsDropdown';

const mockSetRecommendationMode = vi.fn();
const mockSetSurfaceMode = vi.fn();
let mockRecommendationMode = 'account';
let mockSurfaceMode = 'desktop';
let mockUser: Record<string, unknown> | null = null;

vi.mock('../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    isAuthenticated: true,
    user: mockUser,
  }),
}));

vi.mock('../../app/context/SettingsProvider', () => ({
  useSettings: () => ({
    vrFilter: 'all',
    setVRFilter: vi.fn(),
    thumbnailSize: 'medium',
    setThumbnailSize: vi.fn(),
    blurImagesEnabled: false,
    setBlurImagesEnabled: vi.fn(),
    recommendationMode: mockRecommendationMode,
    setRecommendationMode: mockSetRecommendationMode,
  }),
}));

vi.mock('../../app/context/SurfaceProvider', () => ({
  useSurface: () => ({
    surfaceMode: mockSurfaceMode,
    setSurfaceMode: mockSetSurfaceMode,
  }),
}));

const renderDropdown = () =>
  render(
    <TanStackRouterTestProvider initialEntries={['/settings']}>
      <QuickSettingsDropdown />
    </TanStackRouterTestProvider>
  );

describe('QuickSettingsDropdown', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockRecommendationMode = 'account';
    mockSurfaceMode = 'desktop';
    mockUser = null;
  });

  it('does not render thumbnail size controls in the quick settings menu', async () => {
    renderDropdown();

    fireEvent.click(await screen.findByRole('button', { name: 'Quick Settings' }));

    await screen.findByRole('dialog', { name: 'Quick Settings' });
    expect(screen.queryByText('Thumbnail Size')).toBeNull();
  });

  it('exposes dialog semantics and labeled switch controls', async () => {
    renderDropdown();

    const trigger = await screen.findByRole('button', { name: 'Quick Settings' });
    trigger.focus();
    fireEvent.click(trigger);

    expect(trigger.getAttribute('aria-controls')).toBe('quick-settings-dialog');
    expect(await screen.findByRole('dialog', { name: 'Quick Settings' })).toBeTruthy();
    expect(screen.getByRole('switch', { name: 'Blur images' })).toBeTruthy();
    expect(screen.getByRole('switch', { name: 'Personalization' })).toBeTruthy();
    const blur = screen.getByRole('switch', { name: 'Blur images' });
    await waitFor(() => expect(document.activeElement).toBe(blur));
    fireEvent.keyDown(blur, { key: 'Escape' });
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(document.activeElement).toBe(trigger);
  });

  it('turns personalization off at once, without asking Core', async () => {
    const fetchSpy = vi.fn();
    vi.stubGlobal('fetch', fetchSpy);
    renderDropdown();
    fireEvent.click(await screen.findByRole('button', { name: 'Quick Settings' }));
    fireEvent.click(await screen.findByRole('switch', { name: 'Personalization' }));

    expect(mockSetRecommendationMode).toHaveBeenCalledWith('off');
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  describePersonalizationPinFlow('the quick settings menu', () => {
    mockRecommendationMode = 'off';
    return {
      showSwitch: async () => {
        renderDropdown();
        fireEvent.click(await screen.findByRole('button', { name: 'Quick Settings' }));
        await screen.findByRole('switch', { name: 'Personalization' });
      },
      switchName: 'Personalization',
      setRecommendationMode: mockSetRecommendationMode,
      enabledMode: 'account',
    };
  });

  it('omits moved viewer controls from quick settings while retaining settings controls', async () => {
    renderDropdown();

    fireEvent.click(await screen.findByRole('button', { name: 'Quick Settings' }));

    expect(screen.queryByText('Alternative viewers')).toBeNull();
    expect(screen.queryByRole('button', { name: /SFW Mode/i })).toBeNull();
    expect(screen.queryByRole('button', { name: /WebXR/i })).toBeNull();
    expect(screen.queryByText('VR Content')).toBeNull();
    expect(screen.queryByRole('button', { name: 'VR Only' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'No VR' })).toBeNull();
    expect(screen.getByRole('switch', { name: 'Blur images' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'All Settings' })).toBeTruthy();
    expect(mockSetSurfaceMode).not.toHaveBeenCalled();
  });

  it('shows administration only when the session has administrator access', async () => {
    mockUser = { id: 'local-owner', authDisabled: true };

    renderDropdown();

    fireEvent.click(await screen.findByRole('button', { name: 'Quick Settings' }));

    expect(screen.getByRole('button', { name: 'Administration' })).toBeTruthy();
  });
});
