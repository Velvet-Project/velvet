import { t } from '@lingui/core/macro';

import {
  listPluginSources,
  listAvailablePlugins,
  listExtensions,
  listClientPlugins,
  getPluginSetup,
  skipPluginSetup,
  confirmPluginSetup,
  type PluginSetupSelection,
} from '../velvet/generated';
import { callVelvetSdk, VelvetSdkError } from '../velvet/sdkTransport';

export const getPluginSources = () =>
  callVelvetSdk(() => listPluginSources({ throwOnError: true }));
export const getAvailablePlugins = () =>
  callVelvetSdk(() => listAvailablePlugins({ throwOnError: true }));
export const getInstalledPlugins = () =>
  callVelvetSdk(() => listExtensions({ throwOnError: true }));
export const getEnabledClientPlugins = () =>
  callVelvetSdk(() => listClientPlugins({ throwOnError: true }));
export const getFirstRunPluginSetup = () =>
  callVelvetSdk(() => getPluginSetup({ throwOnError: true }));
export const skipFirstRunPluginSetup = () =>
  callVelvetSdk(() => skipPluginSetup({ throwOnError: true }));
export const confirmFirstRunPluginSetup = (selections: PluginSetupSelection[]) =>
  callVelvetSdk(() => confirmPluginSetup({ body: { selections }, throwOnError: true }));

/** The user-safe message for a plugin error code, such as one per-plugin setup result. */
export const pluginErrorCodeMessage = (code: string | undefined): string => {
  switch (code) {
    case 'invalid_plugin_source':
      return t`Use a public HTTPS URL for a valid plugin index.`;
    case 'plugin_source_conflict':
      return t`This source is already listed.`;
    case 'plugin_source_not_found':
      return t`This source no longer exists. Refresh the list.`;
    case 'plugin_official_source_required':
      return t`The official source is always enabled and cannot be disabled or removed.`;
    case 'plugin_bundled_source_read_only':
      return t`The plugins bundled with Velvet are always available and cannot be disabled or removed.`;
    case 'plugin_source_required':
      return t`Choose an enabled source before installing.`;
    case 'plugin_source_failed':
      return t`A plugin source could not be reached. Check its status below and try again.`;
    case 'plugin_version_not_found':
      return t`This version is no longer listed. Refresh the catalog.`;
    case 'plugin_version_revoked':
      return t`The publisher revoked this version. Choose another version.`;
    case 'plugin_index_stale':
      return t`The official plugin index is expired or older than one this server already saw. Try again later.`;
    case 'plugin_checksum_mismatch':
      return t`The downloaded package does not match the source checksum.`;
    case 'plugin_signature_missing':
      return t`This official release is not signed. Velvet installs official plugins only from signed releases.`;
    case 'plugin_signature_invalid':
      return t`The official release signature does not verify.`;
    case 'plugin_signature_untrusted':
      return t`The official release is signed by an untrusted identity.`;
    case 'plugin_server_version_incompatible':
      return t`This version requires a newer Velvet Server.`;
    case 'extension_verification_failed':
      return t`The package is invalid or does not match the selected plugin and version.`;
    case 'extension_unlisted_source_acknowledgement_required':
      return t`Confirm that this package is from an unlisted source.`;
    case 'extensions_unavailable':
      return t`Plugin management is unavailable on this server.`;
    case 'invalid_extension':
      return t`The package or permission selection is invalid.`;
    case 'extension_recovery_required':
      return t`Disable the plugin, abort its unfinished invocation in Plugins, then approve it again if migrations remain. Enable is a separate action.`;
    case 'extension_recovery_conflict':
      return t`Recovery evidence changed. Review the refreshed plugin before trying again.`;
    case 'extension_recovery_busy':
      return t`The plugin still has active work. Wait for it to finish, then review recovery again.`;
    case 'invalid_extension_recovery':
      return t`Review current recovery evidence and acknowledge preserved effects.`;
    case 'invalid_extension_event_gap':
      return t`Review the current event delivery gap and acknowledge discarded events.`;
    case 'extension_event_gap_conflict':
      return t`The event delivery gap changed. Refresh the plugin and review it again.`;
    case 'extension_update_failed':
      return t`The update failed after the new version replaced the old one, so the plugin is disabled at the new version. Check the server log for the cause, then choose Retry update.`;
    case 'extension_update_in_progress':
      return t`This plugin is being updated. Try again once the update has finished.`;
    case 'extension_reserved_id':
      return t`This plugin ID is reserved for official plugins. Install it from the official source.`;
    case 'extension_origin_mismatch':
      return t`This package comes from a different kind of source than the installed plugin, so it cannot replace it. The installed plugin would have to be uninstalled first, and its current data would be erased, not carried over.`;
    case 'client_plugin_official_only':
      return t`Client apps install only from the official source with a verified signature.`;
    case 'client_plugin_slug_taken':
      return t`Another enabled app uses this address. Turn the other app off first.`;
    case 'client_plugin_api_unsupported':
      return t`This server does not support this version of the app. Update Velvet.`;
    case 'extension_conflict':
      return t`The plugin changed during this operation. Refresh and review it again.`;
    case 'extension_not_found':
      return t`This plugin is no longer installed. Refresh the list.`;
    case 'extension_operation_failed':
      return t`The server could not complete the plugin operation. Check its logs and retry.`;
    case 'invalid_plugin_setup':
      return t`Select each plugin once, then confirm again.`;
    case 'plugin_setup_finished':
      return t`Plugin setup was already finished. Manage plugins from Administration → Plugins.`;
    default:
      return t`The plugin operation could not be completed. Please retry.`;
  }
};

export const pluginErrorMessage = (error: unknown): string =>
  pluginErrorCodeMessage(error instanceof VelvetSdkError ? error.code : undefined);
