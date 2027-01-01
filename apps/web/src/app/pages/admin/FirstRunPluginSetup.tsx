import React, { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { plural, t } from '@lingui/core/macro';

import { PluginReviewBadge, PrivatePluginBadge } from './PluginReviewBadge';
import { pluginDisplayName } from '../../../platform/admin/pluginDisplayName';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  availablePluginsQuery,
  confirmPluginSetupMutation,
  pluginSetupQuery,
  skipPluginSetupMutation,
} from '../../../platform/admin/pluginSourcesQueries';
import {
  pluginErrorCodeMessage,
  pluginErrorMessage,
} from '../../../platform/admin/pluginSourcesApi';
import { comparePluginVersions } from '../../../platform/admin/pluginVersions';
import { VelvetSdkError } from '../../../platform/velvet/sdkTransport';
import type {
  AvailablePlugin,
  PluginSetupResult,
  PluginSetupSelection,
} from '../../../platform/velvet/generated';
import {
  USER_DATA_PLUGIN_ID,
  reviewedPluginPermissions,
} from '../../../platform/admin/pluginPermissions';
import ModalDialogShell from '../../../components/ModalDialogShell';
import AdminErrorNotice from './AdminErrorNotice';

const actionClass =
  'min-h-11 rounded-md border border-noir-600 bg-noir-800 px-4 py-2 text-sm text-pearl-100 hover:bg-noir-700 disabled:opacity-50';
const primaryActionClass =
  'min-h-11 rounded-md bg-crimson-600 px-4 py-2 text-sm font-medium text-white hover:bg-crimson-500 disabled:opacity-50';

const pluginKey = (plugin: AvailablePlugin) => `${plugin.sourceId}:${plugin.id}`;

const latestVersion = (plugin: AvailablePlugin): string | undefined =>
  [...plugin.versions].sort((a, b) => comparePluginVersions(b.version, a.version))[0]?.version;

/** Recommended plugins except private packages and user data start ticked; when several sources offer one plugin, only the first. */
const recommendedKeys = (plugins: AvailablePlugin[]): Set<string> => {
  const keys = new Set<string>();
  const ids = new Set<string>();
  for (const plugin of plugins) {
    if (
      plugin.id === USER_DATA_PLUGIN_ID ||
      plugin.private ||
      plugin.classification !== 'recommended' ||
      ids.has(plugin.id)
    )
      continue;
    ids.add(plugin.id);
    keys.add(pluginKey(plugin));
  }
  return keys;
};

const outcomeText = (result: PluginSetupResult): string => {
  switch (result.outcome) {
    case 'enabled':
      return t`Installed and enabled.`;
    case 'review_required':
      return t`Installed. It asks for more than was shown here, so review its permissions in Administration → Plugins before it can run.`;
    case 'already_installed':
      return t`Already installed.`;
    default: {
      const reason = pluginErrorCodeMessage(result.error?.code);
      return t`Not installed. ${reason}`;
    }
  }
};

/**
 * The one-time plugin step of first-run setup, shown to administrators while the server offers
 * it. Recommended plugins except private packages and user data start ticked; nothing installs until the administrator confirms, and
 * only "Later" (or "Continue" on an empty catalog) records the step as skipped for this
 * installation. Closing the dialog hides it for now and the step is offered again next time. A
 * catalog that failed, or that is missing sources, says so and offers Retry rather than passing
 * for an empty one.
 */
const FirstRunPluginSetup: React.FC = () => {
  const setup = useQuery(pluginSetupQuery());
  const offered = setup.data?.offer === true;
  const catalog = useQuery({ ...availablePluginsQuery(), enabled: offered });
  const [serverStorage, setServerStorage] = useState(false);
  const [ticks, setTicks] = useState<Record<string, boolean>>({});
  const [results, setResults] = useState<PluginSetupResult[] | null>(null);
  const [dismissed, setDismissed] = useState(false);
  const confirm = useAdminMutation(confirmPluginSetupMutation, {
    onSuccess: (data) => setResults(data.results),
  });
  const skip = useAdminMutation(skipPluginSetupMutation, { onSuccess: () => setDismissed(true) });

  if (dismissed || (!offered && results === null)) return null;

  const plugins = (catalog.data?.items ?? [])
    .filter((plugin) => !plugin.installedVersion)
    .map((plugin) => ({ ...plugin, name: pluginDisplayName(plugin.id, plugin.name) }));
  const preTicked = recommendedKeys(plugins);
  const isTicked = (plugin: AvailablePlugin) =>
    ticks[pluginKey(plugin)] ?? preTicked.has(pluginKey(plugin));
  const ticked = plugins.filter(isTicked);

  const pending = confirm.isPending || skip.isPending;
  const later = () => {
    if (!pending) skip.mutate();
  };
  const toggle = (plugin: AvailablePlugin, checked: boolean) => {
    if (plugin.id === USER_DATA_PLUGIN_ID) setServerStorage(false);
    setTicks((current) => {
      const next = { ...current, [pluginKey(plugin)]: checked };
      // One plugin installs from one source: ticking it from one source unticks the others.
      if (checked)
        for (const other of plugins)
          if (other.id === plugin.id && pluginKey(other) !== pluginKey(plugin))
            next[pluginKey(other)] = false;
      return next;
    });
  };
  const install = () => {
    const selections: PluginSetupSelection[] = ticked.flatMap((plugin) => {
      const version = latestVersion(plugin);
      return version
        ? [
            {
              sourceId: plugin.sourceId,
              extensionId: plugin.id,
              version,
              permissions: reviewedPluginPermissions(
                plugin.id,
                plugin.permissions ?? [],
                serverStorage
              ),
              sensitiveData: plugin.review?.sensitiveData === true,
              ...(plugin.id === USER_DATA_PLUGIN_ID && serverStorage
                ? { acknowledgeStorage: true }
                : {}),
            },
          ]
        : [];
    });
    confirm.mutate(selections);
  };
  const nameOf = (id: string) => plugins.find((plugin) => plugin.id === id)?.name ?? id;
  const sourceDetail =
    catalog.error instanceof VelvetSdkError ? catalog.error.details?.sourceId : undefined;
  const unreachableSource = typeof sourceDetail === 'string' ? sourceDetail : undefined;
  const missingSources = (catalog.data?.failedSources ?? []).join(', ');
  const retry = (
    <button
      className={actionClass}
      disabled={pending || catalog.isFetching}
      onClick={() => void catalog.refetch()}
    >
      {t`Retry`}
    </button>
  );
  const laterButton = (
    <button className={actionClass} disabled={pending} onClick={later}>
      {t`Later`}
    </button>
  );

  return (
    <ModalDialogShell
      isOpen
      title={t`Set up plugins`}
      subtitle={t`First-run setup`}
      closeLabel={t`Close plugin setup`}
      closeDisabled={pending}
      onClose={() => setDismissed(true)}
    >
      <div className="space-y-4 overflow-y-auto px-4 py-4 text-sm text-pearl-300 sm:px-6">
        {results ? (
          <>
            <ul className="space-y-2" aria-label={t`Plugin setup results`}>
              {results.map((result) => (
                <li key={result.extensionId} className="rounded-md border border-noir-700 p-3">
                  <strong className="text-pearl-100">{nameOf(result.extensionId)}</strong>{' '}
                  {result.version} · {outcomeText(result)}
                </li>
              ))}
            </ul>
            <button className={actionClass} onClick={() => setDismissed(true)}>
              {t`Done`}
            </button>
          </>
        ) : catalog.isLoading ? (
          <p role="status">{t`Loading available plugins…`}</p>
        ) : catalog.isError ? (
          <>
            <AdminErrorNotice
              summary={t`The plugin catalog could not be loaded.`}
              detail={
                unreachableSource ? t`Source that could not be reached: ${unreachableSource}` : null
              }
            />
            <div className="flex flex-wrap gap-3">
              {retry}
              {laterButton}
            </div>
          </>
        ) : plugins.length === 0 && missingSources ? (
          <>
            <AdminErrorNotice
              summary={t`Some plugin sources could not be reached, so their plugins are not listed: ${missingSources}`}
            />
            <div className="flex flex-wrap gap-3">
              {retry}
              {laterButton}
            </div>
          </>
        ) : plugins.length === 0 ? (
          <>
            <p>
              {t`No plugins are available yet. You can install plugins later from Administration → Plugins.`}
            </p>
            <button className={actionClass} disabled={pending} onClick={later}>
              {t`Continue`}
            </button>
          </>
        ) : (
          <>
            {missingSources ? (
              <div className="space-y-2">
                <AdminErrorNotice
                  summary={t`Some plugin sources could not be reached, so their plugins are not listed: ${missingSources}`}
                />
                {retry}
              </div>
            ) : null}
            <p>
              {t`Plugins add optional features to Velvet. Recommended plugins are selected except User data, which always starts off. Nothing is installed until you confirm.`}
            </p>
            <ul className="space-y-3">
              {plugins.map((plugin) => (
                <li
                  key={pluginKey(plugin)}
                  className="space-y-2 rounded-md border border-noir-700 p-4"
                >
                  <label className="flex items-start gap-3">
                    <input
                      type="checkbox"
                      className="mt-1"
                      aria-label={t`Install ${plugin.name}`}
                      checked={isTicked(plugin)}
                      disabled={pending}
                      onChange={(event) => toggle(plugin, event.target.checked)}
                    />
                    <span>
                      <span className="font-medium text-pearl-100">{plugin.name}</span>
                      {plugin.private && <PrivatePluginBadge />}
                      {plugin.review?.inReview && <PluginReviewBadge />}
                      {plugin.classification === 'recommended' && (
                        <span className="text-pearl-400"> · {t`Recommended`}</span>
                      )}
                      <span className="block text-pearl-400">
                        {t`Version ${latestVersion(plugin) ?? ''}`}
                      </span>
                    </span>
                  </label>
                  <p>{plugin.description}</p>
                  {plugin.id === USER_DATA_PLUGIN_ID && (
                    <label className="flex min-h-11 items-start gap-3">
                      <input
                        type="checkbox"
                        className="mt-1"
                        checked={serverStorage && isTicked(plugin)}
                        disabled={pending || !isTicked(plugin)}
                        onChange={(event) => setServerStorage(event.target.checked)}
                      />
                      <span>
                        {t`Store user data on this server. I understand that each user must opt in. Synced history, favorites, resume positions, settings and playlists are encrypted. Anyone who controls the running server could still read them. The host must configure VELVET_USER_DATA_KEY.`}
                      </span>
                    </label>
                  )}
                  {plugin.permissions?.length ? (
                    <p>{t`Permissions: ${plugin.permissions.join(', ')}`}</p>
                  ) : (
                    <p>
                      {t`Its permissions are not listed by the source. If it asks for any, it waits for your review in Administration → Plugins.`}
                    </p>
                  )}
                  {plugin.review?.sensitiveData && (
                    <p>
                      {plugin.review.privacyRisk
                        ? t`Handles sensitive data (privacy risk: ${plugin.review.privacyRisk}). Review its privacy, retention, export and erasure behavior.`
                        : t`Handles sensitive data. Review its privacy, retention, export and erasure behavior.`}
                    </p>
                  )}
                </li>
              ))}
            </ul>
            <p>
              {t`Confirming installs and enables the selected plugins and grants the selected permissions. User data stays in the browser unless server storage is selected.`}
            </p>
            <div className="flex flex-wrap gap-3">
              <button
                className={primaryActionClass}
                disabled={pending || ticked.length === 0}
                onClick={install}
              >
                {confirm.isPending
                  ? t`Installing…`
                  : plural(ticked.length, {
                      one: 'Install and enable # plugin',
                      other: 'Install and enable # plugins',
                    })}
              </button>
              {laterButton}
            </div>
          </>
        )}
        {(confirm.error || skip.error) && (
          <AdminErrorNotice summary={pluginErrorMessage(confirm.error || skip.error)} />
        )}
      </div>
    </ModalDialogShell>
  );
};

export default FirstRunPluginSetup;
