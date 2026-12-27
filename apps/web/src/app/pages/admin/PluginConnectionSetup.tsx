import React, { useEffect, useMemo, useState } from 'react';
import { useQuery, type QueryClient } from '@tanstack/react-query';
import { Trans } from '@lingui/react/macro';
import { t } from '@lingui/core/macro';

import { defineAdminMutation, useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  isMetadataPluginUnavailable,
  setupMetadataProvider,
  type MetadataProvider,
  type MetadataProviderSetupInput,
} from '../../../platform/admin/metadataApi';
import { testMetadataProviderSetupMutation } from '../../../platform/admin/metadataQueries';
import { queryKeys } from '../../../platform/query/keys';
import { connectablePlugins } from '../../../platform/admin/pluginConnections';
import { installedPluginsQuery } from '../../../platform/admin/pluginSourcesQueries';

interface PluginConnectionSetupProps {
  libraries: Array<{ id: string; name: string }>;
  presetPlugins?: string[];
  connected?: Pick<MetadataProvider, 'libraryId' | 'pluginId'>[];
}

// Core requires confirmation for these general-content providers, including plugin connections.
const TERMS_PROVIDERS: Record<string, string> = {
  'app.velvetproject.metadata.tmdb': 'TMDB',
  'app.velvetproject.metadata.omdb': 'OMDb',
};

// The generic endpoint creates one binding per request, unlike preset setup.
// Refresh after partial failure too, so retrying never duplicates a successful binding.
const refreshProviders = (client: QueryClient) =>
  client.invalidateQueries({ queryKey: queryKeys.metadataProvidersRoot() });
const connectEverywhere = defineAdminMutation({
  mutationFn: async ({
    libraryIds,
    input,
  }: {
    libraryIds: string[];
    input: MetadataProviderSetupInput;
  }) => {
    const results = await Promise.allSettled(
      libraryIds.map((id) => setupMetadataProvider(id, input))
    );
    const failure = results.find((result) => result.status === 'rejected');
    if (failure?.status === 'rejected') throw failure.reason;
  },
  onSuccess: refreshProviders,
  onError: refreshProviders,
});

const PluginConnectionSetup: React.FC<PluginConnectionSetupProps> = ({
  libraries,
  connected = [],
  presetPlugins = [],
}) => {
  const installed = useQuery(installedPluginsQuery());
  const installedPlugins = useMemo(
    () => connectablePlugins(installed.data?.items ?? []),
    [installed.data]
  );
  const plugins = installedPlugins
    .filter((plugin) => !presetPlugins.includes(plugin.id))
    .map((plugin) => ({
      ...plugin,
      targets: libraries.filter(
        (library) =>
          !connected.some(
            (binding) => binding.libraryId === library.id && binding.pluginId === plugin.id
          )
      ),
    }))
    .filter((plugin) => plugin.targets.length > 0);
  const [pluginId, setPluginId] = useState('');
  const plugin = plugins.find((candidate) => candidate.id === pluginId) ?? plugins[0];
  return plugin ? (
    <PluginForm
      key={plugin.id}
      plugins={plugins}
      plugin={plugin}
      setPluginId={setPluginId}
      multipleLibraries={libraries.length > 1}
    />
  ) : null;
};

type Connection = ReturnType<typeof connectablePlugins>[number] & {
  targets: PluginConnectionSetupProps['libraries'];
};
const PluginForm = ({
  plugin,
  plugins,
  setPluginId,
  multipleLibraries,
}: {
  plugin: Connection;
  plugins: Connection[];
  setPluginId: (id: string) => void;
  multipleLibraries: boolean;
}) => {
  const [apiKey, setAPIKey] = useState('');
  const [baseURL, setBaseURL] = useState('');
  const [localNetwork, setLocalNetwork] = useState(false);
  const [options, setOptions] = useState<string[]>([]);
  const [acceptTerms, setAcceptTerms] = useState(false);
  const [verified, setVerified] = useState(false);
  const selectedLibraryId = plugin.targets[0].id;
  const test = useAdminMutation(testMetadataProviderSetupMutation, {
    onSuccess: () => setVerified(true),
  });
  const save = useAdminMutation(connectEverywhere, {
    onSuccess: () => {
      setAPIKey('');
      setBaseURL('');
      setLocalNetwork(false);
      setOptions([]);
      setAcceptTerms(false);
      setVerified(false);
    },
  });
  useEffect(
    () => setVerified(false),
    [plugin?.id, apiKey, baseURL, selectedLibraryId, localNetwork, options]
  );

  const termsProvider = TERMS_PROVIDERS[plugin.id];
  const input: MetadataProviderSetupInput = {
    provider: 'plugin',
    pluginId: plugin.id,
    apiKey: plugin.needsAPIKey ? apiKey.trim() : '',
    endpoint: baseURL.trim(),
    acceptTerms: Boolean(termsProvider) && acceptTerms,
    includeImages: false,
    includeFingerprints: false,
    searchExisting: false,
    localNetwork: plugin.localNetwork && localNetwork,
    connectionOptions: options.filter((key) => plugin.options.some((option) => option.key === key)),
  };
  const incomplete =
    (plugin.needsAPIKey && !input.apiKey) || (plugin.needsBaseURL && !input.endpoint);
  const error = test.error || save.error;
  const fieldClass =
    'mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-950 px-3 text-sm text-pearl-100';

  return (
    <div className="mt-6" data-testid="plugin-connection-setup">
      <h3 className="text-sm font-medium text-pearl-100">
        <Trans>Connect a plugin</Trans>
      </h3>
      <p className="mt-1 text-sm text-pearl-400">
        {multipleLibraries ? (
          <Trans>Connect across all libraries. Existing connections stay unchanged.</Trans>
        ) : (
          <Trans>Existing connections stay unchanged.</Trans>
        )}
      </p>
      {error ? (
        <p
          role="alert"
          className="mt-3 rounded-md border border-crimson-800 bg-crimson-950/30 px-3 py-2 text-sm text-crimson-200"
        >
          {isMetadataPluginUnavailable(error) ? (
            <Trans>This provider needs its plugin. Install and enable it in Plugins.</Trans>
          ) : (
            <Trans>
              The plugin connection could not be saved. Check the settings and try again.
            </Trans>
          )}
        </p>
      ) : null}
      <form
        className="mt-3 grid gap-3 rounded-lg border border-noir-700 bg-noir-900/30 p-4 sm:grid-cols-2"
        onSubmit={(event) => {
          event.preventDefault();
          if (!event.currentTarget.reportValidity()) return;
          if (!incomplete && !save.isPending)
            save.mutate({ libraryIds: plugin.targets.map((target) => target.id), input });
        }}
      >
        <label className="text-sm text-pearl-300 sm:col-span-2">
          <Trans>Metadata plugin</Trans>
          <select
            className={fieldClass}
            value={plugin.id}
            disabled={test.isPending || save.isPending}
            onChange={(event) => {
              setPluginId(event.target.value);
            }}
          >
            {plugins.map((candidate) => (
              <option key={candidate.id} value={candidate.id}>
                {candidate.name}
              </option>
            ))}
          </select>
        </label>
        {plugin.needsBaseURL ? (
          <div className="sm:col-span-2">
            <label className="block text-sm text-pearl-300">
              <Trans>Base URL</Trans>
              <input
                className={fieldClass}
                type="url"
                inputMode="url"
                autoComplete="off"
                placeholder="https://media.example.com"
                aria-describedby="plugin-connection-base-url-hint"
                value={baseURL}
                onChange={(event) => setBaseURL(event.target.value)}
              />
            </label>
            <p id="plugin-connection-base-url-hint" className="mt-1 text-xs text-pearl-400">
              {plugin.localNetwork ? (
                <Trans>
                  The service's address as Velvet Server reaches it, including any port and path
                  prefix.
                </Trans>
              ) : (
                <Trans>
                  The service's HTTPS address as Velvet Server reaches it, including any path
                  prefix.
                </Trans>
              )}
            </p>
            {plugin.localNetwork ? (
              <label className="mt-3 flex items-start gap-2 text-sm text-pearl-300">
                <input
                  type="checkbox"
                  className="mt-1 h-4 w-4"
                  checked={localNetwork}
                  onChange={(event) => setLocalNetwork(event.target.checked)}
                />
                <span>
                  <Trans>Allow a server on my local network</Trans>
                  <span className="mt-1 block text-xs text-pearl-400">
                    <Trans>
                      The host and port must be on the computer that runs Velvet Server or on its
                      local network. Velvet looks up the name on each new connection and refuses
                      public addresses. Any key goes only to this host and port. Turn this on only
                      for a server you run.
                    </Trans>
                  </span>
                  {/^http:/i.test(baseURL.trim()) ? (
                    <span className="mt-1 block text-xs text-pearl-400">
                      <Trans>
                        This address uses HTTP, so requests and any key travel unencrypted on that
                        network.
                      </Trans>
                    </span>
                  ) : null}
                </span>
              </label>
            ) : null}
          </div>
        ) : null}
        {plugin.needsBaseURL ? null : (
          <label className="text-sm text-pearl-300 sm:col-span-2">
            <Trans>Endpoint</Trans>
            <input
              className={fieldClass}
              type="url"
              inputMode="url"
              autoComplete="off"
              placeholder={plugin.defaultEndpoint}
              value={baseURL}
              onChange={(event) => setBaseURL(event.target.value)}
            />
          </label>
        )}
        {plugin.needsAPIKey ? (
          <label className="text-sm text-pearl-300 sm:col-span-2">
            <Trans>API key</Trans>
            <input
              className={fieldClass}
              type="password"
              autoComplete="off"
              value={apiKey}
              onChange={(event) => setAPIKey(event.target.value)}
            />
          </label>
        ) : null}
        {plugin.options.map((option) => (
          <label
            key={option.key}
            className="flex items-start gap-2 text-sm text-pearl-300 sm:col-span-2"
          >
            <input
              type="checkbox"
              className="mt-1 h-4 w-4"
              checked={options.includes(option.key)}
              onChange={(event) =>
                setOptions((current) =>
                  event.target.checked
                    ? [...current, option.key]
                    : current.filter((key) => key !== option.key)
                )
              }
            />
            <span>
              {option.label}
              {option.description ? (
                <span className="mt-1 block text-xs text-pearl-400">{option.description}</span>
              ) : null}
            </span>
          </label>
        ))}
        {termsProvider ? (
          <label className="flex min-h-11 items-start gap-2 text-sm text-pearl-300 sm:col-span-2">
            <input
              type="checkbox"
              name="acceptTerms"
              required
              className="mt-1 h-4 w-4"
              checked={acceptTerms}
              onChange={(event) => setAcceptTerms(event.target.checked)}
            />
            <span>
              <Trans>
                I confirm the appropriate {termsProvider} usage tier is configured and attribution
                and cache requirements will be followed.
              </Trans>{' '}
              (<Trans>Required</Trans>)
            </span>
          </label>
        ) : null}
        <div className="flex flex-wrap items-center gap-3 sm:col-span-2">
          <button
            type="button"
            disabled={incomplete || test.isPending || save.isPending}
            onClick={() => test.mutate({ libraryId: selectedLibraryId, input })}
            className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-100 hover:bg-noir-800 disabled:opacity-50"
          >
            {t`Check plugin`}
          </button>
          <button
            type="submit"
            disabled={incomplete || test.isPending || save.isPending}
            className="min-h-[44px] rounded-md bg-crimson-700 px-4 text-sm font-medium text-white hover:bg-crimson-600 disabled:opacity-50"
          >
            {save.isPending ? t`Saving…` : t`Connect plugin`}
          </button>
          {verified ? (
            <span role="status" className="text-sm text-emerald-300">
              <Trans>Plugin ready</Trans>
            </span>
          ) : null}
        </div>
      </form>
    </div>
  );
};

export default PluginConnectionSetup;
