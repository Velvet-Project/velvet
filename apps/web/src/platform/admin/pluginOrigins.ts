import type { ExtensionOrigin, PluginSource } from '../velvet/generated';

// Official and bundled packages are first party; everything else is third party.
export const firstPartyOrigin = (origin: ExtensionOrigin): boolean =>
  origin.kind === 'official' || origin.kind === 'bundled';

// Core updates an installation only from a source of its own origin class, so
// the admin never offers another class's version as an update.
export const sourceCanUpdate = (
  source: Pick<PluginSource, 'official' | 'bundled'> | undefined,
  origin: ExtensionOrigin | undefined
): boolean =>
  !origin ||
  (source !== undefined && Boolean(source.official || source.bundled) === firstPartyOrigin(origin));
