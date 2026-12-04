import React from 'react';
import { useQuery } from '@tanstack/react-query';
import { t } from '@lingui/core/macro';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  clientPolicyPreviewQuery,
  clientPolicyScopesQuery,
  updateClientPolicyScopeMutation,
} from '../../../platform/admin/clientPolicyQueries';
import type { ClientDeviceClass, ClientPolicyPatch } from '../../../platform/policy/clientPolicy';

const toggles: Array<keyof ClientPolicyPatch> = [
  'imagesAllowed',
  'galleriesAllowed',
  'originalMediaAllowed',
  'downloadsAllowed',
  'offlineStorageAllowed',
  'castingAllowed',
  'externalPlaybackAllowed',
  'immersivePlaybackAllowed',
  'passthroughAllowed',
  'mixedRealityAllowed',
  'spatialSensingAllowed',
  'interactiveDevicesAllowed',
];

const toggleLabel = (key: keyof ClientPolicyPatch): string => {
  switch (key) {
    case 'imagesAllowed':
      return t`Show images and artwork`;
    case 'galleriesAllowed':
      return t`Show galleries`;
    case 'originalMediaAllowed':
      return t`Allow original media`;
    case 'downloadsAllowed':
      return t`Allow downloads`;
    case 'offlineStorageAllowed':
      return t`Allow offline storage`;
    case 'castingAllowed':
      return t`Allow casting`;
    case 'externalPlaybackAllowed':
      return t`Allow external playback`;
    case 'immersivePlaybackAllowed':
      return t`Allow immersive playback`;
    case 'passthroughAllowed':
      return t`Allow camera passthrough`;
    case 'mixedRealityAllowed':
      return t`Allow mixed reality`;
    case 'spatialSensingAllowed':
      return t`Allow spatial sensing`;
    case 'interactiveDevicesAllowed':
      return t`Allow local interactive devices`;
    default:
      return String(key);
  }
};

const flatTranscodeLimits = [-1, 1080, 1440, 2160, 0];
const vrTranscodeLimits = [-1, 2880, 4096, 5760, 8192, 0];

const transcodeLimitLabel = (value: number | undefined, kind: 'flat' | 'vr'): string => {
  if (value === undefined || value === -1) return t`Auto`;
  if (value === 0) return t`No limit`;
  return kind === 'flat' ? `${value}p` : String(value);
};

const TranscodeLimitSelect = ({
  label,
  options,
  kind,
  value,
  onChange,
}: {
  label: string;
  options: number[];
  kind: 'flat' | 'vr';
  value: number | undefined;
  onChange: (value: number) => void;
}) => {
  const id = React.useId();
  return (
    <div className="text-sm">
      <label htmlFor={id} className="mb-1 block text-pearl-400">
        {label}
      </label>
      <select
        id={id}
        className="w-full rounded border border-noir-600 bg-noir-900 px-3 py-2"
        value={value ?? -1}
        onChange={(event) => onChange(Number(event.currentTarget.value))}
      >
        {options.map((option) => (
          <option key={option} value={option}>
            {transcodeLimitLabel(option, kind)}
          </option>
        ))}
      </select>
    </div>
  );
};

const ClientPolicyAdmin: React.FC = () => {
  const scopes = useQuery(clientPolicyScopesQuery());
  const installation = scopes.data?.find(
    (scope) => scope.kind === 'installation' && scope.id === 'default'
  );
  const [policy, setPolicy] = React.useState<ClientPolicyPatch>({});
  const [deviceClass, setDeviceClass] = React.useState<ClientDeviceClass>('web');

  React.useEffect(() => {
    if (installation) setPolicy(installation.policy);
  }, [installation]);

  const save = useAdminMutation(updateClientPolicyScopeMutation);
  const preview = useQuery(clientPolicyPreviewQuery(deviceClass));

  return (
    // A section of Administration (/admin#client-policy), no longer a page under Settings.
    <section id="client-policy" className="admin-section-anchor py-8 text-pearl-100">
      <header className="mb-8 border-b border-noir-700 pb-5">
        <h2 className="text-lg font-semibold text-pearl-50">{t`Client policy`}</h2>
        <p className="mt-1 max-w-2xl text-sm text-pearl-500">
          {t`Control images, downloads, quality, casting, and offline access on every client.`}
        </p>
        <p className="mt-2 max-w-3xl text-sm leading-6 text-pearl-400">
          {t`These rules are enforced by Velvet Server across web, mobile, TV, XR, and protocol clients.`}
        </p>
      </header>

      {scopes.isError && <p role="alert">{t`Client policy could not be loaded.`}</p>}
      <section className="grid gap-8 lg:grid-cols-[1fr_20rem]">
        <form
          className="space-y-6"
          onSubmit={(event) => {
            event.preventDefault();
            save.mutate({
              kind: 'installation',
              id: 'default',
              policy,
              expectedRevision: installation?.revision ?? 0,
            });
          }}
        >
          <fieldset className="space-y-3">
            <legend className="mb-3 text-lg font-semibold">{t`Installation defaults`}</legend>
            {toggles.map((key) => (
              <label
                key={key}
                className="flex items-center justify-between gap-4 border-b border-noir-800 py-3"
              >
                <span>{toggleLabel(key)}</span>
                <input
                  type="checkbox"
                  checked={policy[key] !== false}
                  onChange={(event) =>
                    setPolicy((current) => ({ ...current, [key]: event.target.checked }))
                  }
                />
              </label>
            ))}
          </fieldset>
          <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
            <label className="text-sm">
              <span className="mb-1 block text-pearl-400">{t`Download items`}</span>
              <input
                className="w-full rounded border border-noir-600 bg-noir-900 px-3 py-2"
                type="number"
                min="1"
                value={policy.maxDownloadItems ?? 100}
                onChange={(event) =>
                  setPolicy((current) => ({
                    ...current,
                    maxDownloadItems: Number(event.target.value),
                  }))
                }
              />
            </label>
            <label className="text-sm">
              <span className="mb-1 block text-pearl-400">{t`Download bytes`}</span>
              <input
                className="w-full rounded border border-noir-600 bg-noir-900 px-3 py-2"
                type="number"
                min="1"
                value={policy.maxDownloadBytes ?? 1073741824}
                onChange={(event) =>
                  setPolicy((current) => ({
                    ...current,
                    maxDownloadBytes: Number(event.target.value),
                  }))
                }
              />
            </label>
            <label className="text-sm">
              <span className="mb-1 block text-pearl-400">{t`Retention hours`}</span>
              <input
                className="w-full rounded border border-noir-600 bg-noir-900 px-3 py-2"
                type="number"
                min="1"
                value={policy.downloadRetentionHours ?? 720}
                onChange={(event) =>
                  setPolicy((current) => ({
                    ...current,
                    downloadRetentionHours: Number(event.target.value),
                  }))
                }
              />
            </label>
            <label className="text-sm">
              <span className="mb-1 block text-pearl-400">{t`Maximum bitrate`}</span>
              <input
                className="w-full rounded border border-noir-600 bg-noir-900 px-3 py-2"
                type="number"
                min="1"
                value={policy.maxPlaybackBitrate ?? 1000000000000}
                onChange={(event) =>
                  setPolicy((current) => ({
                    ...current,
                    maxPlaybackBitrate: Number(event.target.value),
                  }))
                }
              />
            </label>
            <TranscodeLimitSelect
              label={t`Maximum transcode resolution`}
              options={flatTranscodeLimits}
              kind="flat"
              value={policy.maxTranscodeHeight}
              onChange={(maxTranscodeHeight) =>
                setPolicy((current) => ({ ...current, maxTranscodeHeight }))
              }
            />
            <TranscodeLimitSelect
              label={t`Maximum VR transcode width`}
              options={vrTranscodeLimits}
              kind="vr"
              value={policy.maxVRTranscodeWidth}
              onChange={(maxVRTranscodeWidth) =>
                setPolicy((current) => ({ ...current, maxVRTranscodeWidth }))
              }
            />
          </div>
          {save.isError && (
            <p role="alert">{t`The policy could not be saved. Reload and try again.`}</p>
          )}
          <button
            className="rounded bg-crimson-600 px-4 py-2 font-medium text-white hover:bg-crimson-500"
            type="submit"
            disabled={save.isPending || scopes.isLoading}
          >
            {save.isPending ? t`Saving…` : t`Save policy`}
          </button>
        </form>

        <aside className="border-s border-noir-700 ps-6">
          <h2 className="text-lg font-semibold">{t`Effective preview`}</h2>
          <label className="mt-4 block text-sm">
            <span className="mb-1 block text-pearl-400">{t`Device class`}</span>
            <select
              className="w-full rounded border border-noir-600 bg-noir-900 px-3 py-2"
              value={deviceClass}
              onChange={(event) => setDeviceClass(event.target.value as ClientDeviceClass)}
            >
              {['web', 'ios', 'android', 'tv', 'xr', 'protocol'].map((value) => (
                <option key={value} value={value}>
                  {value}
                </option>
              ))}
            </select>
          </label>
          {preview.data && (
            <dl className="mt-5 space-y-2 text-sm">
              <div>
                <dt className="text-pearl-500">{t`Revision`}</dt>
                <dd>{preview.data.revision}</dd>
              </div>
              <div>
                <dt className="text-pearl-500">{t`Images`}</dt>
                <dd>{preview.data.rules.imagesAllowed ? t`Allowed` : t`Blocked`}</dd>
              </div>
              <div>
                <dt className="text-pearl-500">{t`Downloads`}</dt>
                <dd>{preview.data.rules.downloadsAllowed ? t`Allowed` : t`Blocked`}</dd>
              </div>
              <div>
                <dt className="text-pearl-500">{t`Mixed reality`}</dt>
                <dd>{preview.data.rules.mixedRealityAllowed ? t`Allowed` : t`Blocked`}</dd>
              </div>
              <div>
                <dt className="text-pearl-500">{t`Interactive devices`}</dt>
                <dd>{preview.data.rules.interactiveDevicesAllowed ? t`Allowed` : t`Blocked`}</dd>
              </div>
              <div>
                <dt className="text-pearl-500">{t`Maximum items`}</dt>
                <dd>{preview.data.rules.maxDownloadItems}</dd>
              </div>
              <div>
                <dt className="text-pearl-500">{t`Transcode resolution`}</dt>
                <dd>{transcodeLimitLabel(preview.data.rules.maxTranscodeHeight, 'flat')}</dd>
              </div>
              <div>
                <dt className="text-pearl-500">{t`VR transcode width`}</dt>
                <dd>{transcodeLimitLabel(preview.data.rules.maxVRTranscodeWidth, 'vr')}</dd>
              </div>
            </dl>
          )}
        </aside>
      </section>
    </section>
  );
};

export default ClientPolicyAdmin;
