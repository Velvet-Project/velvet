import React, { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  DevicePhoneMobileIcon,
  TvIcon,
  ComputerDesktopIcon,
  TrashIcon,
  ClipboardDocumentIcon,
  CheckIcon,
  PlusIcon,
  ExclamationTriangleIcon,
  XMarkIcon,
} from '@heroicons/react/24/outline';
import { formatShortDate } from '../utils/formatting';
import {
  createDeviceToken,
  deviceCredentialFailure,
  deviceTokensQueryOptions,
  revokeDeviceToken,
  type DeviceCredentialPurpose,
  type IssuedDeviceCredential,
} from '../platform/query/deviceTokenQueryOptions';
import { queryKeys } from '../platform/query/keys';

import { t } from '@lingui/core/macro';

interface DeviceTokenManagerProps {
  onClose?: () => void;
}

function HereSphereConnection() {
  const url = `${window.location.origin}/heresphere`;
  const [copied, setCopied] = useState(false);
  return (
    <div className="space-y-1 text-sm text-pearl-300">
      <p>{t`Open this address in HereSphere. Enter the device username and use the code as the password.`}</p>
      <div className="flex items-center gap-2">
        <code className="min-w-0 select-all break-all text-pearl-100">{url}</code>
        {navigator.clipboard?.writeText && (
          <button
            type="button"
            className="inline-flex min-h-11 shrink-0 items-center gap-1 px-2 text-crimson-300"
            onClick={async () => {
              try {
                await navigator.clipboard.writeText(url);
                setCopied(true);
                setTimeout(() => setCopied(false), 2000);
              } catch {
                setCopied(false);
              }
            }}
          >
            <ClipboardDocumentIcon aria-hidden="true" className="h-4 w-4" />
            {copied ? t`Copied` : t`Copy address`}
          </button>
        )}
      </div>
    </div>
  );
}

const DeviceTokenManager: React.FC<DeviceTokenManagerProps> = ({ onClose }) => {
  const queryClient = useQueryClient();
  const {
    data: tokens = [],
    error: tokensError,
    isLoading: loading,
  } = useQuery(deviceTokensQueryOptions());
  const [actionError, setActionError] = useState<string | null>(null);

  // New token generation state
  const [newDeviceName, setNewDeviceName] = useState('');
  const [newPurpose, setNewPurpose] = useState<DeviceCredentialPurpose>('general');
  const [generatedToken, setGeneratedToken] = useState<IssuedDeviceCredential | null>(null);
  const [copied, setCopied] = useState(false);

  // Revoke confirmation state
  const [revokeConfirm, setRevokeConfirm] = useState<string | null>(null);

  const createTokenMutation = useMutation({
    mutationFn: ({
      deviceName,
      purpose,
    }: {
      deviceName: string;
      purpose: DeviceCredentialPurpose;
    }) => createDeviceToken(deviceName, purpose),
    onMutate: () => setActionError(null),
    onSuccess: async (newToken) => {
      setGeneratedToken(newToken);
      setNewDeviceName('');
      await queryClient.invalidateQueries({ queryKey: queryKeys.deviceTokens() });
    },
    onError: (error) => {
      const failure = deviceCredentialFailure(error);
      setActionError(
        failure === 'limit'
          ? t`Device limit reached. Remove an unused device first.`
          : failure === 'rateLimited'
            ? t`Too many devices were added just now. Try again later.`
            : failure === 'unavailable'
              ? t`Device sign-in is not set up on this server.`
              : t`Couldn’t add the device — try again`
      );
      console.error('Error creating device credential:', error);
    },
  });

  const revokeTokenMutation = useMutation({
    mutationFn: revokeDeviceToken,
    onMutate: () => setActionError(null),
    onSuccess: async () => {
      setRevokeConfirm(null);
      await queryClient.invalidateQueries({ queryKey: queryKeys.deviceTokens() });
    },
    onError: (error) => {
      setActionError('Couldn\u2019t revoke this device — try again');
      console.error('Error revoking token:', error);
    },
  });

  const generateToken = () => {
    const deviceName = newDeviceName.trim();
    if (deviceName) createTokenMutation.mutate({ deviceName, purpose: newPurpose });
  };

  const revokeToken = (tokenId: string) => revokeTokenMutation.mutate(tokenId);

  const error =
    actionError ||
    (tokensError ? 'Couldn\u2019t load your connected devices — try refreshing' : null);
  const isGenerating = createTokenMutation.isPending;

  const copyCredentials = async () => {
    if (!generatedToken) return;

    try {
      const text = `Username: ${generatedToken.username}\nCode: ${generatedToken.code}`;
      await navigator.clipboard.writeText(text);
      setCopied(true);
      setTimeout(() => setCopied(false), 2000);
    } catch (err) {
      console.error('Failed to copy:', err);
    }
  };

  const formatDate = (timestamp: string) => {
    return formatShortDate(Date.parse(timestamp), undefined, {
      month: 'short',
      day: 'numeric',
    });
  };

  const getDaysUntilExpiry = (expiresAt: string) => {
    const expires = Date.parse(expiresAt);
    return Number.isFinite(expires) ? Math.ceil((expires - Date.now()) / 86_400_000) : null;
  };

  const getDeviceIcon = (deviceName: string) => {
    const name = deviceName.toLowerCase();
    if (
      name.includes('tv') ||
      name.includes('living') ||
      name.includes('bedroom') ||
      name.includes('vr') ||
      name.includes('quest') ||
      name.includes('deovr')
    ) {
      return <TvIcon className="h-5 w-5" />;
    }
    if (
      name.includes('phone') ||
      name.includes('mobile') ||
      name.includes('iphone') ||
      name.includes('android')
    ) {
      return <DevicePhoneMobileIcon className="h-5 w-5" />;
    }
    return <ComputerDesktopIcon className="h-5 w-5" />;
  };

  const serverUrl = `${window.location.origin}/jellyfin`;

  return (
    <div className="bg-noir-850 rounded-lg border border-noir-700 w-full overflow-hidden">
      {/* Header — only show when used as standalone/modal */}
      {onClose && (
        <div className="flex items-center justify-between px-5 py-4 border-b border-noir-700">
          <h3 className="text-base font-semibold text-pearl-50 font-display tracking-tight">
            {t`Connected Devices`}
          </h3>
          <button
            onClick={onClose}
            className="p-1 -me-1 text-pearl-500 hover:text-pearl-200 rounded transition-colors duration-150"
            aria-label={t`Close connected devices`}
          >
            <XMarkIcon className="h-5 w-5" />
          </button>
        </div>
      )}

      <div className="p-4 space-y-4">
        {error && (
          <div
            role="alert"
            className="bg-crimson-950/50 border border-crimson-800/50 rounded-md px-3 py-2 text-sm text-crimson-300"
          >
            {error}
          </div>
        )}

        {/* Generated Token Display */}
        {generatedToken && (
          <div
            role="status"
            aria-live="polite"
            className="bg-amber-950/30 border border-amber-800/40 rounded-lg p-4 space-y-4"
          >
            <div className="flex items-start gap-3">
              <div className="p-1.5 bg-amber-900/50 rounded-md">
                <ExclamationTriangleIcon className="h-4 w-4 text-amber-400" />
              </div>
              <div>
                <p className="text-sm font-medium text-amber-200">
                  {t`Save these sign-in details`}
                </p>
                <p className="text-xs text-amber-400/70 mt-0.5">
                  {t`You won’t be able to view this code again.`}
                </p>
              </div>
            </div>

            <div className="bg-noir-900/80 rounded-md p-4 space-y-3">
              <div className="flex items-center justify-between">
                <span className="text-xs text-pearl-500 uppercase tracking-wide">
                  {t`Username`}
                </span>
                <code className="text-sm text-pearl-200 font-mono">{generatedToken.username}</code>
              </div>
              <div className="h-px bg-noir-700" />
              <div className="flex items-center justify-between">
                <span className="text-xs text-pearl-500 uppercase tracking-wide">{t`Code`}</span>
                <code className="text-xl text-emerald-400 font-mono font-semibold tracking-widest">
                  {generatedToken.code}
                </code>
              </div>
            </div>

            {generatedToken.credential.purpose === 'deovr' && <HereSphereConnection />}

            <div className="flex gap-2">
              <button
                onClick={copyCredentials}
                className="flex-1 py-2 bg-noir-700 hover:bg-noir-600 rounded-md transition-colors duration-150 inline-flex items-center justify-center gap-2"
              >
                {copied ? (
                  <>
                    <CheckIcon className="h-4 w-4 text-emerald-400" />
                    <span className="text-sm text-emerald-400">{t`Copied`}</span>
                  </>
                ) : (
                  <>
                    <ClipboardDocumentIcon className="h-4 w-4 text-pearl-400" />
                    <span className="text-sm text-pearl-300">{t`Copy`}</span>
                  </>
                )}
              </button>
              <button
                onClick={() => setGeneratedToken(null)}
                className="py-2 px-4 bg-noir-700 hover:bg-noir-600 rounded-md text-sm text-pearl-400 transition-colors duration-150"
              >
                {t`Done`}
              </button>
            </div>
          </div>
        )}

        {/* Generate Form */}
        {!generatedToken && (
          <div className="flex flex-wrap gap-2">
            <input
              type="text"
              value={newDeviceName}
              onChange={(e) => setNewDeviceName(e.target.value)}
              placeholder={t`Device name`}
              aria-label={t`Device name`}
              className="flex-1 min-w-0 bg-noir-900 border border-noir-700 rounded-md px-3 py-2 text-sm text-pearl-100 placeholder-pearl-500 focus:outline-none focus:border-pearl-600 transition-colors duration-150"
              onKeyDown={(e) => e.key === 'Enter' && generateToken()}
            />

            <select
              value={newPurpose}
              onChange={(e) => setNewPurpose(e.target.value as DeviceCredentialPurpose)}
              aria-label={t`Device type`}
              className="bg-noir-900 border border-noir-700 rounded-md px-2 py-2 text-sm text-pearl-200 focus:outline-none focus:border-pearl-600 transition-colors duration-150"
            >
              <option value="general">{t`Media player`}</option>
              <option value="deovr">{t`VR players only (30 days)`}</option>
            </select>

            <button
              onClick={generateToken}
              disabled={!newDeviceName.trim() || isGenerating}
              className="flex-shrink-0 px-3 py-2 bg-pearl-100 hover:bg-white disabled:bg-noir-700 disabled:text-pearl-600 text-noir-900 text-sm font-medium rounded-md inline-flex items-center gap-1.5 transition-colors duration-150"
            >
              <PlusIcon className="h-4 w-4" aria-hidden="true" />
              <span className="sr-only sm:not-sr-only">
                {isGenerating ? t`Adding device...` : t`Add device`}
              </span>
            </button>
          </div>
        )}

        {!generatedToken && newPurpose === 'deovr' && (
          <p className="text-sm text-pearl-300">
            {t`Include the headset model in the device name, such as Quest 3, so HereSphere gets compatible video quality options.`}
          </p>
        )}

        {/* Token List */}
        {!generatedToken && (
          <div className="space-y-2">
            {loading ? (
              <div className="py-8 text-center text-pearl-500 text-sm">
                {t`Loading your devices...`}
              </div>
            ) : tokens.length === 0 ? (
              <div className="py-8 text-center">
                <p className="text-pearl-500 text-sm">{t`No devices connected yet`}</p>
                <p className="text-pearl-500 text-xs mt-1">
                  {t`Add a device to sign in from another screen.`}
                </p>
              </div>
            ) : (
              tokens.map((token) => {
                const daysLeft = getDaysUntilExpiry(token.expiresAt);
                const isExpiringSoon = daysLeft !== null && daysLeft <= 14;
                // A paired player that named neither its device nor its app has no name.
                const deviceName = token.deviceName || t`Media player`;

                return (
                  <div
                    key={token.id}
                    className="group bg-noir-800/50 hover:bg-noir-800 border border-noir-700/50 rounded-lg p-3 transition-colors duration-150"
                  >
                    <div className="flex items-start gap-3">
                      {/* Device Icon */}
                      <div className="p-2 bg-noir-700/50 rounded-md text-pearl-400">
                        {getDeviceIcon(deviceName)}
                      </div>

                      {/* Device Info */}
                      <div className="flex-1 min-w-0 space-y-1">
                        <div className="flex items-center gap-2">
                          <span className="text-sm font-medium text-pearl-100 truncate">
                            {deviceName}
                          </span>
                          {token.purpose === 'deovr' && (
                            <span className="text-[11px] text-pearl-400 border border-noir-600 rounded px-1">
                              {t`VR`}
                            </span>
                          )}
                          {token.paired && (
                            <span className="text-[11px] text-pearl-400 border border-noir-600 rounded px-1">
                              {token.clientName || t`Paired`}
                            </span>
                          )}
                        </div>
                        <div className="flex items-center gap-1.5 text-xs text-pearl-500">
                          <span>{formatDate(token.createdAt)}</span>
                          {token.lastUsedAt && (
                            <>
                              <span className="text-pearl-600">·</span>
                              <span>{t`Last used ${formatDate(token.lastUsedAt)}`}</span>
                            </>
                          )}
                          {daysLeft !== null && (
                            <>
                              <span className="text-pearl-600">·</span>
                              <span
                                className={isExpiringSoon ? 'text-amber-400' : 'text-pearl-500'}
                              >
                                {daysLeft > 0 ? `${daysLeft}d left` : 'Expired'}
                              </span>
                            </>
                          )}
                        </div>
                      </div>

                      {/* Actions */}
                      {revokeConfirm === token.id ? (
                        <div className="flex items-center gap-1.5">
                          <button
                            onClick={() => revokeToken(token.id)}
                            className="px-2.5 py-1 bg-crimson-600 hover:bg-crimson-500 text-pearl-50 text-xs font-medium rounded transition-colors duration-150"
                          >
                            {t`Remove`}
                          </button>
                          <button
                            onClick={() => setRevokeConfirm(null)}
                            className="px-2.5 py-1 bg-noir-600 hover:bg-noir-500 text-pearl-300 text-xs rounded transition-colors duration-150"
                          >
                            {t`Cancel`}
                          </button>
                        </div>
                      ) : (
                        <button
                          onClick={() => setRevokeConfirm(token.id)}
                          className="p-1.5 text-pearl-600 opacity-100 transition-all duration-150 hover:text-crimson-400 md:opacity-0 md:group-hover:opacity-100 md:focus-visible:opacity-100"
                          title={t`Remove device`}
                          aria-label={t`Remove device`}
                        >
                          <TrashIcon className="h-4 w-4" />
                        </button>
                      )}
                    </div>
                  </div>
                );
              })
            )}
          </div>
        )}

        {/* Connection Guide */}
        {!generatedToken && (
          <div className="pt-4 border-t border-noir-700/50">
            <details className="group">
              <summary className="text-xs font-medium text-pearl-400 cursor-pointer hover:text-pearl-300 transition-colors duration-150 list-none flex items-center gap-1.5">
                <svg
                  className="h-3.5 w-3.5 text-pearl-500 transition-transform duration-150 group-open:rotate-90"
                  fill="none"
                  viewBox="0 0 24 24"
                  stroke="currentColor"
                  strokeWidth={2}
                >
                  <path strokeLinecap="round" strokeLinejoin="round" d="M9 5l7 7-7 7" />
                </svg>
                {t`How to connect`}
              </summary>
              <div className="mt-3 ps-5 space-y-2.5 text-xs text-pearl-500">
                <HereSphereConnection />
                <div className="flex gap-2 border-t border-noir-700 pt-3">
                  <span className="text-pearl-500 font-mono">{t`1.`}</span>
                  <span>{t`Open Jellyfin-compatible app (Infuse, Vidhub)`}</span>
                </div>
                <div className="flex gap-2">
                  <span className="text-pearl-500 font-mono">{t`2.`}</span>
                  <div>
                    <span>{t`Add server:`} </span>
                    <code className="bg-noir-800 px-1.5 py-0.5 rounded text-pearl-300 font-mono text-[11px]">
                      {serverUrl}
                    </code>
                  </div>
                </div>
                <div className="flex gap-2">
                  <span className="text-pearl-500 font-mono">{t`3.`}</span>
                  <span>{t`Enter the username, and the 12-character code as the password`}</span>
                </div>
                <p>
                  {t`Players paired before this server kept device sign-ins need to be added again.`}
                </p>
              </div>
            </details>
          </div>
        )}
      </div>
    </div>
  );
};

export default DeviceTokenManager;
