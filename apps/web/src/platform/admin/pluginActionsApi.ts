// Plugin changes made only from the plugins admin; first-run setup loads none of them.
import { reviewedPluginPermissions } from './pluginPermissions';
import {
  addPluginSource,
  updatePluginSource,
  removePluginSource,
  installPluginFromSource,
  installExtension,
  upgradeExtension,
  activateExtension,
  enableExtension,
  disableExtension,
  abortExtensionInvocation,
  resolveExtensionEventGap,
  type ExtensionPackageEnvelope,
  type ExtensionInstallation,
} from '../velvet/generated';
import { callVelvetSdk } from '../velvet/sdkTransport';

export const createPluginSource = (name: string, url: string) =>
  callVelvetSdk(() => addPluginSource({ body: { name, url }, throwOnError: true }));
export const setPluginSourceEnabled = (sourceId: string, enabled: boolean) =>
  callVelvetSdk(() =>
    updatePluginSource({ path: { sourceId }, body: { enabled }, throwOnError: true })
  );
export const deletePluginSource = (sourceId: string) =>
  callVelvetSdk(() => removePluginSource({ path: { sourceId }, throwOnError: true }));
export const stagePlugin = (sourceId: string, extensionId: string, version: string) =>
  callVelvetSdk(() =>
    installPluginFromSource({ body: { sourceId, extensionId, version }, throwOnError: true })
  );
export const stagePluginFile = (envelope: ExtensionPackageEnvelope, installed: boolean) => {
  const body = { package: envelope, acknowledgeUnlistedSource: true as const };
  return installed
    ? callVelvetSdk(() =>
        upgradeExtension({ path: { extensionId: envelope.manifest.id }, body, throwOnError: true })
      )
    : callVelvetSdk(() => installExtension({ body, throwOnError: true }));
};
export const reviewPlugin = (installation: ExtensionInstallation, serverStorage = false) =>
  callVelvetSdk(() =>
    activateExtension({
      path: { extensionId: installation.manifest.id },
      body: {
        digest: installation.digest,
        ...(serverStorage ? { acknowledgeStorage: true } : {}),
        permissions: reviewedPluginPermissions(
          installation.manifest.id,
          installation.manifest.permissions,
          serverStorage
        ),
      },
      throwOnError: true,
    })
  );
// Retries an update that stopped after one of its migrations ran: the plugin is disabled at
// the new version, which is activated again with the grants it has.
export const retryPluginUpdate = (installation: ExtensionInstallation) =>
  callVelvetSdk(() =>
    activateExtension({
      path: { extensionId: installation.manifest.id },
      body: { digest: installation.digest, permissions: installation.grantedPermissions },
      throwOnError: true,
    })
  );
export const setPluginEnabled = (extensionId: string, enabled: boolean) =>
  callVelvetSdk(() =>
    (enabled ? enableExtension : disableExtension)({ path: { extensionId }, throwOnError: true })
  );
export const abortPluginInvocation = (installation: ExtensionInstallation) =>
  callVelvetSdk(() =>
    abortExtensionInvocation({
      path: { extensionId: installation.manifest.id },
      body: {
        expectedDigest: installation.digest,
        expectedUpdatedAt: installation.updatedAt,
        journalToken: installation.invocationRecovery!.journalToken!,
        acknowledgePreservedEffects: true,
      },
      throwOnError: true,
    })
  );
export const resolvePluginEventGap = (installation: ExtensionInstallation) =>
  callVelvetSdk(() =>
    resolveExtensionEventGap({
      path: { extensionId: installation.manifest.id },
      body: {
        expectedFirstEventDigest: installation.eventQueueGap!.firstEventDigest,
        acknowledgeDiscardedEvents: true,
      },
      throwOnError: true,
    })
  );
