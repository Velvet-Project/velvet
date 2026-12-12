import { HELP_MODULE_NAME } from './help';
import { WEBXR_MODULE_NAME } from './webxr';

export type ModuleRegistryName =
  | 'browse'
  | 'help'
  | 'interactive'
  | 'webxr'
  | 'playback'
  | 'search'
  | 'user-data'
  | 'jellyfin'
  | 'plugins';

export interface ModuleRegistryRecord {
  name: ModuleRegistryName;
  enabled: boolean;
  description: string;
  routeScopes?: string[];
}

export const MODULE_REGISTRY: ModuleRegistryRecord[] = [
  {
    name: 'browse',
    enabled: true,
    description: 'Browse contracts for scenes, performers, studios, and tags.',
    routeScopes: [
      '/scenes',
      '/films',
      '/performers',
      '/studios',
      '/categories',
      '/tags',
      '/images',
      '/galleries',
    ],
  },
  {
    name: HELP_MODULE_NAME,
    enabled: true,
    description: 'Guided help tour launcher and walkthrough steps.',
  },
  {
    name: 'interactive',
    enabled: true,
    description: 'Interactive device drivers and playback safety.',
  },
  {
    name: WEBXR_MODULE_NAME,
    enabled: true,
    description: 'Headset detection and the DeoVR protocol adapter.',
  },
  {
    name: 'playback',
    enabled: true,
    description: 'Scene playback orchestration and player surfaces.',
    routeScopes: ['/scene'],
  },
  {
    name: 'search',
    enabled: true,
    description: 'Search contracts, session state, and result hydration.',
    routeScopes: ['/search'],
  },
  {
    name: 'user-data',
    enabled: true,
    description: 'User persistence adapters and settings/history collections.',
  },
  {
    name: 'jellyfin',
    enabled: true,
    description: 'Jellyfin/Emby API compatibility endpoints and TV/web client helpers.',
    routeScopes: ['/jellyfin-login', '/jellyfin', '/emby'],
  },
  {
    name: 'plugins',
    enabled: true,
    description:
      'Server-side runtime for mounted external plugins with browser-safe availability reporting.',
  },
];

export const isModuleEnabled = (name: ModuleRegistryName): boolean =>
  MODULE_REGISTRY.some((entry) => entry.name === name && entry.enabled);

export const getModuleRecord = (name: ModuleRegistryName): ModuleRegistryRecord | undefined =>
  MODULE_REGISTRY.find((entry) => entry.name === name);
