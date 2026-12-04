import { queryOptions, type QueryClient } from '@tanstack/react-query';

import { queryKeys } from '../query/keys';
import { defineAdminMutation } from './adminMutation';
import type { PluginSetupSelection } from '../velvet/generated';
import {
  confirmFirstRunPluginSetup,
  getAvailablePlugins,
  getFirstRunPluginSetup,
  getInstalledPlugins,
  getPluginSources,
  skipFirstRunPluginSetup,
} from './pluginSourcesApi';

export const pluginSourcesQuery = () =>
  queryOptions({ queryKey: queryKeys.pluginSources(), queryFn: getPluginSources, retry: false });

export const availablePluginsQuery = () =>
  queryOptions({
    queryKey: queryKeys.availablePlugins(),
    queryFn: getAvailablePlugins,
    retry: false,
  });

export const installedPluginsQuery = () =>
  queryOptions({
    queryKey: queryKeys.installedPlugins(),
    queryFn: getInstalledPlugins,
    retry: false,
  });

export const pluginSetupQuery = () =>
  queryOptions({
    queryKey: queryKeys.pluginSetup(),
    queryFn: getFirstRunPluginSetup,
    retry: false,
    staleTime: Infinity,
  });

/**
 * Any plugin change (source, stage, review, enable) can change the plugin lists and what
 * user-data features the app offers, so all of them refresh together.
 */
export const refreshPlugins = (client: QueryClient): void => {
  void client.invalidateQueries({ queryKey: queryKeys.userDataStatus() });
  void client.invalidateQueries({ queryKey: queryKeys.userDataActivation() });
  void client.invalidateQueries({ queryKey: queryKeys.userDataCapability() });
  void client.invalidateQueries({ queryKey: queryKeys.continueWatchingForSource('core') });
  void client.invalidateQueries({ queryKey: queryKeys.playbackProgressForSource('core') });
  void client.invalidateQueries({ queryKey: queryKeys.pluginSources() });
  void client.invalidateQueries({ queryKey: queryKeys.availablePlugins() });
  void client.invalidateQueries({ queryKey: queryKeys.installedPlugins() });
  void client.invalidateQueries({ queryKey: queryKeys.pluginSetup() });
  void client.invalidateQueries({ queryKey: queryKeys.enabledClientPlugins() });
  void client.invalidateQueries({ queryKey: queryKeys.clientAppsAll() });
};

/** Runs one plugin action (an API call from pluginActionsApi) and refreshes plugin state. */
export const pluginActionMutation = defineAdminMutation({
  mutationFn: (action: () => Promise<unknown>) => action(),
  onSuccess: (client) => refreshPlugins(client),
});

/** Confirms first-run plugin setup: installs and enables exactly the selected plugins. */
export const confirmPluginSetupMutation = defineAdminMutation({
  mutationFn: (selections: PluginSetupSelection[]) => confirmFirstRunPluginSetup(selections),
  onSuccess: (client) => refreshPlugins(client),
});

/** Records that first-run plugin setup was skipped. */
export const skipPluginSetupMutation = defineAdminMutation({
  mutationFn: () => skipFirstRunPluginSetup(),
  onSuccess: (client, status) => client.setQueryData(queryKeys.pluginSetup(), status),
});
