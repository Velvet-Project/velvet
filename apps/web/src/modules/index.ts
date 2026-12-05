export const MODULE_NAME = {
  browse: 'browse',
  help: 'help',
  interactive: 'interactive',
  webxr: 'webxr',
  playback: 'playback',
  search: 'search',
  userData: 'user-data',
  jellyfin: 'jellyfin',
} as const;

export type ModuleName = (typeof MODULE_NAME)[keyof typeof MODULE_NAME];

export { HELP_MODULE_NAME } from './help';
export { WEBXR_MODULE_NAME } from './webxr';
export { PLAYBACK_MODULE_NAME } from './playback';
export { MODULE_REGISTRY, isModuleEnabled, getModuleRecord } from './registry';

export * as browse from './browse/sceneBrowseRouteState';
export * as help from './help';
export * as search from './search/searchSession';
export * as searchRoute from './search/searchRoute';
export * as jellyfin from './jellyfin';
export * as webxr from './webxr';
export { localUserDataCollections, LOCAL_USER_DATA_COLLECTION_KEYS } from './user-data';
export { resolveUserDataHome, type UserDataHome } from './user-data/userDataHome';
export { bootstrapUserDataModule, USER_DATA_EXTENSION_ID } from './user-data/module';

// Browser-safe plugin availability and host contracts.
export * as plugins from '../plugins';
