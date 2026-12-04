import type { ExtensionInstallation, ExtensionPermission } from '../velvet/generated';

export const USER_DATA_PLUGIN_ID = 'app.velvetproject.user-data';
export const USER_DATA_STORE_PERMISSION: ExtensionPermission = 'user-data:store';

/** Activation defaults to browser storage; server storage is a separate admin choice. */
export const reviewedPluginPermissions = <Permission extends string>(
  id: string,
  permissions: Permission[],
  serverStorage = false
): Permission[] =>
  id === USER_DATA_PLUGIN_ID && !serverStorage
    ? permissions.filter((permission) => permission !== USER_DATA_STORE_PERMISSION)
    : permissions;

export const pluginServerStorageSelected = (installation: ExtensionInstallation): boolean =>
  installation.manifest.id === USER_DATA_PLUGIN_ID &&
  (installation.userDataStorage === 'server' ||
    (!installation.userDataStorage &&
      installation.grantedPermissions?.includes(USER_DATA_STORE_PERMISSION)));
