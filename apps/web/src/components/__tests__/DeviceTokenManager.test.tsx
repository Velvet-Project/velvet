import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('../../platform/velvet/deviceCredentialsSdk', () => ({
  listDeviceCredentials: vi.fn(),
  createDeviceCredential: vi.fn(),
  revokeDeviceCredential: vi.fn(),
}));

import DeviceTokenManager from '../DeviceTokenManager';
import { queryKeys } from '../../platform/query/keys';
import {
  createDeviceCredential,
  listDeviceCredentials,
  revokeDeviceCredential,
  type DeviceCredential,
} from '../../platform/velvet/deviceCredentialsSdk';
import { VelvetSdkError } from '../../platform/velvet/sdkTransport';

const inDays = (days: number) => new Date(Date.now() + days * 86_400_000).toISOString();

const livingRoom: DeviceCredential = {
  id: '7f1b2c3d-0000-4000-8000-000000000001',
  deviceName: 'Living room TV',
  purpose: 'general',
  createdAt: '2026-11-01T10:00:00Z',
  lastUsedAt: null,
  expiresAt: inDays(170),
};

const renderManager = (credentials: DeviceCredential[] | undefined) => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  if (credentials) queryClient.setQueryData(queryKeys.deviceTokens(), credentials);
  render(
    <QueryClientProvider client={queryClient}>
      <DeviceTokenManager />
    </QueryClientProvider>
  );
  return queryClient;
};

describe('DeviceTokenManager', () => {
  beforeEach(() => {
    vi.mocked(listDeviceCredentials).mockReset();
    vi.mocked(createDeviceCredential).mockReset();
    vi.mocked(revokeDeviceCredential).mockReset();
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('renders a fresh cached device list without asking Velvet Server again', () => {
    renderManager([livingRoom]);

    expect(screen.getByText('Living room TV')).toBeInTheDocument();
    expect(listDeviceCredentials).not.toHaveBeenCalled();
  });

  it('loads the account’s credentials through the generated SDK', async () => {
    vi.mocked(listDeviceCredentials).mockResolvedValue([
      { ...livingRoom, purpose: 'deovr', lastUsedAt: '2026-11-10T08:00:00Z' },
    ]);

    renderManager(undefined);

    expect(await screen.findByText('Living room TV')).toBeInTheDocument();
    expect(screen.getByText('VR')).toBeInTheDocument();
    expect(screen.getByText(/Last used/)).toBeInTheDocument();
  });

  it('marks credentials close to expiry and never shows a code for a listed device', () => {
    renderManager([{ ...livingRoom, deviceName: 'Projector', expiresAt: inDays(3) }]);

    expect(screen.getByText('Projector')).toBeInTheDocument();
    expect(screen.getByText('3d left')).toBeInTheDocument();
    expect(screen.queryByText('Code')).not.toBeInTheDocument();
  });

  it('labels a paired player that named neither its device nor its app', () => {
    renderManager([
      { ...livingRoom, deviceName: '', paired: true, clientName: '', clientVersion: '' },
    ]);
    // The device type select also offers "Media player"; the listed name is a span.
    expect(screen.getAllByText('Media player').some((element) => element.tagName === 'SPAN')).toBe(
      true
    );
  });

  it('keeps the Add device button named when its text is visually hidden on small screens', () => {
    renderManager([]);

    const button = screen.getByRole('button', { name: 'Add device' });
    // `hidden` (display:none) removes the text from the accessibility tree below `sm`,
    // leaving an icon-only button with no name; `sr-only` keeps it announced.
    const label = screen.getByText('Add device');
    expect(button).toContainElement(label);
    expect(label).not.toHaveClass('hidden');
    expect(label).toHaveClass('sr-only');
  });

  it('shows the username and code once and refreshes the shared device list', async () => {
    const user = userEvent.setup();
    const bedroom = { ...livingRoom, id: 'bedroom', deviceName: 'Bedroom TV' };
    vi.mocked(createDeviceCredential).mockResolvedValue({
      credential: bedroom,
      username: 'velvet-k7m2qp',
      code: 'abcd-efgh-jkmn',
    });
    vi.mocked(listDeviceCredentials).mockResolvedValue([bedroom]);
    const queryClient = renderManager([]);

    await user.type(screen.getByLabelText('Device name'), 'Bedroom TV');
    await user.click(screen.getByRole('button', { name: 'Add device' }));

    expect(await screen.findByText('abcd-efgh-jkmn')).toBeInTheDocument();
    expect(screen.getByText('velvet-k7m2qp')).toBeInTheDocument();
    expect(createDeviceCredential).toHaveBeenCalledWith({
      deviceName: 'Bedroom TV',
      purpose: 'general',
    });
    await waitFor(() =>
      expect(queryClient.getQueryData(queryKeys.deviceTokens())).toEqual([bedroom])
    );

    await user.click(screen.getByRole('button', { name: 'Done' }));
    expect(screen.queryByText('abcd-efgh-jkmn')).not.toBeInTheDocument();
    expect(screen.getByText('Bedroom TV')).toBeInTheDocument();
  });

  it('pairs VR players and copies the HereSphere address separately from the code', async () => {
    const user = userEvent.setup();
    vi.mocked(createDeviceCredential).mockResolvedValue({
      credential: { ...livingRoom, purpose: 'deovr' },
      username: 'velvet-k7m2qp',
      code: 'abcd-efgh-jkmn',
    });
    vi.mocked(listDeviceCredentials).mockResolvedValue([]);
    renderManager([]);

    await user.type(screen.getByLabelText('Device name'), 'Quest');
    await user.selectOptions(screen.getByLabelText('Device type'), 'deovr');
    expect(screen.getByText(/Include the headset model/)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Add device' }));

    await waitFor(() =>
      expect(createDeviceCredential).toHaveBeenCalledWith({ deviceName: 'Quest', purpose: 'deovr' })
    );
    const address = `${window.location.origin}/heresphere`;
    expect(await screen.findByText(address)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Copy address' }));
    expect(await navigator.clipboard.readText()).toBe(address);
  });

  it.each([
    ['device_credential_limit', 'Device limit reached. Remove an unused device first.'],
    ['device_credential_rate_limited', 'Too many devices were added just now. Try again later.'],
    ['device_credentials_unavailable', 'Device sign-in is not set up on this server.'],
    ['internal_error', 'Couldn’t add the device — try again'],
  ])('explains a %s refusal and keeps the cached list', async (code, message) => {
    const user = userEvent.setup();
    vi.mocked(createDeviceCredential).mockRejectedValue(new VelvetSdkError('refused', code));
    vi.spyOn(console, 'error').mockImplementation(() => {});
    const queryClient = renderManager([]);

    await user.type(screen.getByLabelText('Device name'), 'Bedroom TV');
    await user.click(screen.getByRole('button', { name: 'Add device' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(message);
    expect(queryClient.getQueryData(queryKeys.deviceTokens())).toEqual([]);
  });

  it('refreshes the shared device list after a device is revoked', async () => {
    const user = userEvent.setup();
    vi.mocked(revokeDeviceCredential).mockResolvedValue(undefined as never);
    vi.mocked(listDeviceCredentials).mockResolvedValue([]);
    renderManager([livingRoom]);

    await user.click(screen.getByRole('button', { name: 'Remove device' }));
    await user.click(screen.getByRole('button', { name: 'Remove' }));

    await waitFor(() => expect(screen.queryByText('Living room TV')).not.toBeInTheDocument());
    expect(revokeDeviceCredential).toHaveBeenCalledWith(livingRoom.id);
  });

  it('preserves the visible device and shows an error when revocation fails', async () => {
    const user = userEvent.setup();
    vi.mocked(revokeDeviceCredential).mockRejectedValue(new Error('offline'));
    vi.spyOn(console, 'error').mockImplementation(() => {});
    renderManager([livingRoom]);

    await user.click(screen.getByRole('button', { name: 'Remove device' }));
    await user.click(screen.getByRole('button', { name: 'Remove' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Couldn’t revoke this device — try again'
    );
    expect(screen.getByText('Living room TV')).toBeInTheDocument();
  });
});
