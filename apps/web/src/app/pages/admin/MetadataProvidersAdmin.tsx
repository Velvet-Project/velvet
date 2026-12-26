import React, { useEffect, useMemo, useState } from 'react';
import { createPortal } from 'react-dom';
import { useQueries, useQuery } from '@tanstack/react-query';
import {
  ArrowPathIcon,
  CheckCircleIcon,
  ChevronDownIcon,
  ExclamationTriangleIcon,
  EyeIcon,
  EyeSlashIcon,
  PencilSquareIcon,
  XMarkIcon,
} from '@heroicons/react/24/outline';
import { Trans } from '@lingui/react/macro';
import { plural, t } from '@lingui/core/macro';

import { getFormattingLocale } from '../../../i18n/formattingLocale';
import { useFocusTrap } from '../../../hooks/useFocusTrap';
import {
  isMetadataCredentialRejected,
  isMetadataPluginUnavailable,
  isMetadataProviderUnreachable,
  metadataProviderPluginNeed,
  type MetadataProvider,
  type MetadataProviderPluginNeed,
  type MetadataProviderPreset,
  type MetadataProviderSetupInput,
} from '../../../platform/admin/metadataApi';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  approveMetadataProviderHostsMutation,
  clearMetadataProviderHoldMutation,
  metadataProviderCredentialQuery,
  metadataProvidersQuery,
  isFilmOnlyProvider,
  searchExistingScenesMutation,
  setupMetadataProviderMutation,
  testMetadataProviderSetupMutation,
  testSavedMetadataProviderMutation,
} from '../../../platform/admin/metadataQueries';
import { availablePluginsQuery } from '../../../platform/admin/pluginSourcesQueries';
import { useMultipleLibraries } from '../../../platform/admin/useMultipleLibraries';
import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';
import MetadataLookupBacklog, { ConnectionStatus } from './MetadataLookupBacklog';
import PluginConnectionSetup from './PluginConnectionSetup';

/**
 * The presets the setup form offers. sceneDiscovery marks a preset whose provider declares scene
 * discovery, so connecting it asks whether to search existing scenes; once connected, the server
 * reports it on the provider itself.
 */
const PROVIDER_SETUP = {
  stashdb: { endpoint: 'https://stashdb.org/graphql', sceneDiscovery: true },
  theporndb: { endpoint: 'https://theporndb.net/graphql', sceneDiscovery: true },
  fansdb: { endpoint: 'https://fansdb.cc/graphql', sceneDiscovery: true },
  tmdb: { endpoint: 'https://api.themoviedb.org/3', sceneDiscovery: true },
  timestamp_trade: { endpoint: 'https://timestamp.trade', sceneDiscovery: false },
  babepedia: { endpoint: 'https://www.babepedia.com', sceneDiscovery: false },
  boobpedia: { endpoint: 'https://www.boobpedia.com', sceneDiscovery: false },
  javdb: { endpoint: 'https://javdb.com', sceneDiscovery: false },
} as const;

// StashDB and FansDB share an adapter but remain distinct services.
const presetPlugin = (key: MetadataProviderPreset) =>
  key === 'stashdb' || key === 'fansdb'
    ? undefined
    : `app.velvetproject.metadata.${key.replace('_', '-')}`;

const localTMDB = (provider: MetadataProvider) =>
  provider.key.startsWith('plugin-') && provider.pluginId === presetPlugin('tmdb');

const PROVIDER_NAMES: Record<MetadataProviderPreset, string> = {
  stashdb: 'StashDB',
  theporndb: 'ThePornDB',
  fansdb: 'FansDB',
  tmdb: 'TMDB',
  timestamp_trade: 'timestamp.trade',
  babepedia: 'Babepedia',
  boobpedia: 'Boobpedia',
  javdb: 'JavDB',
};

/** TMDB's API settings page, where both its API Key and its API Read Access Token are shown. */
const TMDB_API_SETTINGS_URL = 'https://www.themoviedb.org/settings/api';

/**
 * The specific explanation of a failed credential test or save, or null where the generic one
 * applies: a provider Core could not reach (any provider, by its name), and a TMDB key or token
 * TMDB refused. TMDB accepts either kind; Core sends each the way TMDB expects it.
 */
const credentialErrorMessage = (
  provider: MetadataProviderPreset,
  providerName: string,
  error: unknown
): string | null => {
  if (isMetadataProviderUnreachable(error))
    return t`Couldn't reach ${providerName}. Check the endpoint and the server's network, then try again.`;
  if (provider !== 'tmdb') return null;
  if (isMetadataCredentialRejected(error))
    return t`TMDB rejected this key or token. Check it's current and hasn't been revoked.`;
  return null;
};

/** Makes the app behind a portal dialog inert and stops it scrolling while the dialog is open. */
const useModalBackdrop = () => {
  useEffect(() => {
    const appRoot = document.getElementById('root') as (HTMLElement & { inert: boolean }) | null;
    const wasInert = appRoot?.inert ?? false;
    const previousOverflow = document.body.style.overflow;
    if (appRoot) appRoot.inert = true;
    document.body.style.overflow = 'hidden';
    return () => {
      if (appRoot) appRoot.inert = wasInert;
      document.body.style.overflow = previousOverflow;
    };
  }, []);
};

/** Presets that need no API key. Babepedia and Boobpedia still import images. */
const keylessPreset = (provider: MetadataProviderPreset): boolean =>
  provider === 'timestamp_trade' ||
  provider === 'babepedia' ||
  provider === 'boobpedia' ||
  provider === 'javdb';

const setupImages = (provider: MetadataProviderPreset, includeImages: boolean): boolean =>
  provider === 'babepedia' || provider === 'boobpedia'
    ? true
    : provider === 'javdb'
      ? includeImages
      : !keylessPreset(provider) && (provider === 'tmdb' || includeImages);

/** The source ID of the plugins shipped with Velvet. */
const BUNDLED_PLUGIN_SOURCE = 'bundled';

const pluginNeedMessage = (need: MetadataProviderPluginNeed, bundled: boolean): string => {
  switch (need.state) {
    case 'not_installed':
      return bundled
        ? t`Needs plugin ${need.pluginId}, which ships with Velvet: install it from Plugins.`
        : t`Needs plugin ${need.pluginId}: install it from Plugins.`;
    case 'disabled':
      return t`Needs plugin ${need.pluginId}: enable it in Plugins.`;
    case 'incompatible':
      return t`Needs plugin ${need.pluginId}: the installed version cannot fetch metadata. Upgrade it in Plugins.`;
  }
};

type HeldSceneCoversFix = NonNullable<
  NonNullable<MetadataProvider['plugin']>['heldSceneCoversFix']
>;

/**
 * The scenes a provider holds while its plugin is not ready, and the exact
 * fix for the plugin's state. Turning the provider off always
 * releases them.
 */
const heldSceneCoversText = (name: string, held: number, fix: HeldSceneCoversFix): string => {
  const holds = plural(held, {
    one: `${name} holds # scene cover until its plugin is ready.`,
    other: `${name} holds # scene covers until its plugin is ready.`,
  });
  switch (fix.code) {
    case 'reinstall_plugin_or_turn_off_provider':
      return `${holds} ${t`Reinstall the plugin, or turn ${name} off to release them.`}`;
    case 'enable_plugin':
      return `${holds} ${t`Enable the plugin. Turning ${name} off also releases them.`}`;
    case 'grant_http_fetch_or_update_plugin':
      return `${holds} ${t`Grant the plugin http.fetch, or update or replace it. Turning ${name} off also releases them.`}`;
    default:
      return fix.message;
  }
};

const hostGrantText = (
  grant: MetadataProvider['hostGrants'][number],
  shared: boolean,
  partiallyApproved: boolean
): string => {
  const role =
    grant.role === 'endpoint'
      ? t`Endpoint · receives the API key`
      : t`Images · never receives the API key`;
  if (partiallyApproved) return t`${role} · partially approved`;
  if (!grant.approved) return t`${role} · not approved`;
  if (shared) return t`${role} · approved`;
  const approver = grant.approvedBy ?? '';
  return t`${role} · approved by ${approver}`;
};

const grantActionLabel = (
  grant: MetadataProvider['hostGrants'][number],
  libraryName: string | undefined
): string => {
  if (libraryName === undefined)
    return grant.approved ? t`Revoke ${grant.host}` : t`Approve ${grant.host}`;
  const host = grant.host;
  return grant.approved
    ? t`Revoke ${host} for ${libraryName}`
    : t`Approve ${host} for ${libraryName}`;
};

/**
 * The hosts a plugin-backed provider's plugin may reach beyond its own manifest: the provider's
 * endpoint host and image hosts. Each is a grant an administrator approves or revokes; a changed
 * endpoint host shows as not approved until approved again. Grants belong to one library's
 * provider row. Shared preset connections aggregate their grants and apply explicit changes to
 * every matching library binding; custom library-specific providers retain their own controls.
 */
const ProviderHostGrants: React.FC<{
  providers: MetadataProvider[];
  libraryName?: string;
  disabled: boolean;
}> = ({ providers, libraryName, disabled }) => {
  const approve = useAdminMutation(approveMetadataProviderHostsMutation);
  const allGrants = providers.flatMap((provider) => provider.hostGrants);
  const grants = [
    ...new Map(allGrants.map((grant) => [`${grant.role}:${grant.host}`, grant])).values(),
  ].map((grant) => {
    const bindings = allGrants.filter(
      (candidate) => candidate.host === grant.host && candidate.role === grant.role
    );
    const approved = bindings.every((candidate) => candidate.approved);
    return {
      ...grant,
      approved,
      partiallyApproved: !approved && bindings.some((candidate) => candidate.approved),
    };
  });
  const toggle = (host: string, grant: boolean) => {
    approve.mutate(
      providers
        .filter((provider) =>
          provider.hostGrants.some(
            (candidate) => candidate.host === host && candidate.approved !== grant
          )
        )
        .map((provider) => {
          const approved = provider.hostGrants
            .filter((candidate) => candidate.approved)
            .map((candidate) => candidate.host);
          return {
            libraryId: provider.libraryId,
            providerId: provider.id,
            hosts: [
              ...new Set(grant ? [...approved, host] : approved.filter((value) => value !== host)),
            ],
          };
        })
    );
  };
  return (
    <div className="mt-2">
      <ul aria-label={t`Hosts the plugin may reach`} className="grid gap-1.5">
        {grants.map((grant) => (
          <li
            key={`${grant.role}:${grant.host}`}
            className="flex flex-wrap items-center justify-between gap-2 text-xs"
          >
            <span className="min-w-0">
              <span className="font-medium text-pearl-200">{grant.host}</span>{' '}
              <span className={grant.approved ? 'text-pearl-500' : 'text-amber-200'}>
                {hostGrantText(grant, providers.length > 1, grant.partiallyApproved)}
              </span>
            </span>
            <div className="flex max-w-full flex-wrap gap-2">
              <button
                type="button"
                disabled={approve.isPending || disabled}
                aria-label={grantActionLabel(grant, libraryName)}
                onClick={() => toggle(grant.host, !grant.approved)}
                className="min-h-[44px] rounded-md border border-noir-600 px-3 text-xs text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
              >
                {grant.approved ? <Trans>Revoke</Trans> : <Trans>Approve</Trans>}
              </button>
              {grant.partiallyApproved && (
                <button
                  type="button"
                  disabled={approve.isPending || disabled}
                  aria-label={grantActionLabel({ ...grant, approved: true }, libraryName)}
                  onClick={() => toggle(grant.host, false)}
                  className="min-h-[44px] rounded-md border border-noir-600 px-3 text-xs text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
                >
                  <Trans>Revoke</Trans>
                </button>
              )}
            </div>
          </li>
        ))}
      </ul>
      {approve.error ? (
        <p role="alert" className="mt-1 text-xs text-crimson-200">
          {providers.length > 1 ? (
            <Trans>
              The host approval could not be saved for every library. Check the status and try
              again.
            </Trans>
          ) : (
            <Trans>The host approval could not be saved.</Trans>
          )}
        </p>
      ) : null}
    </div>
  );
};

/**
 * The Provider Hold in force on a connection: the provider asked Velvet to wait, so no request is
 * sent before it ends. A shared connection is held per library binding, so it is held until the
 * latest binding's hold ends, and resuming clears every held binding.
 */
const activeProviderHold = (
  providers: MetadataProvider[],
  now: number
): { until: string; held: MetadataProvider[] } | null => {
  const held = providers.filter(
    (provider) => provider.holdUntil && Date.parse(provider.holdUntil) > now
  );
  if (!held.length) return null;
  const until = held
    .map((provider) => provider.holdUntil as string)
    .reduce((latest, value) => (Date.parse(value) > Date.parse(latest) ? value : latest));
  return { until, held };
};

const formatHoldEnd = (value: string): string =>
  new Intl.DateTimeFormat(getFormattingLocale(), {
    dateStyle: 'medium',
    timeStyle: 'short',
  }).format(new Date(value));

const ProviderHoldStatus: React.FC<{
  providers: MetadataProvider[];
  name: string;
  disabled: boolean;
}> = ({ providers, name, disabled }) => {
  const clear = useAdminMutation(clearMetadataProviderHoldMutation);
  const hold = activeProviderHold(providers, Date.now());
  if (!hold) return null;
  const until = formatHoldEnd(hold.until);
  return (
    <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1">
      <p className="text-xs text-amber-200">
        <Trans>
          Paused until <time dateTime={hold.until}>{until}</time>. The service asked Velvet to wait.
        </Trans>
      </p>
      <button
        type="button"
        aria-label={t`Resume ${name} now`}
        disabled={clear.isPending || disabled}
        onClick={() =>
          clear.mutate(
            hold.held.map((provider) => ({
              libraryId: provider.libraryId,
              providerId: provider.id,
            }))
          )
        }
        className="min-h-[44px] rounded-md border border-noir-600 px-3 text-xs text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
      >
        {clear.isPending ? t`Resuming…` : t`Resume now`}
      </button>
      {clear.error ? (
        <p role="alert" className="basis-full text-xs text-crimson-200">
          <Trans>The provider could not be resumed. Try again.</Trans>
        </p>
      ) : null}
    </div>
  );
};

/**
 * Search existing scenes: queues the connection's search of each library's existing scenes. Only
 * bindings that declare scene discovery and are enabled with outbound access can search, so the
 * action is offered only when at least one can.
 */
const ProviderSearchExistingScenes: React.FC<{
  providers: MetadataProvider[];
  name: string;
  disabled: boolean;
}> = ({ providers, name, disabled }) => {
  const [confirming, setConfirming] = useState(false);
  const search = useAdminMutation(searchExistingScenesMutation);
  const eligible = providers.filter(
    (provider) => provider.sceneDiscovery && provider.enabled && provider.outboundEnabled
  );
  if (!eligible.length) return null;
  const films = eligible.every(isFilmOnlyProvider);
  return (
    <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1">
      <button
        type="button"
        aria-label={
          films ? t`Search existing films with ${name}` : t`Search existing scenes with ${name}`
        }
        disabled={search.isPending || disabled}
        onClick={() => setConfirming(true)}
        className="min-h-[44px] rounded-md border border-noir-600 px-3 text-xs text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
      >
        {search.isPending
          ? t`Queuing search…`
          : films
            ? t`Search existing films`
            : t`Search existing scenes`}
      </button>
      {confirming && (
        <SearchExistingScenesDialog
          films={films}
          providerName={name}
          connected
          onCancel={() => setConfirming(false)}
          onAnswer={(yes) => {
            setConfirming(false);
            if (yes && !disabled && !search.isPending)
              search.mutate(eligible.map(({ libraryId, id }) => ({ libraryId, providerId: id })));
          }}
        />
      )}
      {search.isSuccess ? (
        <p role="status" className="text-xs text-pearl-400">
          {search.data
            ? t`Search queued`
            : films
              ? t`No films to search yet`
              : t`No scenes to search yet`}
        </p>
      ) : null}
      {search.error ? (
        <p role="alert" className="basis-full text-xs text-crimson-200">
          <Trans>The search could not be queued. Try again.</Trans>
        </p>
      ) : null}
    </div>
  );
};

/**
 * Asked when an administrator connects a provider that declares scene discovery: search the
 * library's existing scenes now, or leave them to future scans. Canceling saves nothing.
 */
const SearchExistingScenesDialog: React.FC<{
  films: boolean;
  providerName: string;
  connected?: boolean;
  onAnswer: (searchExisting: boolean) => void;
  onCancel: () => void;
}> = ({ films, providerName, connected, onAnswer, onCancel }) => {
  const { containerRef } = useFocusTrap(true, onCancel);
  const multipleLibraries = useMultipleLibraries();
  useModalBackdrop();
  return createPortal(
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-noir-950/90 p-3 sm:p-6">
      <div
        ref={containerRef}
        role="dialog"
        aria-modal="true"
        aria-labelledby="search-existing-scenes-heading"
        aria-describedby="search-existing-scenes-description"
        className="w-full max-w-md rounded-lg bg-noir-850 p-4 shadow-[0_20px_70px_rgba(0,0,0,0.55)] sm:p-5"
      >
        <h2 id="search-existing-scenes-heading" className="text-lg font-semibold text-pearl-50">
          {films ? t`Search existing films?` : t`Search existing scenes?`}
        </h2>
        <div
          id="search-existing-scenes-description"
          className="mt-2 grid gap-2 text-sm text-pearl-300"
        >
          {connected ? (
            <p>
              {!multipleLibraries
                ? films
                  ? t`Queue a metadata search with ${providerName} for unmatched films. This can send many requests.`
                  : t`Queue a metadata search with ${providerName} for unmatched scenes. This can send many requests.`
                : films
                  ? t`Queue a metadata search with ${providerName} for unmatched films in all enabled libraries using this provider. This can send many requests.`
                  : t`Queue a metadata search with ${providerName} for unmatched scenes in all enabled libraries using this provider. This can send many requests.`}
            </p>
          ) : films ? (
            <p>{t`${providerName} searches films only. Search unmatched films now or wait for future scans.`}</p>
          ) : (
            <>
              <p>
                <Trans>
                  {providerName} can search your existing scenes for matches now, or leave it to
                  future scans.
                </Trans>
              </p>
              <p className="text-xs text-pearl-500">
                {multipleLibraries ? (
                  <Trans>
                    New scenes are searched as they are scanned either way. Searching now sends a
                    request for each unmatched scene in every library. You can start it later from
                    the provider.
                  </Trans>
                ) : (
                  <Trans>
                    New scenes are searched as they are scanned either way. Searching now sends a
                    request for each unmatched scene. You can start it later from the provider.
                  </Trans>
                )}
              </p>
            </>
          )}
        </div>
        <div className="mt-5 flex flex-wrap items-center gap-2">
          {!connected && (
            <button
              type="button"
              onClick={() => onAnswer(false)}
              className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800"
            >
              <Trans>Leave it to future scans</Trans>
            </button>
          )}
          <button
            type="button"
            onClick={() => onAnswer(true)}
            className="min-h-[44px] rounded-md bg-crimson-700 px-4 text-sm font-medium text-white hover:bg-crimson-600"
          >
            {films ? t`Search existing films now` : t`Search existing scenes now`}
          </button>
          <button
            type="button"
            onClick={onCancel}
            className="min-h-[44px] rounded-md px-4 text-sm text-pearl-400 hover:bg-noir-800 hover:text-pearl-100"
          >
            <Trans>Cancel</Trans>
          </button>
        </div>
      </div>
    </div>,
    document.body
  );
};

const ProviderConnectionDetails: React.FC<{
  providers: MetadataProvider[];
  libraryName?: string;
  disabled: boolean;
}> = ({ providers, libraryName, disabled }) => (
  <details className="mt-4 border-t border-noir-700 pt-3">
    <summary className="flex min-h-[44px] cursor-pointer items-center gap-2 rounded-md text-sm text-pearl-300 focus-visible:outline focus-visible:outline-2 focus-visible:outline-crimson-400">
      <Trans>Connection details</Trans>
      <ChevronDownIcon className="h-4 w-4" aria-hidden="true" />
    </summary>
    <ProviderHostGrants providers={providers} libraryName={libraryName} disabled={disabled} />
  </details>
);

const ProviderConnectionActions: React.FC<{
  provider: MetadataProvider;
  libraryName?: string;
  disabled: boolean;
  onEdit: () => void;
}> = ({ provider, libraryName, disabled, onEdit }) => {
  const test = useAdminMutation(testSavedMetadataProviderMutation);
  const preset = localTMDB(provider) ? 'tmdb' : (provider.key as MetadataProviderPreset);
  const publicPull = keylessPreset(preset);
  const providerName = provider.name;
  return (
    <div className="flex shrink-0 flex-wrap items-center gap-1 max-sm:basis-full sm:max-w-xs sm:justify-end">
      <button
        type="button"
        aria-label={t`Test ${providerName}`}
        disabled={test.isPending || disabled}
        onClick={() =>
          test.mutate({
            libraryId: provider.libraryId,
            providerId: provider.id,
            keyless: publicPull,
            input: {
              provider: preset,
              endpoint: provider.endpoint,
              acceptTerms: preset === 'tmdb',
              includeImages: provider.autoGalleryPull,
              includeFingerprints: provider.includeFingerprints,
            },
          })
        }
        className="inline-flex min-h-[44px] items-center gap-2 rounded-md px-3 text-sm text-pearl-300 hover:bg-noir-800 hover:text-pearl-100 focus-visible:outline focus-visible:outline-2 focus-visible:outline-crimson-400 disabled:opacity-50"
      >
        {test.isSuccess ? (
          <CheckCircleIcon className="h-4 w-4 text-emerald-300" aria-hidden="true" />
        ) : test.isError ? (
          <ExclamationTriangleIcon className="h-4 w-4 text-amber-300" aria-hidden="true" />
        ) : (
          <ArrowPathIcon
            className={`h-4 w-4 ${test.isPending ? 'motion-allowed:animate-spin' : ''}`}
            aria-hidden="true"
          />
        )}
        {test.isPending ? t`Testing…` : t`Test`}
      </button>
      <button
        type="button"
        aria-label={editLabel(provider, libraryName)}
        onClick={onEdit}
        className="inline-flex min-h-[44px] items-center gap-2 rounded-md px-3 text-sm text-pearl-300 hover:bg-noir-800 hover:text-pearl-100 focus-visible:outline focus-visible:outline-2 focus-visible:outline-crimson-400"
      >
        <PencilSquareIcon className="h-4 w-4" aria-hidden="true" />
        <Trans>Edit</Trans>
      </button>
      {test.isSuccess ? (
        <p role="status" className="basis-full px-3 text-xs text-emerald-300 sm:text-end">
          {publicPull ? t`Plugin ready` : t`Connection works`}
        </p>
      ) : null}
      {test.isError ? (
        <p role="alert" className="basis-full px-3 text-xs text-crimson-200 sm:text-end">
          {credentialErrorMessage(preset, providerName, test.error) ?? (
            <Trans>Connection test failed. Check the settings in Edit.</Trans>
          )}
        </p>
      ) : null}
    </div>
  );
};

interface APIKeyFieldProps {
  id: string;
  provider: MetadataProviderPreset;
  value: string;
  /** Starts false in every form; only the eye toggle shows the value. */
  visible: boolean;
  disabled?: boolean;
  onChange: (value: string) => void;
  onToggle: () => void;
}

/**
 * The credential field. TMDB asks for its API Key or API Read Access Token by name, either of which
 * works, and links to TMDB's API settings where both are shown.
 */
const APIKeyField: React.FC<APIKeyFieldProps> = ({
  id,
  provider,
  value,
  visible,
  disabled,
  onChange,
  onToggle,
}) => {
  const tmdb = provider === 'tmdb';
  const hintId = `${id}-hint`;
  const describedBy = tmdb ? hintId : undefined;
  const settingsLinkText = t`TMDB's API settings`;
  // The visible text plus where it opens, so the spoken name still contains what is shown.
  const settingsLinkName = t`TMDB's API settings (opens in a new tab)`;
  const toggleLabel = tmdb
    ? visible
      ? t`Hide API Key or API Read Access Token`
      : t`Show API Key or API Read Access Token`
    : visible
      ? t`Hide API key`
      : t`Show API key`;
  return (
    <div className="grid gap-1.5 text-sm text-pearl-300">
      <label htmlFor={id}>
        {tmdb ? <Trans>API Key or API Read Access Token</Trans> : <Trans>API key</Trans>}
      </label>
      <div className="relative">
        <input
          id={id}
          name="metadata-provider-token"
          type={visible ? 'text' : 'password'}
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          data-1p-ignore
          data-lpignore="true"
          data-form-type="other"
          value={value}
          disabled={disabled}
          aria-describedby={describedBy}
          onChange={(event) => onChange(event.target.value)}
          className="min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 pe-12 text-sm text-pearl-100 disabled:opacity-55"
        />
        <button
          type="button"
          aria-label={toggleLabel}
          aria-pressed={visible}
          disabled={disabled || !value}
          onClick={onToggle}
          className="absolute inset-y-0 end-0 inline-flex w-11 items-center justify-center rounded-e-md text-pearl-400 hover:text-pearl-100 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-crimson-500 disabled:opacity-45"
        >
          {visible ? (
            <EyeSlashIcon className="h-5 w-5" aria-hidden="true" />
          ) : (
            <EyeIcon className="h-5 w-5" aria-hidden="true" />
          )}
        </button>
      </div>
      {tmdb ? (
        <p id={hintId} className="text-xs text-pearl-500">
          <Trans>
            Either one works. Find both in{' '}
            <a
              href={TMDB_API_SETTINGS_URL}
              target="_blank"
              rel="noopener noreferrer"
              aria-label={settingsLinkName}
              className="text-pearl-300 underline underline-offset-2 hover:text-pearl-100"
            >
              {settingsLinkText}
            </a>
            .
          </Trans>
        </p>
      ) : null}
    </div>
  );
};

interface ProviderFormFieldsProps {
  provider: MetadataProviderPreset;
  apiKey: string;
  endpoint: string;
  visible: boolean;
  disabled?: boolean;
  providerLocked?: boolean;
  available?: MetadataProviderPreset[];
  onProviderChange: (provider: MetadataProviderPreset) => void;
  onAPIKeyChange: (value: string) => void;
  onEndpointChange: (value: string) => void;
  onToggleVisibility: () => void;
}

const ProviderFormFields: React.FC<ProviderFormFieldsProps> = ({
  provider,
  apiKey,
  endpoint,
  visible,
  disabled,
  providerLocked,
  available,
  onProviderChange,
  onAPIKeyChange,
  onEndpointChange,
  onToggleVisibility,
}) => (
  <>
    <label className="grid gap-1.5 text-sm text-pearl-300">
      <Trans>Provider</Trans>
      <select
        value={provider}
        disabled={providerLocked}
        onChange={(event) => onProviderChange(event.target.value as MetadataProviderPreset)}
        className="min-h-[44px] rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100 disabled:opacity-60"
      >
        {Object.entries(PROVIDER_NAMES)
          .filter(([value]) => !available || available.includes(value as MetadataProviderPreset))
          .map(([value, name]) => (
            <option key={value} value={value}>
              {name}
            </option>
          ))}
      </select>
    </label>
    {!keylessPreset(provider) && (
      <APIKeyField
        id={providerLocked ? 'edit-metadata-provider-api-key' : 'metadata-provider-api-key'}
        provider={provider}
        value={apiKey}
        visible={visible}
        disabled={disabled}
        onChange={onAPIKeyChange}
        onToggle={onToggleVisibility}
      />
    )}
    <label className="grid gap-1.5 text-sm text-pearl-300">
      <span>
        <Trans>Endpoint</Trans>{' '}
        <span className="text-pearl-500">
          <Trans>(optional)</Trans>
        </span>
      </span>
      <input
        type="url"
        value={endpoint}
        onChange={(event) => onEndpointChange(event.target.value)}
        className="min-h-[44px] rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
      />
    </label>
  </>
);

interface EditProviderDialogProps {
  libraryId: string;
  provider: MetadataProvider;
  hostProviders: MetadataProvider[];
  /**
   * Every binding saving updates: setup writes the provider's key in every library, whatever the
   * binding's endpoint, adapter or plugin. Null while any library's providers are unknown.
   */
  setupBindings: MetadataProvider[] | null;
  hostControlsDisabled: boolean;
  /** Setup saves the provider in every library, so say so when there is more than one. */
  sharedAcrossLibraries: boolean;
  onClose: () => void;
}

const EditProviderDialog: React.FC<EditProviderDialogProps> = ({
  libraryId,
  provider,
  hostProviders,
  setupBindings,
  hostControlsDisabled,
  sharedAcrossLibraries,
  onClose,
}) => {
  const preset = localTMDB(provider) ? 'tmdb' : (provider.key as MetadataProviderPreset);
  const [apiKey, setAPIKey] = useState('');
  const [endpoint, setEndpoint] = useState(provider.endpoint || PROVIDER_SETUP[preset].endpoint);
  const [isAPIKeyVisible, setIsAPIKeyVisible] = useState(false);
  const [credentialsVerified, setCredentialsVerified] = useState(false);
  const [includeFingerprints, setIncludeFingerprints] = useState(provider.includeFingerprints);
  const [includeImages, setIncludeImages] = useState(provider.autoGalleryPull);
  const { containerRef } = useFocusTrap(true, onClose);
  const credential = useQuery(metadataProviderCredentialQuery(libraryId, provider.id));
  const publicPull = keylessPreset(preset);
  const input: MetadataProviderSetupInput = {
    provider: preset,
    ...(localTMDB(provider) ? { editProviderId: provider.id } : {}),
    apiKey: publicPull ? 'public' : apiKey.trim(),
    endpoint: endpoint.trim(),
    acceptTerms: preset === 'tmdb',
    includeImages: setupImages(preset, includeImages),
    includeFingerprints: !publicPull && preset !== 'tmdb' && includeFingerprints,
    searchExisting: false,
  };
  const testSetup = useAdminMutation(testMetadataProviderSetupMutation, {
    onSuccess: () => setCredentialsVerified(true),
  });
  const saveSetup = useAdminMutation(setupMetadataProviderMutation, { onSuccess: onClose });
  const [isAskingSearchExisting, setIsAskingSearchExisting] = useState(false);
  // Saving re-runs setup, which enables every library's binding of this key, including ones listed
  // as separate connections. When that would turn on a binding that searches for scenes, ask
  // first, as connecting does; ask too while a library's bindings are unknown. A plain credential
  // edit of bindings that are already on asks nothing.
  const savingEnablesDiscovery =
    !localTMDB(provider) &&
    PROVIDER_SETUP[preset].sceneDiscovery &&
    (setupBindings === null ||
      setupBindings.some((binding) => !binding.enabled || !binding.outboundEnabled));

  useEffect(() => {
    if (credential.data) setAPIKey(credential.data);
  }, [credential.data]);

  useModalBackdrop();

  const error = credential.error || testSetup.error || saveSetup.error;

  const editor = createPortal(
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-noir-950/90 p-3 sm:p-6">
      <div
        ref={containerRef}
        role="dialog"
        aria-modal="true"
        aria-labelledby="edit-metadata-provider-heading"
        className="flex max-h-[min(680px,calc(100dvh-24px))] w-full max-w-xl flex-col overflow-hidden rounded-lg bg-noir-850 shadow-[0_20px_70px_rgba(0,0,0,0.55)]"
      >
        <header className="flex items-start justify-between gap-4 border-b border-noir-700 px-4 py-4 sm:px-5">
          <h2 id="edit-metadata-provider-heading" className="text-lg font-semibold text-pearl-50">
            {t`Edit ${provider.name}`}
          </h2>
          <button
            type="button"
            onClick={onClose}
            aria-label={t`Close provider editor`}
            className="flex min-h-[44px] min-w-[44px] items-center justify-center rounded-md text-pearl-400 hover:bg-noir-700 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
          >
            <XMarkIcon className="h-5 w-5" aria-hidden="true" />
          </button>
        </header>

        <form
          onSubmit={(event) => {
            event.preventDefault();
            if ((!publicPull && !apiKey.trim()) || !endpoint.trim()) return;
            if (savingEnablesDiscovery) setIsAskingSearchExisting(true);
            else saveSetup.mutate({ libraryId, input });
          }}
          className="min-h-0 overflow-y-auto p-4 sm:p-5"
        >
          {error ? (
            <p
              role="alert"
              className="mb-4 rounded-md border border-crimson-800 bg-crimson-950/30 px-3 py-2 text-sm text-crimson-200"
            >
              {credential.error ? (
                <Trans>The saved API key could not be loaded.</Trans>
              ) : isMetadataPluginUnavailable(testSetup.error) ? (
                <Trans>This provider needs its plugin. Install and enable it in Plugins.</Trans>
              ) : (
                (credentialErrorMessage(
                  preset,
                  provider.name,
                  testSetup.error || saveSetup.error
                ) ??
                (testSetup.error ? (
                  <Trans>
                    Those credentials were not accepted. Check the API key and endpoint.
                  </Trans>
                ) : (
                  <Trans>The provider could not be saved. Check the settings and try again.</Trans>
                )))
              )}
            </p>
          ) : null}
          <div className="grid gap-4">
            <ProviderFormFields
              provider={preset}
              apiKey={apiKey}
              endpoint={endpoint}
              visible={isAPIKeyVisible}
              disabled={credential.isPending || credential.isError}
              providerLocked
              onProviderChange={() => undefined}
              onAPIKeyChange={(value) => {
                setAPIKey(value);
                setCredentialsVerified(false);
              }}
              onEndpointChange={(value) => {
                setEndpoint(value);
                setCredentialsVerified(false);
              }}
              onToggleVisibility={() => setIsAPIKeyVisible((visible) => !visible)}
            />
            {preset === 'javdb' && (
              <label className="flex min-h-11 items-center gap-2 text-sm text-pearl-300">
                <input
                  type="checkbox"
                  checked={includeImages}
                  onChange={(event) => setIncludeImages(event.target.checked)}
                />
                {t`Import scene covers`}
              </label>
            )}
            {preset !== 'tmdb' && !keylessPreset(preset) ? (
              <>
                <label className="flex items-start gap-2 text-sm leading-5 text-pearl-300">
                  <input
                    type="checkbox"
                    checked={includeFingerprints}
                    onChange={(event) => setIncludeFingerprints(event.target.checked)}
                    className="mt-1"
                  />
                  <span>
                    <Trans>Use local media fingerprints for scene matching</Trans>
                    <span className="mt-1 block text-xs text-pearl-500">
                      <Trans>
                        Sends only compatible hashes and duration to this provider. File paths and
                        media are never sent.
                      </Trans>
                    </span>
                  </span>
                </label>
                <label className="flex items-start gap-2 text-sm leading-5 text-pearl-300">
                  <input
                    type="checkbox"
                    checked={includeImages}
                    onChange={(event) => setIncludeImages(event.target.checked)}
                    className="mt-1"
                  />
                  <span>
                    <Trans>Enrich performer profiles and import provider images</Trans>
                    <span className="mt-1 block text-xs text-pearl-500">
                      <Trans>
                        Downloads provider profile images into Velvet. Existing manually selected
                        portraits are preserved.
                      </Trans>
                    </span>
                  </span>
                </label>
              </>
            ) : null}
            {credential.isPending ? (
              <p role="status" className="text-xs text-pearl-500">
                <Trans>Loading saved API key…</Trans>
              </p>
            ) : null}
          </div>

          {provider.plugin?.providerEndpointHosts &&
          hostProviders.some((binding) => binding.hostGrants.length) ? (
            <ProviderConnectionDetails providers={hostProviders} disabled={hostControlsDisabled} />
          ) : null}
          {sharedAcrossLibraries ? (
            <p className="mt-4 text-xs text-pearl-500">
              <Trans>Saving updates this provider in every library.</Trans>
            </p>
          ) : null}
          <div className="mt-5 flex flex-wrap items-center gap-2">
            <button
              type="button"
              onClick={() => testSetup.mutate({ libraryId, input })}
              disabled={
                (!publicPull && !apiKey.trim()) || testSetup.isPending || credential.isPending
              }
              className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
            >
              {testSetup.isPending
                ? t`Testing…`
                : publicPull
                  ? t`Check plugin`
                  : t`Test credentials`}
            </button>
            <button
              type="submit"
              disabled={
                (!publicPull && !apiKey.trim()) || saveSetup.isPending || credential.isPending
              }
              className="min-h-[44px] rounded-md bg-crimson-700 px-4 text-sm font-medium text-white hover:bg-crimson-600 disabled:opacity-50"
            >
              {saveSetup.isPending ? t`Saving…` : t`Update provider`}
            </button>
            {credentialsVerified ? (
              <span role="status" className="text-sm text-emerald-300">
                {publicPull ? <Trans>Plugin ready</Trans> : <Trans>Credentials accepted</Trans>}
              </span>
            ) : null}
          </div>
        </form>
      </div>
    </div>,
    document.body
  );
  return (
    <>
      {editor}
      {isAskingSearchExisting ? (
        <SearchExistingScenesDialog
          films={isFilmOnlyProvider(provider)}
          providerName={provider.name}
          onAnswer={(searchExisting) => {
            setIsAskingSearchExisting(false);
            saveSetup.mutate({ libraryId, input: { ...input, searchExisting } });
          }}
          onCancel={() => setIsAskingSearchExisting(false)}
        />
      ) : null}
    </>
  );
};

const editLabel = (provider: MetadataProvider, libraryName: string | undefined): string => {
  if (libraryName === undefined) return t`Edit ${provider.name}`;
  const providerName = provider.name;
  return t`Edit ${providerName} in ${libraryName}`;
};

const MetadataProvidersAdmin: React.FC = () => {
  const [setupProvider, setSetupProvider] = useState<MetadataProviderPreset>('stashdb');
  const [apiKey, setAPIKey] = useState('');
  const [endpoint, setEndpoint] = useState<string>(PROVIDER_SETUP.stashdb.endpoint);
  const [acceptTMDBTerms, setAcceptTMDBTerms] = useState(false);
  const [credentialsVerified, setCredentialsVerified] = useState(false);
  const [isAPIKeyVisible, setIsAPIKeyVisible] = useState(false);
  const [isAddProviderOpen, setIsAddProviderOpen] = useState(false);
  const [includeFingerprints, setIncludeFingerprints] = useState(false);
  const [includeImages, setIncludeImages] = useState(false);
  const [editingProvider, setEditingProvider] = useState<MetadataProvider | null>(null);
  const [isAskingSearchExisting, setIsAskingSearchExisting] = useState(false);
  const libraries = useQuery(librariesQueryOptions());
  const providerQueries = useQueries({
    queries: (libraries.data ?? []).map((library) => metadataProvidersQuery(library.id)),
  });
  // Setup stores the shared presets in every library for catalog evidence and local policies.
  // Present one connection; keep all bindings so grants cannot silently update only one library.
  const multipleLibraries = (libraries.data?.length ?? 0) > 1;
  const providers = useMemo(() => {
    const libraryNames = new Map(
      (libraries.data ?? []).map((library, index) => [library.id, { name: library.name, index }])
    );
    const connections = new Map<
      string,
      {
        provider: MetadataProvider;
        members: MetadataProvider[];
        library?: { name: string; index: number };
      }
    >();
    for (const provider of providerQueries.flatMap((query) => query.data ?? [])) {
      const shared = provider.key in PROVIDER_SETUP;
      const key = shared
        ? JSON.stringify([provider.key, provider.endpoint, provider.adapter, provider.pluginId])
        : provider.id;
      const existing = connections.get(key);
      if (existing) existing.members.push(provider);
      else
        connections.set(key, {
          provider,
          members: [provider],
          library: shared ? undefined : libraryNames.get(provider.libraryId),
        });
    }
    return [...connections.values()].sort(
      (left, right) =>
        left.provider.name.localeCompare(right.provider.name) ||
        (left.library?.index ?? 0) - (right.library?.index ?? 0)
    );
  }, [libraries.data, providerQueries]);
  // A provider whose plugin is not installed is offered the copy bundled with Velvet, when
  // the bundled source carries it.
  const needsInstall = providers.some(
    ({ provider }) => metadataProviderPluginNeed(provider)?.state === 'not_installed'
  );
  const availablePlugins = useQuery({ ...availablePluginsQuery(), enabled: needsInstall });
  const bundledPluginIds = useMemo(
    () =>
      new Set(
        (availablePlugins.data?.items ?? [])
          .filter((plugin) => plugin.sourceId === BUNDLED_PLUGIN_SOURCE)
          .map((plugin) => plugin.id)
      ),
    [availablePlugins.data]
  );
  const bindings = providers.flatMap((connection) => connection.members);
  const available = (Object.keys(PROVIDER_SETUP) as MetadataProviderPreset[]).filter(
    (key) =>
      !bindings.some(
        (binding) =>
          binding.key === key || (binding.pluginId && binding.pluginId === presetPlugin(key))
      )
  );
  const ready =
    Boolean(libraries.data?.length) && providerQueries.every((query) => query.isSuccess);
  const primaryLibraryId = libraries.data?.[0]?.id ?? '';
  const publicPull = keylessPreset(setupProvider);
  const setupInput: MetadataProviderSetupInput = {
    provider: setupProvider,
    apiKey: publicPull ? 'public' : apiKey.trim(),
    endpoint: endpoint.trim(),
    acceptTerms: setupProvider === 'tmdb' ? acceptTMDBTerms : false,
    includeImages: setupImages(setupProvider, includeImages),
    includeFingerprints: !publicPull && setupProvider !== 'tmdb' && includeFingerprints,
    searchExisting: false,
  };
  const testSetup = useAdminMutation(testMetadataProviderSetupMutation, {
    onSuccess: () => setCredentialsVerified(true),
  });
  const saveSetup = useAdminMutation(setupMetadataProviderMutation, {
    onSuccess: () => {
      setAPIKey('');
      setCredentialsVerified(false);
      setAcceptTMDBTerms(false);
      setIncludeImages(false);
      setIsAPIKeyVisible(false);
      setIsAddProviderOpen(false);
    },
  });
  useEffect(() => setCredentialsVerified(false), [setupProvider, endpoint]);
  const error =
    libraries.error ||
    providerQueries.find((query) => query.error)?.error ||
    testSetup.error ||
    saveSetup.error;

  return (
    <section id="metadata-providers" className="admin-section-anchor space-y-5">
      <header>
        <h2 className="text-lg font-semibold text-pearl-50">
          <Trans>Metadata providers</Trans>
        </h2>
        <p className="mt-1 text-sm text-pearl-400">
          {multipleLibraries ? (
            <Trans>Connect a service once. Velvet uses it for every library.</Trans>
          ) : (
            <Trans>Connect each service once.</Trans>
          )}
        </p>
      </header>
      {error ? (
        <p
          role="alert"
          className="mt-4 rounded-md border border-crimson-800 bg-crimson-950/30 px-3 py-2 text-sm text-crimson-200"
        >
          {isMetadataPluginUnavailable(testSetup.error) ? (
            <Trans>This provider needs its plugin. Install and enable it in Plugins.</Trans>
          ) : (
            (credentialErrorMessage(
              setupProvider,
              PROVIDER_NAMES[setupProvider],
              testSetup.error || saveSetup.error
            ) ??
            (testSetup.error ? (
              <Trans>Those credentials were not accepted. Check the API key and endpoint.</Trans>
            ) : (
              <Trans>The provider could not be saved. Check the settings and try again.</Trans>
            )))
          )}
        </p>
      ) : null}

      <div className="mt-6">
        <h3 className="text-sm font-medium text-pearl-100">
          <Trans>Connected services</Trans>
        </h3>
        <div className="mt-3 overflow-hidden rounded-lg border border-noir-700 bg-noir-900/30">
          {providers.length ? (
            <ul className="divide-y divide-noir-700">
              {providers.map(({ provider, members, library }) => {
                const pluginNeed = metadataProviderPluginNeed(provider);
                const libraryName = multipleLibraries && library ? library.name : undefined;
                // A shared provider holds covers in each of its libraries: the row
                // counts them all, and its plugin, the same in each, names the fix.
                const heldMembers = members.filter(
                  (member) => member.plugin?.heldSceneCovers && member.plugin.heldSceneCoversFix
                );
                const heldSceneCovers = heldMembers.reduce(
                  (sum, member) => sum + (member.plugin?.heldSceneCovers ?? 0),
                  0
                );
                const heldSceneCoversFix = heldMembers[0]?.plugin?.heldSceneCoversFix;
                return (
                  <li
                    key={`${provider.libraryId}:${provider.id}`}
                    className="flex min-h-14 flex-wrap items-center gap-x-3 gap-y-1 px-3 py-1.5 sm:px-4"
                  >
                    {pluginNeed ? (
                      <ExclamationTriangleIcon
                        className="h-5 w-5 shrink-0 text-amber-300"
                        aria-hidden="true"
                      />
                    ) : null}
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
                        <p className="break-words font-medium text-pearl-100">{provider.name}</p>
                        {!pluginNeed && <ConnectionStatus providers={members} />}
                      </div>
                      {libraryName !== undefined ? (
                        <p className="text-xs text-pearl-400">{t`Library: ${libraryName}`}</p>
                      ) : null}
                      {pluginNeed ? (
                        <p className="mt-1 text-xs text-amber-200">
                          {pluginNeedMessage(pluginNeed, bundledPluginIds.has(pluginNeed.pluginId))}{' '}
                          {pluginNeed.state === 'not_installed' &&
                          bundledPluginIds.has(pluginNeed.pluginId) ? (
                            <a href="#plugins" className="font-medium text-pearl-100 underline">
                              <Trans>Open Plugins</Trans>
                            </a>
                          ) : null}
                        </p>
                      ) : null}
                      {heldSceneCovers > 0 && heldSceneCoversFix ? (
                        <p className="mt-1 text-xs text-amber-200" data-testid="held-scene-covers">
                          {heldSceneCoversText(provider.name, heldSceneCovers, heldSceneCoversFix)}
                        </p>
                      ) : null}
                      <ProviderHoldStatus
                        providers={members}
                        name={provider.name}
                        disabled={providerQueries.some((query) => query.isPending || query.isError)}
                      />
                      {!(provider.key in PROVIDER_SETUP) &&
                      provider.plugin?.providerEndpointHosts &&
                      provider.hostGrants.length ? (
                        <ProviderConnectionDetails
                          providers={members}
                          libraryName={libraryName}
                          disabled={providerQueries.some(
                            (query) => query.isPending || query.isError
                          )}
                        />
                      ) : null}
                    </div>
                    <ProviderSearchExistingScenes
                      providers={members}
                      name={provider.name}
                      disabled={providerQueries.some((query) => query.isPending || query.isError)}
                    />
                    {provider.key in PROVIDER_SETUP || localTMDB(provider) ? (
                      <ProviderConnectionActions
                        key={`${provider.updatedAt}:${provider.endpoint}:${provider.plugin?.state}`}
                        provider={provider}
                        libraryName={libraryName}
                        disabled={providerQueries.some((query) => query.isPending || query.isError)}
                        onEdit={() => setEditingProvider(provider)}
                      />
                    ) : null}
                  </li>
                );
              })}
            </ul>
          ) : (
            <p className="px-4 py-4 text-sm text-pearl-500">
              <Trans>No providers connected yet.</Trans>
            </p>
          )}
          {ready && available.length > 0 && (
            <button
              type="button"
              aria-expanded={isAddProviderOpen}
              aria-controls="add-metadata-provider-form"
              onClick={() => {
                if (!isAddProviderOpen && !available.includes(setupProvider)) {
                  setSetupProvider(available[0]);
                  setEndpoint(PROVIDER_SETUP[available[0]].endpoint);
                  setAPIKey('');
                  setAcceptTMDBTerms(false);
                  setIncludeFingerprints(false);
                  setIncludeImages(false);
                  setIsAPIKeyVisible(false);
                }
                setIsAddProviderOpen((open) => !open);
              }}
              className="flex min-h-[56px] w-full items-center justify-between gap-4 border-t border-noir-700 px-4 text-start text-sm font-medium text-pearl-200 hover:bg-noir-800/70 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-crimson-400"
            >
              <Trans>Add provider</Trans>
              <ChevronDownIcon
                className={`h-4 w-4 shrink-0 text-pearl-400 transition-transform ${isAddProviderOpen ? 'rotate-180' : ''}`}
                aria-hidden="true"
              />
            </button>
          )}

          {isAddProviderOpen && ready && available.includes(setupProvider) ? (
            <form
              id="add-metadata-provider-form"
              onSubmit={(event) => {
                event.preventDefault();
                if (
                  !ready ||
                  !available.includes(setupProvider) ||
                  !primaryLibraryId ||
                  !endpoint.trim() ||
                  (!publicPull && !apiKey.trim())
                )
                  return;
                // A provider that searches for scenes asks first whether to search existing ones.
                if (PROVIDER_SETUP[setupProvider].sceneDiscovery) setIsAskingSearchExisting(true);
                else saveSetup.mutate({ libraryId: primaryLibraryId, input: setupInput });
              }}
              className="grid gap-4 border-t border-noir-700 bg-noir-950/35 p-4 sm:p-5"
            >
              <div className="grid gap-4 lg:grid-cols-3">
                <ProviderFormFields
                  available={available}
                  provider={setupProvider}
                  apiKey={apiKey}
                  endpoint={endpoint}
                  visible={isAPIKeyVisible}
                  onProviderChange={(value) => {
                    setSetupProvider(value);
                    setAPIKey('');
                    setEndpoint(PROVIDER_SETUP[value].endpoint);
                    setAcceptTMDBTerms(false);
                    setIncludeFingerprints(false);
                    setIncludeImages(false);
                    setIsAPIKeyVisible(false);
                  }}
                  onAPIKeyChange={(value) => {
                    setAPIKey(value);
                    setCredentialsVerified(false);
                  }}
                  onEndpointChange={setEndpoint}
                  onToggleVisibility={() => setIsAPIKeyVisible((visible) => !visible)}
                />
              </div>
              {setupProvider === 'javdb' && (
                <label className="flex min-h-11 items-center gap-2 text-sm text-pearl-300">
                  <input
                    type="checkbox"
                    checked={includeImages}
                    onChange={(event) => setIncludeImages(event.target.checked)}
                  />
                  {t`Import scene covers`}
                </label>
              )}
              {setupProvider !== 'tmdb' && !keylessPreset(setupProvider) ? (
                <>
                  <label className="flex items-start gap-2 text-sm leading-5 text-pearl-300">
                    <input
                      type="checkbox"
                      checked={includeFingerprints}
                      onChange={(event) => setIncludeFingerprints(event.target.checked)}
                      className="mt-1"
                    />
                    <span>
                      <Trans>Use local media fingerprints for scene matching</Trans>
                      <span className="mt-1 block text-xs text-pearl-500">
                        <Trans>
                          Sends only compatible hashes and duration to this provider. File paths and
                          media are never sent.
                        </Trans>
                      </span>
                    </span>
                  </label>
                  <label className="flex items-start gap-2 text-sm leading-5 text-pearl-300">
                    <input
                      type="checkbox"
                      checked={includeImages}
                      onChange={(event) => setIncludeImages(event.target.checked)}
                      className="mt-1"
                    />
                    <span>
                      <Trans>Enrich performer profiles and import provider images</Trans>
                      <span className="mt-1 block text-xs text-pearl-500">
                        <Trans>
                          Downloads provider profile images into Velvet. Existing manually selected
                          portraits are preserved.
                        </Trans>
                      </span>
                    </span>
                  </label>
                </>
              ) : null}
              {setupProvider === 'tmdb' ? (
                <label className="flex items-start gap-2 text-xs leading-5 text-amber-200">
                  <input
                    type="checkbox"
                    checked={acceptTMDBTerms}
                    onChange={(event) => setAcceptTMDBTerms(event.target.checked)}
                    className="mt-1"
                  />
                  <Trans>
                    I confirm the appropriate TMDB usage tier is configured and attribution and
                    cache requirements will be followed.
                  </Trans>
                </label>
              ) : null}
              <div className="flex flex-wrap items-center gap-2">
                <button
                  type="button"
                  onClick={() =>
                    testSetup.mutate({ libraryId: primaryLibraryId, input: setupInput })
                  }
                  disabled={
                    !primaryLibraryId || (!publicPull && !apiKey.trim()) || testSetup.isPending
                  }
                  className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
                >
                  {testSetup.isPending
                    ? t`Testing…`
                    : publicPull
                      ? t`Check plugin`
                      : t`Test credentials`}
                </button>
                <button
                  type="submit"
                  disabled={
                    !primaryLibraryId ||
                    (!publicPull && !apiKey.trim()) ||
                    saveSetup.isPending ||
                    (setupProvider === 'tmdb' && !acceptTMDBTerms)
                  }
                  className="min-h-[44px] rounded-md bg-crimson-700 px-4 text-sm font-medium text-white hover:bg-crimson-600 disabled:opacity-50"
                >
                  {saveSetup.isPending ? t`Saving…` : t`Save provider`}
                </button>
                {credentialsVerified ? (
                  <span role="status" className="text-sm text-emerald-300">
                    {publicPull ? <Trans>Plugin ready</Trans> : <Trans>Credentials accepted</Trans>}
                  </span>
                ) : null}
              </div>
            </form>
          ) : null}
        </div>
      </div>

      {ready && (
        <PluginConnectionSetup
          libraries={libraries.data ?? []}
          connected={bindings}
          presetPlugins={available.map(presetPlugin).filter((id): id is string => !!id)}
        />
      )}

      <MetadataLookupBacklog libraries={libraries.data ?? []} />

      {editingProvider ? (
        <EditProviderDialog
          libraryId={editingProvider.libraryId}
          provider={editingProvider}
          hostProviders={
            providers.find((connection) =>
              connection.members.some((member) => member.id === editingProvider.id)
            )?.members ?? [editingProvider]
          }
          setupBindings={
            providerQueries.every((query) => query.isSuccess)
              ? providerQueries
                  .flatMap((query) => query.data ?? [])
                  .filter((binding) => binding.key === editingProvider.key)
              : null
          }
          hostControlsDisabled={providerQueries.some((query) => query.isPending || query.isError)}
          sharedAcrossLibraries={multipleLibraries && !localTMDB(editingProvider)}
          onClose={() => setEditingProvider(null)}
        />
      ) : null}
      {isAskingSearchExisting && ready && available.includes(setupProvider) ? (
        <SearchExistingScenesDialog
          films={setupProvider === 'tmdb'}
          providerName={PROVIDER_NAMES[setupProvider]}
          onAnswer={(searchExisting) => {
            setIsAskingSearchExisting(false);
            saveSetup.mutate({
              libraryId: primaryLibraryId,
              input: { ...setupInput, searchExisting },
            });
          }}
          onCancel={() => setIsAskingSearchExisting(false)}
        />
      ) : null}
    </section>
  );
};

export default MetadataProvidersAdmin;
