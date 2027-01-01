import React, { useState } from 'react';
import { t } from '@lingui/core/macro';
import { CheckBadgeIcon, ShieldCheckIcon, ChevronDownIcon } from '@heroicons/react/24/outline';
import { useQuery } from '@tanstack/react-query';
import { PluginReviewBadge, PrivatePluginBadge } from './PluginReviewBadge';
import { pluginDisplayName } from '../../../platform/admin/pluginDisplayName';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  availablePluginsQuery,
  installedPluginsQuery,
  pluginActionMutation,
  pluginSourcesQuery,
} from '../../../platform/admin/pluginSourcesQueries';
import {
  getEnabledClientPlugins,
  pluginErrorMessage,
} from '../../../platform/admin/pluginSourcesApi';
import { isClientPlugin } from '../../../platform/admin/clientPlugins';
import { queryKeys } from '../../../platform/query/keys';
import {
  setPluginSourceEnabled,
  deletePluginSource,
  createPluginSource,
  stagePlugin,
  reviewPlugin,
  stagePluginFile,
  setPluginEnabled,
  abortPluginInvocation,
  resolvePluginEventGap,
  retryPluginUpdate,
} from '../../../platform/admin/pluginActionsApi';
import {
  largePluginStorage,
  pluginInstallChanges,
  pluginUpdateChanges,
  pluginUpdateReasons,
} from '../../../platform/admin/pluginUpdateChanges';
import type {
  AvailablePlugin,
  ExtensionInstallation,
  ExtensionPackageEnvelope,
  PluginSignature,
} from '../../../platform/velvet/generated';
import { comparePluginVersions } from '../../../platform/admin/pluginVersions';
import { firstPartyOrigin, sourceCanUpdate } from '../../../platform/admin/pluginOrigins';
import ModalDialogShell from '../../../components/ModalDialogShell';
import { VelvetSdkError } from '../../../platform/velvet/sdkTransport';
import AdminErrorNotice from './AdminErrorNotice';

const dialogBodyClass = 'space-y-4 overflow-y-auto px-4 py-4 text-sm text-pearl-300 sm:px-6';
const actionClass =
  'min-h-11 rounded-md border border-noir-600 bg-noir-800 px-4 py-2 text-sm text-pearl-100 hover:bg-noir-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50';

import {
  USER_DATA_PLUGIN_ID,
  USER_DATA_STORE_PERMISSION,
  pluginServerStorageSelected,
} from '../../../platform/admin/pluginPermissions';

const reviewedServerStorage = (installation: ExtensionInstallation) =>
  pluginServerStorageSelected(installation) && installation.storageReviewed !== false;

const storageStatus = (installation: ExtensionInstallation) => {
  if (!pluginServerStorageSelected(installation)) return t`Browser storage only`;
  if (installation.privateStorageReady === false)
    return t`Server sync unavailable. Ask the host to check the storage key and server logs.`;
  if (installation.storageReviewed === false)
    return t`Server sync is off. Review the hosting warning in Data storage.`;
  return t`Server storage selected`;
};

// Official versions only; other sources carry no signature state.
const signatureLabel = ({ status, signer = '' }: PluginSignature): string => {
  switch (status) {
    case 'verified':
      return t`Signed by ${signer}`;
    case 'unsigned':
      return t`Not signed. Official plugins install only from signed releases.`;
    case 'untrusted_signer':
      return t`Signed by an untrusted identity: ${signer}`;
    default:
      return t`The signature does not verify.`;
  }
};

// Keep provenance separate from signature verification. A signed catalog entry
// describes the selected release only, never an already installed package.
const TrustHint = ({ official, description }: { official?: boolean; description: string }) => {
  const id = React.useId();
  const [open, setOpen] = useState(false);
  const Icon = official ? CheckBadgeIcon : ShieldCheckIcon;
  return (
    <span
      className="inline-flex"
      onMouseEnter={() => setOpen(true)}
      onMouseLeave={() => setOpen(false)}
    >
      <button
        type="button"
        aria-label={official ? t`Official plugin` : t`Signature verified`}
        aria-describedby={id}
        className={`grid h-8 w-8 place-items-center rounded-md hover:bg-noir-700 focus-visible:ring-2 focus-visible:ring-crimson-400 ${official ? 'text-crimson-300' : 'text-emerald-400'}`}
        onFocus={() => setOpen(true)}
        onClick={(event) => {
          event.currentTarget.focus();
          setOpen(true);
        }}
        onBlur={() => setOpen(false)}
        onKeyDown={(event) => {
          if (event.key === 'Escape') setOpen(false);
        }}
      >
        <Icon aria-hidden="true" className="h-5 w-5" />
      </button>
      <span
        id={id}
        role="tooltip"
        hidden={!open}
        className="absolute start-0 top-full z-20 w-72 max-w-full rounded-md border border-noir-600 bg-noir-800 p-3 text-xs leading-5 text-pearl-100 shadow-lg [overflow-wrap:anywhere]"
      >
        {description}
      </span>
    </span>
  );
};

const downgradeLabel = (installedVersion: string, version: string): string =>
  t`This is a downgrade from ${installedVersion} to ${version}. Older versions may not understand data written by newer versions.`;

const stagedLabel = (pluginName: string, version: string): string =>
  t`${pluginName} ${version} is staged and cannot run until you approve its permissions.`;

// Why an update could not be applied. A failure before the new version replaced
// the old one leaves the running version; one at the installed version has no rollback, and the
// plugin waits for a retry.
const updateFailureLabel = (
  installation: ExtensionInstallation,
  failure: NonNullable<ExtensionInstallation['updateFailure']>,
  runningVersion: string
): string => {
  const version = failure.version;
  if (failure.digest !== installation.digest) {
    switch (failure.reason) {
      case 'verification_failed':
        return t`Version ${version} could not be verified, so ${runningVersion} is still running.`;
      case 'staging_failed':
        return t`Version ${version} could not be staged, so ${runningVersion} is still running. Check the server log for the cause.`;
      default:
        return t`Updating to ${version} failed, so ${runningVersion} is still running. Check the server log for the cause.`;
    }
  }
  if (failure.reason === 'interrupted')
    return t`Velvet stopped while updating to ${version}. The previous version cannot safely run on data the update may have migrated, so this plugin is disabled until the update is retried.`;
  return t`Updating to ${version} failed. The previous version cannot safely run on data the update may have migrated, so this plugin is disabled until the update is retried. Check the server log for the cause.`;
};

const PluginsAdmin: React.FC = () => {
  const [filter, setFilter] = useState<'all' | 'installed' | 'available' | 'updates'>('all');
  const [name, setName] = useState('');
  const [url, setUrl] = useState('');
  const [validation, setValidation] = useState('');
  const [selectedVersions, setSelectedVersions] = useState<Record<string, string>>({});
  const [selectedSources, setSelectedSources] = useState<Record<string, string>>({});
  const [downgrade, setDowngrade] = useState<{ plugin: AvailablePlugin; version: string } | null>(
    null
  );
  const [recovery, setRecovery] = useState<ExtensionInstallation | null>(null);
  const [acknowledgedEffects, setAcknowledgedEffects] = useState(false);
  const [eventGapResolution, setEventGapResolution] = useState<ExtensionInstallation | null>(null);
  const [acknowledgedEventLoss, setAcknowledgedEventLoss] = useState(false);
  const [review, setReview] = useState<ExtensionInstallation | null>(null);
  const [notice, setNotice] = useState('');
  const [serverStorage, setServerStorage] = useState(false);
  const [approved, setApproved] = useState(false);
  const [uploadOpen, setUploadOpen] = useState(false);
  const [file, setFile] = useState<File | null>(null);
  const sources = useQuery(pluginSourcesQuery());
  const catalog = useQuery(availablePluginsQuery());
  const installed = useQuery(installedPluginsQuery());
  const sourceFor = (sourceId: string) =>
    sources.data?.items.find((source) => source.id === sourceId);
  const hasClientPlugin = installed.data?.items.some((item) => isClientPlugin(item.manifest));
  const enabledClientPlugins = useQuery({
    queryKey: queryKeys.enabledClientPlugins(),
    queryFn: getEnabledClientPlugins,
    enabled: Boolean(hasClientPlugin),
    retry: false,
  });
  const mutation = useAdminMutation(pluginActionMutation);
  const stage = (plugin: AvailablePlugin, version: string) =>
    mutation.mutate(() => stagePlugin(plugin.sourceId, plugin.id, version), {
      onSuccess: (result) => {
        const installation = result as ExtensionInstallation;
        setDowngrade(null);
        setApproved(false);
        setNotice('');
        if (installation.state !== 'awaiting_review' && installation.pendingUpdate) {
          // A wider update is reviewed and approved by its own digest.
          const pending = installation.pendingUpdate;
          setServerStorage(reviewedServerStorage(installation));
          setReview({ ...installation, manifest: pending.manifest, digest: pending.digest });
        } else if (installation.state === 'awaiting_review') {
          setServerStorage(reviewedServerStorage(installation));
          setReview(installation);
        } else {
          setNotice(
            t`Updated ${pluginDisplayName(installation.manifest.id, installation.manifest.name)} to ${installation.manifest.version}.`
          );
        }
      },
    });
  const failedSource =
    catalog.error instanceof VelvetSdkError ? catalog.error.details?.sourceId : undefined;
  // Sources the catalog skipped while other sources still answered.
  const missingSources = new Set(catalog.data?.failedSources ?? []);
  // The running installation a reviewed update would replace, when the review is of an update.
  const reviewRunning = review
    ? installed.data?.items.find(
        (item) =>
          item.manifest.id === review.manifest.id && item.pendingUpdate?.digest === review.digest
      )
    : undefined;
  // Updates list what they add to the running version; anything else lists everything it asks
  // for, compared with nothing installed. Approving the review grants all of it.
  const reviewChanges = review
    ? reviewRunning
      ? pluginUpdateChanges(reviewRunning, review.manifest)
      : pluginInstallChanges(review.manifest)
    : [];
  // A client app has no permissions; Core's stored limits are not a request.
  const reviewIsClient = review ? isClientPlugin(review.manifest) : false;
  // A large self-declared storage limit stands out.
  const reviewStorage = review ? largePluginStorage(review.manifest) : null;
  const pluginIds = [
    ...new Set([
      ...(catalog.data?.items.map((plugin) => plugin.id) ?? []),
      ...(installed.data?.items.map((item) => item.manifest.id) ?? []),
    ]),
  ];
  const installedIds = new Set([
    ...(installed.data?.items.map((item) => item.manifest.id) ?? []),
    ...(catalog.data?.items.filter((item) => item.installedVersion).map((item) => item.id) ?? []),
  ]);
  const updates = new Set([
    ...(installed.data?.items
      .filter((item) => item.pendingUpdate)
      .map((item) => item.manifest.id) ?? []),
    ...(catalog.data?.items
      .filter(
        (item) =>
          item.updateAvailable &&
          sourceCanUpdate(
            sourceFor(item.sourceId),
            installed.data?.items.find((i) => i.manifest.id === item.id)?.origin
          )
      )
      .map((item) => item.id) ?? []),
  ]);
  const visibleIds = pluginIds.filter((id) =>
    filter === 'updates'
      ? updates.has(id)
      : filter === 'all' || installedIds.has(id) === (filter === 'installed')
  );
  return (
    <section id="plugins" className="admin-section-anchor space-y-4 text-pearl-300">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="text-lg font-semibold text-pearl-50">{t`Plugins`}</h2>
        <button
          className={actionClass}
          onClick={() => {
            setFile(null);
            setUploadOpen(true);
            mutation.reset();
          }}
        >
          {t`Install from file`}
        </button>
      </div>
      {(sources.error || catalog.error || installed.error || mutation.error) && (
        <AdminErrorNotice
          summary={pluginErrorMessage(
            mutation.error || sources.error || catalog.error || installed.error
          )}
        />
      )}
      {(catalog.isLoading || installed.isLoading) && <p role="status">{t`Loading plugins…`}</p>}
      {notice && <p role="status">{notice}</p>}
      {catalog.isSuccess && installed.isSuccess && pluginIds.length === 0 && (
        <p className="text-sm text-pearl-400">{t`No plugins are listed in the enabled sources.`}</p>
      )}
      {pluginIds.length > 0 && (
        <div className="flex flex-wrap gap-1" role="group" aria-label={t`Plugins`}>
          {(
            [
              ['all', t`All`, pluginIds.length],
              ['installed', t`Installed`, installedIds.size],
              ['updates', t`Updates`, updates.size],
              ['available', t`Not installed`, pluginIds.length - installedIds.size],
            ] as const
          ).map(([key, label, count]) => (
            <button
              key={key}
              type="button"
              aria-pressed={filter === key}
              onClick={() => setFilter(key)}
              className="inline-flex min-h-11 items-center gap-2 rounded-md px-3 text-sm text-pearl-300 hover:bg-noir-850 focus-visible:ring-2 focus-visible:ring-crimson-400 aria-pressed:bg-noir-700 aria-pressed:text-pearl-50"
            >
              {label} <span className="text-xs tabular-nums text-pearl-400">{count}</span>
            </button>
          ))}
        </div>
      )}
      {pluginIds.length > 0 && visibleIds.length === 0 && (
        <p className="text-sm text-pearl-400">{t`No results`}</p>
      )}
      {visibleIds.length > 0 && (
        <div className="divide-y divide-noir-700 rounded-lg border border-noir-700 bg-noir-900">
          {visibleIds.map((id) => {
            const installation = installed.data?.items.find((item) => item.manifest.id === id);
            // An installed plugin is updated only from a source of its own origin class.
            const candidates =
              catalog.data?.items.filter(
                (plugin) =>
                  plugin.id === id &&
                  (!installation ||
                    sourceCanUpdate(sourceFor(plugin.sourceId), installation.origin))
              ) ?? [];
            // Present one first-party source. Local packages are only a fallback for
            // plugins absent from the published feed, never a separate catalog choice.
            const firstParty =
              candidates.find((item) => sourceFor(item.sourceId)?.official) ??
              candidates.find((item) => sourceFor(item.sourceId)?.bundled);
            const choices = [
              ...(firstParty ? [firstParty] : []),
              ...candidates.filter((item) => {
                const source = sourceFor(item.sourceId);
                return !source?.official && !source?.bundled;
              }),
            ];
            const plugin =
              choices.find((item) => item.sourceId === selectedSources[id]) ?? choices[0];
            const pluginName = pluginDisplayName(id, installation?.manifest.name ?? plugin.name);
            const key = plugin ? `${plugin.sourceId}:${id}` : id;
            // Revoked releases are never offered.
            const versions = (plugin?.versions ?? [])
              .filter((item) => !item.revoked)
              .sort((a, b) => comparePluginVersions(b.version, a.version));
            const version = selectedVersions[key] ?? versions[0]?.version ?? '';
            const signature = versions.find((item) => item.version === version)?.signature;
            const installedVersion =
              installation?.manifest.version ?? plugin?.installedVersion ?? '';
            const origin = installation?.origin;
            const source = plugin && sourceFor(plugin.sourceId);
            const official = installation
              ? origin && !origin.inferred && firstPartyOrigin(origin)
              : source?.official || source?.bundled;
            const bundled = installation ? origin?.kind === 'bundled' : source?.bundled;
            const verifiedRelease = signature?.status === 'verified' && source?.official;
            const installedSigner =
              origin?.kind === 'official' && !origin.inferred && origin.signer;
            const installedRevoked = Boolean(
              installedVersion &&
              plugin?.versions.some((item) => item.version === installedVersion && item.revoked)
            );
            const needsReview = installation?.state === 'awaiting_review';
            // What a staged update adds that Velvet can name, such as API Key support.
            const updateReasons = installation?.pendingUpdate
              ? pluginUpdateReasons(installation, installation.pendingUpdate.manifest)
              : [];
            const migrating = installation?.state === 'migrating';
            const enabled = installation?.state === 'enabled';
            const stateLabel = needsReview
              ? t`Review required`
              : migrating
                ? t`Migrating…`
                : installation
                  ? enabled
                    ? t`Enabled`
                    : t`Disabled`
                  : installedVersion
                    ? t`Installed`
                    : t`Not installed`;
            const sourceLabel = t`Source for ${pluginName}`;
            const versionControls =
              plugin &&
              !needsReview &&
              !migrating &&
              versions.some((item) => item.version !== installedVersion) ? (
                <div className="relative flex min-w-0 flex-wrap items-center justify-end gap-2">
                  {choices.length > 1 && (
                    <label className="min-w-0 space-y-1 text-xs text-pearl-400">
                      <span className="block">{sourceLabel}</span>
                      <select
                        aria-label={sourceLabel}
                        value={plugin.sourceId}
                        onChange={(event) =>
                          setSelectedSources((current) => ({
                            ...current,
                            [id]: event.target.value,
                          }))
                        }
                        className="min-h-11 max-w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-200"
                      >
                        {choices.map((choice) => (
                          <option key={choice.sourceId} value={choice.sourceId}>
                            {sourceFor(choice.sourceId)?.bundled
                              ? (sources.data?.items.find((source) => source.official)?.name ??
                                t`Velvet Project`)
                              : (sourceFor(choice.sourceId)?.name ?? choice.sourceId)}
                          </option>
                        ))}
                      </select>
                    </label>
                  )}
                  <label className="min-w-0 space-y-1 text-xs text-pearl-400">
                    <select
                      aria-label={t`Version for ${pluginName}`}
                      value={version}
                      onChange={(event) =>
                        setSelectedVersions((current) => ({
                          ...current,
                          [key]: event.target.value,
                        }))
                      }
                      className="min-h-11 max-w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-200"
                    >
                      {versions.map((item) => (
                        <option key={item.version} value={item.version}>
                          {item.version}
                        </option>
                      ))}
                    </select>
                  </label>
                  <button
                    className={actionClass}
                    disabled={
                      mutation.isPending ||
                      installed.isPending ||
                      installed.isError ||
                      needsReview ||
                      migrating ||
                      !version ||
                      version === installedVersion ||
                      (signature !== undefined && signature.status !== 'verified')
                    }
                    aria-label={
                      installedVersion ? t`Update ${pluginName}` : t`Install ${pluginName}`
                    }
                    onClick={() => {
                      if (installedVersion && comparePluginVersions(version, installedVersion) < 0)
                        setDowngrade({ plugin: { ...plugin, installedVersion }, version });
                      else stage(plugin, version);
                    }}
                  >
                    {installedVersion ? t`Update` : t`Install`}
                  </button>
                  {verifiedRelease && installedVersion && (
                    <TrustHint
                      description={t`The release index is verified. Velvet verifies the package at installation. ${signatureLabel(signature)}`}
                    />
                  )}
                </div>
              ) : null;
            return (
              <article key={id} aria-label={pluginName} className="space-y-2 px-4 py-3 text-sm">
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <div className="min-w-0 flex-1 basis-52">
                    <div className="relative flex flex-wrap items-center">
                      <h3 className="break-words font-medium text-pearl-100">{pluginName}</h3>
                      {(plugin?.private || origin?.sourceId === 'private-github') && (
                        <PrivatePluginBadge />
                      )}
                      {plugin?.review?.inReview && <PluginReviewBadge />}
                      {official && (
                        <TrustHint
                          official
                          description={
                            bundled
                              ? t`Velvet includes this official plugin with the server.`
                              : t`This plugin comes from the official Velvet Project catalog.`
                          }
                        />
                      )}
                      {installedSigner && (
                        <TrustHint
                          description={t`Velvet verified the installed package signature. Signed by ${installedSigner}`}
                        />
                      )}
                      {!installedVersion && verifiedRelease && (
                        <TrustHint
                          description={t`The release index is verified. Velvet verifies the package at installation. ${signatureLabel(signature)}`}
                        />
                      )}
                    </div>
                    <p className="flex flex-wrap items-center gap-1.5 text-xs text-pearl-400">
                      <span
                        aria-hidden="true"
                        className={`h-1.5 w-1.5 rounded-full ${enabled ? 'bg-emerald-400' : needsReview || migrating ? 'bg-amber-300' : 'bg-noir-500'}`}
                      />
                      {installedVersion ? `v${installedVersion} · ` : ''}
                      {stateLabel}
                      {installation && isClientPlugin(installation.manifest) && (
                        <>
                          {' · '}
                          {t`Client app`}
                        </>
                      )}
                    </p>
                    {enabled && installation?.manifest.resources?.includes('metadata-provider') && (
                      <a
                        href="#metadata-providers"
                        className="text-xs text-crimson-300 underline"
                      >{t`Metadata providers`}</a>
                    )}
                    {enabled &&
                      installation &&
                      isClientPlugin(installation.manifest) &&
                      (() => {
                        const slug = enabledClientPlugins.data?.items.find(
                          (item) => item.id === installation.manifest.id
                        )?.slug;
                        return slug ? (
                          <a href={`/apps/${slug}/`} className="text-xs text-crimson-300 underline">
                            {t`Open`}
                          </a>
                        ) : null;
                      })()}
                  </div>
                  {installation && (
                    <button
                      type="button"
                      role="switch"
                      aria-checked={enabled}
                      aria-label={t`Enable ${pluginName}`}
                      title={
                        needsReview
                          ? t`Review permissions before enabling this plugin.`
                          : migrating
                            ? t`Wait for migration to finish.`
                            : enabled
                              ? t`Disable plugin`
                              : t`Enable plugin`
                      }
                      disabled={
                        mutation.isPending ||
                        needsReview ||
                        migrating ||
                        Boolean(installation.invocationRecovery) ||
                        installation.manifest.migrations?.some(
                          (migration) => !installation.appliedMigrations.includes(migration.id)
                        )
                      }
                      onClick={() =>
                        mutation.mutate(() => setPluginEnabled(id, !enabled), {
                          onError: () => {
                            void installed.refetch();
                          },
                        })
                      }
                      className="inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-md focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-45"
                    >
                      <span
                        aria-hidden="true"
                        className={`inline-flex h-6 w-10 items-center rounded-full transition-colors ${enabled ? 'bg-crimson-600' : 'bg-noir-600'}`}
                      >
                        <span
                          className={`h-4 w-4 rounded-full bg-pearl-50 transition-transform motion-reduced:transition-none ${enabled ? 'translate-x-5 rtl:-translate-x-5' : 'translate-x-1 rtl:-translate-x-1'}`}
                        />
                      </span>
                    </button>
                  )}
                  {!installedVersion && versionControls}
                </div>
                {versionControls && signature && signature.status !== 'verified' && (
                  <p className="w-full break-words text-xs text-amber-300">
                    {signatureLabel(signature)}
                  </p>
                )}
                {installedRevoked && (
                  <p role="alert" className="text-sm text-crimson-300">
                    {t`The publisher revoked ${pluginName} ${installedVersion}. Update to another version.`}
                  </p>
                )}
                {migrating && (
                  <button
                    className={actionClass}
                    disabled={mutation.isPending}
                    onClick={() => mutation.mutate(() => setPluginEnabled(id, false))}
                  >
                    {t`Disable plugin`}
                  </button>
                )}
                {installation?.state === 'disabled' && installation.invocationRecovery && (
                  <div className="space-y-2">
                    <p role="status">{t`An unfinished invocation needs review before this plugin can run again.`}</p>
                    {installation.invocationRecovery.journalToken ? (
                      <button
                        className={actionClass}
                        disabled={mutation.isPending}
                        onClick={() => {
                          setRecovery(installation);
                          setAcknowledgedEffects(false);
                          mutation.reset();
                        }}
                      >
                        {t`Abort unfinished invocation`}
                      </button>
                    ) : (
                      <p>{t`Recovery evidence cannot be safely archived. Check server storage and logs before retrying.`}</p>
                    )}
                  </div>
                )}
                {installation?.eventQueueGap && !installation.eventQueueGap.resolvedAt && (
                  <div className="space-y-2 rounded-md border border-crimson-600/40 bg-crimson-950/20 p-3 text-sm">
                    <p role="status">
                      {t`Event delivery is paused for this plugin because its queue reached a retention limit. Some committed events were not delivered. Other plugins continue receiving events.`}
                    </p>
                    <button
                      className={actionClass}
                      disabled={mutation.isPending}
                      onClick={() => {
                        setEventGapResolution(installation);
                        setAcknowledgedEventLoss(false);
                        mutation.reset();
                      }}
                    >
                      {t`Review event delivery gap`}
                    </button>
                  </div>
                )}
                {installation?.pendingUpdate && (
                  <div className="space-y-2 rounded-md border border-noir-600 bg-noir-850 p-3 text-sm">
                    <p role="status">
                      {updateReasons.length > 0
                        ? t`Update waiting for approval: ${pluginName} ${installation.pendingUpdate.manifest.version} ${updateReasons.join(', ')}. ${installedVersion} keeps running until you approve it.`
                        : t`Update needs review: ${pluginName} ${installation.pendingUpdate.manifest.version} asks for more than this version was granted. ${installedVersion} keeps running until you approve it.`}
                    </p>
                    <button
                      className={actionClass}
                      disabled={mutation.isPending || migrating}
                      onClick={() => {
                        const pending = installation.pendingUpdate!;
                        setApproved(false);
                        setServerStorage(reviewedServerStorage(installation));
                        // The update is reviewed and approved by its own digest.
                        setReview({
                          ...installation,
                          manifest: pending.manifest,
                          digest: pending.digest,
                        });
                        mutation.reset();
                      }}
                    >
                      {t`Review update to ${installation.pendingUpdate.manifest.version}`}
                    </button>
                  </div>
                )}
                {installation?.updateFailure && (
                  <div className="space-y-2">
                    <p role="alert" className="text-sm text-crimson-300">
                      {updateFailureLabel(
                        installation,
                        installation.updateFailure,
                        installedVersion
                      )}
                    </p>
                    {installation.updateFailure.digest === installation.digest && (
                      <button
                        className={actionClass}
                        disabled={mutation.isPending || Boolean(installation.invocationRecovery)}
                        onClick={() => {
                          if (
                            pluginServerStorageSelected(installation) &&
                            installation.storageReviewed === false
                          ) {
                            setApproved(false);
                            setServerStorage(false);
                            setReview(installation);
                            return;
                          }
                          mutation.mutate(() => retryPluginUpdate(installation), {
                            onError: () => {
                              void installed.refetch();
                            },
                          });
                        }}
                      >
                        {t`Retry update`}
                      </button>
                    )}
                  </div>
                )}
                {installation?.eventQueueGap?.resolvedAt && (
                  <p className="text-xs text-pearl-400" role="status">
                    {t`A previous event delivery gap was acknowledged. Events skipped during that gap cannot be replayed.`}
                  </p>
                )}
                {installation?.state === 'disabled' &&
                  installation.manifest.migrations?.some(
                    (migration) => !installation.appliedMigrations.includes(migration.id)
                  ) &&
                  !installation.invocationRecovery && (
                    <button
                      className={actionClass}
                      disabled={mutation.isPending}
                      onClick={() => {
                        setReview(installation);
                        setServerStorage(reviewedServerStorage(installation));
                        setApproved(false);
                      }}
                    >
                      {t`Review permissions for ${pluginName}`}
                    </button>
                  )}
                {id === USER_DATA_PLUGIN_ID && installation && !needsReview && !migrating && (
                  <div className="flex flex-wrap items-center justify-between gap-3">
                    <p className="text-xs text-pearl-400">{storageStatus(installation)}</p>
                    <button
                      className={actionClass}
                      disabled={mutation.isPending || !enabled}
                      onClick={() => {
                        setApproved(false);
                        setServerStorage(reviewedServerStorage(installation));
                        setReview(installation);
                      }}
                    >
                      {t`Data storage`}
                    </button>
                  </div>
                )}
                {needsReview && (
                  <button
                    className={actionClass}
                    onClick={() => {
                      setApproved(false);
                      setServerStorage(reviewedServerStorage(installation));
                      setReview(installation);
                    }}
                  >
                    {t`Review permissions for ${pluginName}`}
                  </button>
                )}
                {installedVersion && versionControls && (
                  <details className="group">
                    <summary className="flex min-h-11 w-fit cursor-pointer list-none items-center gap-2 rounded-sm text-xs text-pearl-300 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 [&::-webkit-details-marker]:hidden">
                      {plugin?.updateAvailable ? t`Update available` : t`Version options`}
                      <ChevronDownIcon
                        className="h-3.5 w-3.5 transition-transform group-open:rotate-180 motion-reduced:transition-none"
                        aria-hidden="true"
                      />
                    </summary>
                    <div className="pt-1">{versionControls}</div>
                  </details>
                )}
              </article>
            );
          })}
        </div>
      )}
      <div className="space-y-3 border-t border-noir-700 pt-5">
        <h3 className="text-sm font-medium text-pearl-200">{t`Sources`}</h3>
        {sources.data?.items.map((source) => {
          if (source.bundled) return null;
          const sourceName = source.name;
          return (
            <div
              key={source.id}
              className="flex flex-wrap items-center justify-between gap-3 text-sm"
            >
              <div className="min-w-0 flex-1">
                <p className="break-words font-medium text-pearl-200">
                  {source.name}
                  {source.private && <PrivatePluginBadge />}
                </p>
                <p
                  className="mt-1 text-xs text-pearl-400"
                  role={
                    source.id === failedSource || missingSources.has(source.id)
                      ? 'status'
                      : undefined
                  }
                >
                  {source.id === failedSource
                    ? source.official || source.private
                      ? t`${sourceName} could not be reached. Try again later; installed plugins remain available.`
                      : t`${sourceName} could not be reached. Disable this source to load the remaining catalog.`
                    : missingSources.has(source.id)
                      ? t`${sourceName} could not be reached, so its plugins are not listed.`
                      : source.private
                        ? t`Managed by server configuration`
                        : source.official
                          ? t`Required · always enabled`
                          : source.enabled
                            ? catalog.isSuccess
                              ? t`Available`
                              : t`Enabled · catalog not checked`
                            : t`Disabled`}
                </p>
              </div>
              {!source.official && !source.private && (
                <label className="flex min-h-11 items-center gap-2 text-xs text-pearl-400">
                  <input
                    type="checkbox"
                    aria-label={t`Enable ${sourceName}`}
                    checked={source.enabled}
                    disabled={mutation.isPending}
                    onChange={(event) =>
                      mutation.mutate(() => setPluginSourceEnabled(source.id, event.target.checked))
                    }
                    className="h-4 w-4 accent-crimson-600"
                  />
                  {t`Enabled`}
                </label>
              )}
              {!source.official && !source.private && (
                <button
                  className={actionClass}
                  disabled={mutation.isPending}
                  onClick={() => mutation.mutate(() => deletePluginSource(source.id))}
                  aria-label={t`Remove ${sourceName}`}
                >
                  {t`Remove`}
                </button>
              )}
            </div>
          );
        })}
        <details className="group">
          <summary className="flex min-h-11 w-fit cursor-pointer list-none items-center gap-2 rounded-sm text-sm text-pearl-300 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 [&::-webkit-details-marker]:hidden">
            {t`Add a plugin source`}
            <ChevronDownIcon
              className="h-4 w-4 transition-transform group-open:rotate-180 motion-reduced:transition-none"
              aria-hidden="true"
            />
          </summary>
          <form
            noValidate
            onSubmit={(event) => {
              event.preventDefault();
              try {
                const parsed = new URL(url);
                if (
                  parsed.protocol !== 'https:' ||
                  parsed.username ||
                  parsed.password ||
                  !name.trim()
                )
                  throw new Error();
                setValidation('');
                mutation.mutate(() => createPluginSource(name.trim(), url.trim()), {
                  onSuccess: () => {
                    setName('');
                    setUrl('');
                  },
                });
              } catch {
                setValidation(t`Use a public HTTPS URL for a valid plugin index.`);
              }
            }}
            className="grid gap-3 py-3 sm:grid-cols-2"
          >
            <label className="min-w-0 space-y-1 text-sm">
              {t`Source name`}
              <input
                className="block min-h-11 w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                value={name}
                onChange={(event) => setName(event.target.value)}
                maxLength={160}
              />
            </label>
            <label className="min-w-0 space-y-1 text-sm">
              {t`Source URL`}
              <input
                type="url"
                className="block min-h-11 w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                value={url}
                onChange={(event) => setUrl(event.target.value)}
              />
            </label>
            <button
              className={`${actionClass} sm:col-span-2 sm:justify-self-start`}
              disabled={mutation.isPending}
            >
              {t`Add source`}
            </button>
            {validation && <AdminErrorNotice summary={validation} />}
          </form>
        </details>
      </div>
      <ModalDialogShell
        isOpen={Boolean(recovery)}
        title={t`Abort unfinished invocation`}
        closeLabel={t`Cancel`}
        closeDisabled={mutation.isPending}
        onClose={() => {
          if (!mutation.isPending) setRecovery(null);
        }}
      >
        <div className={dialogBodyClass}>
          <p>{t`This stops recovery of the unfinished invocation. Existing plugin data and broker changes are kept, and some work may be incomplete. The plugin stays disabled. Enabling it later can retry queued work.`}</p>
          <label className="flex items-start gap-2">
            <input
              type="checkbox"
              checked={acknowledgedEffects}
              disabled={mutation.isPending}
              onChange={(event) => setAcknowledgedEffects(event.target.checked)}
            />
            {t`I acknowledge that effects are preserved and work may be incomplete.`}
          </label>
          <button
            className={actionClass}
            disabled={!acknowledgedEffects || mutation.isPending}
            onClick={() => {
              if (!recovery) return;
              mutation.mutate(() => abortPluginInvocation(recovery), {
                onSettled: () => {
                  setRecovery(null);
                  setAcknowledgedEffects(false);
                  void installed.refetch();
                },
              });
            }}
          >
            {t`Abort and keep effects`}
          </button>
        </div>
      </ModalDialogShell>
      <ModalDialogShell
        isOpen={Boolean(eventGapResolution)}
        title={t`Resolve event delivery gap`}
        closeLabel={t`Cancel`}
        closeDisabled={mutation.isPending}
        onClose={() => {
          if (!mutation.isPending) setEventGapResolution(null);
        }}
      >
        <div className={dialogBodyClass}>
          <p>{t`This plugin stopped receiving events when its queue reached a retention limit. Resolving the gap permanently discards its pending and failed event files. Events skipped during the gap cannot be replayed. Other plugins are unaffected.`}</p>
          {eventGapResolution?.eventQueueGap && (
            <p className="text-xs text-pearl-400">
              {t`Retained at quarantine: ${eventGapResolution.eventQueueGap.pendingCount} pending, ${eventGapResolution.eventQueueGap.deadCount} failed.`}
            </p>
          )}
          <label className="flex items-start gap-2">
            <input
              type="checkbox"
              checked={acknowledgedEventLoss}
              disabled={mutation.isPending}
              onChange={(event) => setAcknowledgedEventLoss(event.target.checked)}
            />
            {t`I acknowledge that these events will be discarded and missing events cannot be recovered.`}
          </label>
          <button
            className={actionClass}
            disabled={!acknowledgedEventLoss || mutation.isPending}
            onClick={() => {
              if (!eventGapResolution) return;
              mutation.mutate(() => resolvePluginEventGap(eventGapResolution), {
                onSettled: () => {
                  setEventGapResolution(null);
                  setAcknowledgedEventLoss(false);
                  void installed.refetch();
                },
              });
            }}
          >
            {t`Discard queued events and resume delivery`}
          </button>
        </div>
      </ModalDialogShell>
      <ModalDialogShell
        isOpen={Boolean(downgrade)}
        title={t`Confirm downgrade`}
        closeLabel={t`Cancel downgrade`}
        onClose={() => {
          if (!mutation.isPending) setDowngrade(null);
        }}
        closeDisabled={mutation.isPending}
      >
        <div className={dialogBodyClass}>
          {downgrade && (
            <>
              <p>{downgradeLabel(downgrade.plugin.installedVersion ?? '', downgrade.version)}</p>
              <button
                className={actionClass}
                disabled={mutation.isPending}
                onClick={() => stage(downgrade.plugin, downgrade.version)}
              >
                {t`Install older version`}
              </button>
            </>
          )}
          {mutation.error && <AdminErrorNotice summary={pluginErrorMessage(mutation.error)} />}
        </div>
      </ModalDialogShell>
      <ModalDialogShell
        isOpen={Boolean(review)}
        title={t`Review plugin permissions`}
        closeLabel={t`Review later`}
        onClose={() => {
          if (!mutation.isPending) setReview(null);
        }}
        closeDisabled={mutation.isPending}
      >
        {review && (
          <div className={dialogBodyClass}>
            <p>
              {stagedLabel(
                pluginDisplayName(review.manifest.id, review.manifest.name),
                review.manifest.version
              )}
            </p>
            {!reviewIsClient && (reviewRunning || reviewChanges.length > 0) && (
              <section
                aria-label={reviewRunning ? t`What this update adds` : t`What this plugin asks for`}
                className="space-y-2"
              >
                <h3 className="text-sm font-medium text-pearl-100">
                  {reviewRunning
                    ? t`What this update adds to ${reviewRunning.manifest.version}`
                    : t`What this plugin asks for`}
                </h3>
                <ul className="space-y-2">
                  {reviewChanges.map((change) => (
                    <li key={change.label} className="rounded-md border border-noir-700 px-3 py-2">
                      <span className="block font-medium text-pearl-200">{change.label}</span>
                      {reviewRunning ? (
                        <>
                          <span className="block break-words text-xs text-pearl-400">
                            {change.before.length > 0 ? change.before.join(', ') : t`none`}
                            {' → '}
                            {change.after.join(', ')}
                          </span>
                          <span className="block break-words text-xs text-crimson-300">
                            {change.raised
                              ? t`Raises it to ${change.after.join(', ')}`
                              : t`Adds ${change.added.join(', ')}`}
                          </span>
                        </>
                      ) : (
                        <span className="block break-words text-xs text-pearl-400">
                          {change.after.join(', ')}
                        </span>
                      )}
                    </li>
                  ))}
                </ul>
              </section>
            )}
            {reviewIsClient && (
              <p>
                {t`This is an official browser app for signed-in users, with a verified signature. It runs no code on the server and gets no plugin permissions. Like Velvet's own pages, it works with the account of the person who opens it and can read and change everything that person can. If an administrator opens it, that includes administration.`}
              </p>
            )}
            {!reviewIsClient && reviewStorage && (
              <p role="alert" className="font-medium text-crimson-300">
                {t`This plugin may store up to ${reviewStorage} on this server. Make sure the data volume has room for it before you approve.`}
              </p>
            )}
            {!reviewIsClient && review.manifest.sensitiveData && (
              <p>
                {t`This plugin handles sensitive data. Review its privacy, retention, export and erasure behavior before activation.`}
              </p>
            )}
            {!reviewIsClient && (
              <ul>
                {review.manifest.permissions
                  .filter(
                    (permission) =>
                      review.manifest.id !== USER_DATA_PLUGIN_ID ||
                      permission !== USER_DATA_STORE_PERMISSION
                  )
                  .map((permission) => (
                    <li key={permission}>{permission}</li>
                  ))}
              </ul>
            )}
            {!reviewIsClient && review.manifest.id === USER_DATA_PLUGIN_ID && (
              <label className="flex min-h-11 items-start gap-3">
                <input
                  type="checkbox"
                  className="mt-1 h-4 w-4 shrink-0 accent-crimson-600"
                  checked={serverStorage}
                  onChange={(event) => {
                    setApproved(false);
                    setServerStorage(event.target.checked);
                  }}
                />
                <span>
                  {t`Store user data on this server. I understand that each user must opt in. Synced history, favorites, resume positions, settings and playlists are encrypted. Anyone who controls the running server could still read them. The host must configure VELVET_USER_DATA_KEY. Revoking storage keeps the records and clears all user opt-ins. Users can erase their copy only while server storage is available.`}
                </span>
              </label>
            )}
            <label className="flex min-h-11 items-start gap-3">
              <input
                type="checkbox"
                className="mt-1 h-4 w-4 shrink-0 accent-crimson-600"
                checked={approved}
                onChange={(event) => setApproved(event.target.checked)}
              />
              {reviewIsClient
                ? t`I approve this app.`
                : t`I approve the selected permissions and data handling.`}
            </label>
            <button
              className={actionClass}
              disabled={!approved || mutation.isPending}
              onClick={() =>
                mutation.mutate(() => reviewPlugin(review, serverStorage), {
                  onSuccess: () => setReview(null),
                  onError: () => {
                    void installed.refetch();
                  },
                })
              }
            >
              {t`Approve and activate`}
            </button>
            {mutation.error && <AdminErrorNotice summary={pluginErrorMessage(mutation.error)} />}
          </div>
        )}
      </ModalDialogShell>
      <ModalDialogShell
        isOpen={uploadOpen}
        title={t`Install from file`}
        closeLabel={t`Cancel upload`}
        onClose={() => {
          if (!mutation.isPending) setUploadOpen(false);
        }}
        closeDisabled={mutation.isPending}
      >
        <div className={dialogBodyClass}>
          <p>
            {t`This package isn't from a listed source. Only upload a package you trust. Installation still requires permission review before it can run.`}
          </p>
          <label className="block">
            {t`Plugin package`}
            <input
              type="file"
              className="mt-2 block min-h-11 w-full min-w-0 rounded-md text-sm file:me-3 file:min-h-11 file:rounded-md file:border file:border-noir-600 file:bg-noir-800 file:px-3 file:text-pearl-100"
              accept=".vpkg,.json,application/json"
              onChange={(event) => setFile(event.target.files?.[0] ?? null)}
            />
          </label>
          <button
            className={actionClass}
            disabled={!file || mutation.isPending}
            onClick={() =>
              mutation.mutate(
                async () => {
                  if (!file || file.size > 90 * 1024 * 1024) throw new Error('Package too large');
                  const envelope = JSON.parse(await file.text()) as ExtensionPackageEnvelope;
                  if (
                    !envelope?.manifest?.id ||
                    typeof envelope.executable !== 'string' ||
                    typeof envelope.digest !== 'string'
                  )
                    throw new Error('Invalid package');
                  return stagePluginFile(
                    envelope,
                    Boolean(
                      installed.data?.items.some(
                        (item) => item.manifest.id === envelope.manifest.id
                      )
                    )
                  );
                },
                {
                  onSuccess: (result) => {
                    setUploadOpen(false);
                    setApproved(false);
                    setServerStorage(reviewedServerStorage(result as ExtensionInstallation));
                    setReview(result as ExtensionInstallation);
                  },
                }
              )
            }
          >
            {t`Confirm and upload`}
          </button>
          {mutation.error && <AdminErrorNotice summary={pluginErrorMessage(mutation.error)} />}
        </div>
      </ModalDialogShell>
    </section>
  );
};
export default PluginsAdmin;
