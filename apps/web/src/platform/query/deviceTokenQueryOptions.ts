import { queryOptions } from '@tanstack/react-query';

import { queryKeys } from './keys';
import {
  createDeviceCredential,
  listAllDeviceCredentials,
  listDeviceCredentials,
  revokeDeviceCredential,
  type AdminDeviceCredential,
  type DeviceCredential,
  type DevicePairingCode,
  type IssuedDeviceCredential,
  type QuickConnectApproval,
} from '../velvet/deviceCredentialsSdk';
import { VelvetSdkError } from '../velvet/sdkTransport';

/**
 * Media player credentials, kept by Velvet Server. `general` serves Jellyfin/Emby
 * players, DeoVR and HereSphere. `deovr` covers both VR players. Times are ISO 8601 strings.
 */
export type DeviceCredentialPurpose = DeviceCredential['purpose'];
export type {
  AdminDeviceCredential,
  DeviceCredential,
  DevicePairingCode,
  IssuedDeviceCredential,
  QuickConnectApproval,
};

export type DeviceCredentialFailure =
  'limit' | 'rateLimited' | 'unavailable' | 'pairingLimit' | 'codeNotFound' | 'other';

/** Why a credential request failed, for a translated message in the view. */
export const deviceCredentialFailure = (error: unknown): DeviceCredentialFailure => {
  if (!(error instanceof VelvetSdkError)) return 'other';
  switch (error.code) {
    case 'device_credential_limit':
      return 'limit';
    case 'device_credential_rate_limited':
    case 'quick_connect_rate_limited':
      return 'rateLimited';
    case 'device_pairing_limit':
      return 'pairingLimit';
    case 'quick_connect_code_not_found':
      return 'codeNotFound';
    case 'device_credentials_unavailable':
      return 'unavailable';
    default:
      return 'other';
  }
};

export const createDeviceToken = (
  deviceName: string,
  purpose: DeviceCredentialPurpose = 'general'
): Promise<IssuedDeviceCredential> => createDeviceCredential({ deviceName, purpose });

export const revokeDeviceToken = async (credentialId: string): Promise<void> => {
  await revokeDeviceCredential(credentialId);
};

export const deviceTokensQueryOptions = () =>
  queryOptions({
    queryKey: queryKeys.deviceTokens(),
    queryFn: ({ signal }) => listDeviceCredentials(signal),
    staleTime: 30_000,
  });

export const adminDeviceCredentialsQueryOptions = () =>
  queryOptions({
    queryKey: queryKeys.adminDeviceCredentials(),
    queryFn: ({ signal }) => listAllDeviceCredentials(signal),
    staleTime: 30_000,
  });
