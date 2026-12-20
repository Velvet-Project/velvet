import { t } from '@lingui/core/macro';

import type { ExtensionInstallation, ExtensionManifest } from '../velvet/generated';

/**
 * One declaration an update widens: what runs now, and what the update asks for. A limit or
 * budget is raised rather than added to: its single value goes from before to after.
 */
export interface PluginUpdateChange {
  label: string;
  before: string[];
  after: string[];
  added: string[];
  raised?: true;
}

const binaryUnits = ['bytes', 'KiB', 'MiB', 'GiB', 'TiB'];

const formatBytes = (value: number): string => {
  let unit = 0;
  let scaled = value;
  while (scaled >= 1024 && unit < binaryUnits.length - 1 && scaled % 1024 === 0) {
    scaled /= 1024;
    unit += 1;
  }
  return `${scaled} ${binaryUnits[unit]}`;
};

const formatSeconds = (value: number): string => t`${value} s`;

const formatCount = (value: number): string => String(value);

type Ceiling = [
  label: string,
  before: number | undefined,
  after: number | undefined,
  format: (value: number) => string,
];

/** A raised ceiling, or nothing when the update keeps or lowers it. */
const raisedCeiling = ([label, before, after, format]: Ceiling): PluginUpdateChange | null =>
  typeof after === 'number' && after > (before ?? 0)
    ? {
        label,
        before: typeof before === 'number' ? [format(before)] : [],
        after: [format(after)],
        added: [format(after)],
        raised: true,
      }
    : null;

const accountStorage = (manifest: ExtensionManifest): string[] => {
  const layout = manifest.privateStorage;
  if (!layout) return [];
  const directories = layout.directories.join(', ');
  return [
    t`Encrypted files for each account in ${directories}`,
    ...(layout.sidecars ? [t`Related files in ${layout.sidecars}`] : []),
    ...(layout.scheduled ? [t`Scheduled access to opted-in accounts in ${layout.scheduled}`] : []),
  ];
};

const contracts = (manifest: ExtensionManifest): string[] =>
  Object.entries(manifest.resourceContracts ?? {}).flatMap(([resource, names]) =>
    names.map((name) => `${resource}: ${name}`)
  );

const databaseRequirements = (manifest: ExtensionManifest): string[] =>
  (manifest.databaseRequirements ?? []).map((requirement) =>
    [requirement.driver, requirement.feature].filter(Boolean).join(' ')
  );

/**
 * What a staged update adds compared with the running installation, each authority-bearing
 * declaration before and after. Permissions compare with what was granted, the
 * rest with what the running version declared. Every enforced limit and budget is a ceiling, so a
 * higher one is listed as raised. Declarations the update does not widen are left out, so the
 * list is exactly what the review approves; it matches what Core sends to review.
 */
export const pluginUpdateChanges = (
  running: ExtensionInstallation,
  next: ExtensionManifest
): PluginUpdateChange[] => {
  const current = running.manifest;
  const rows: Array<[string, string[], string[]]> = [
    [t`Permissions`, running.grantedPermissions, next.permissions],
    [t`Event subscriptions`, current.events ?? [], next.events ?? []],
    [t`Tasks`, current.tasks ?? [], next.tasks ?? []],
    [t`Routes`, current.routes ?? [], next.routes ?? []],
    [t`Resources`, current.resources ?? [], next.resources ?? []],
    [t`Resource contracts`, contracts(current), contracts(next)],
    [
      t`Private account storage`,
      accountStorage(current),
      current.privateStorage && !next.privateStorage
        ? [t`Use the legacy account storage layout`]
        : accountStorage(next),
    ],
    [t`Identity URLs`, current.identityUrls ?? [], next.identityUrls ?? []],
    [
      t`Outbound hosts`,
      current.httpBroker?.allowedHosts ?? [],
      next.httpBroker?.allowedHosts ?? [],
    ],
    [
      t`Outbound methods`,
      current.httpBroker?.allowedMethods ?? [],
      next.httpBroker?.allowedMethods ?? [],
    ],
    [
      t`Credential handles`,
      current.httpBroker?.credentialHandles ?? [],
      next.httpBroker?.credentialHandles ?? [],
    ],
    [
      t`Provider endpoint hosts`,
      current.httpBroker?.providerEndpointHosts ? [t`allowed`] : [],
      next.httpBroker?.providerEndpointHosts ? [t`allowed`] : [],
    ],
    [t`Host brokers`, current.requiredBrokers ?? [], next.requiredBrokers ?? []],
    [t`Database requirements`, databaseRequirements(current), databaseRequirements(next)],
    [
      t`Sensitive data`,
      current.sensitiveData ? [t`handles sensitive data`] : [],
      next.sensitiveData ? [t`handles sensitive data`] : [],
    ],
  ];
  const broker = current.httpBroker;
  const nextBroker = next.httpBroker;
  const ceilings: Ceiling[] = [
    [t`Task timeout`, current.limits?.timeoutSeconds, next.limits?.timeoutSeconds, formatSeconds],
    [
      t`Concurrent tasks`,
      current.limits?.maxConcurrentTasks,
      next.limits?.maxConcurrentTasks,
      formatCount,
    ],
    [t`Event retries`, current.limits?.maxEventRetries, next.limits?.maxEventRetries, formatCount],
    [t`Storage`, current.limits?.maxStorageBytes, next.limits?.maxStorageBytes, formatBytes],
    [
      t`Response size`,
      current.limits?.maxResponseBytes,
      next.limits?.maxResponseBytes,
      formatBytes,
    ],
    [t`Outbound requests`, broker?.maxRequests, nextBroker?.maxRequests, formatCount],
    [t`Outbound request size`, broker?.maxRequestBytes, nextBroker?.maxRequestBytes, formatBytes],
    [
      t`Outbound response size`,
      broker?.maxResponseBytes,
      nextBroker?.maxResponseBytes,
      formatBytes,
    ],
    [t`Outbound timeout`, broker?.timeoutSeconds, nextBroker?.timeoutSeconds, formatSeconds],
    [t`Outbound redirects`, broker?.maxRedirects, nextBroker?.maxRedirects, formatCount],
  ];
  const widened: PluginUpdateChange[] = rows
    .map(([label, before, after]) => ({
      label,
      before,
      after,
      added: after.filter((value) => !before.includes(value)),
    }))
    .filter((row) => row.added.length > 0);
  return [
    ...widened,
    ...ceilings.map(raisedCeiling).filter((row): row is PluginUpdateChange => row !== null),
  ];
};

// A storage limit at or above this stands out in the review: the plugin chooses it itself, and
// its data shares the server's volume.
const largeStorageBytes = 1024 ** 3;

/** The storage limit a review should call out, formatted, or null when it is modest. */
export const largePluginStorage = (manifest: ExtensionManifest): string | null => {
  const limit = manifest.limits?.maxStorageBytes;
  return typeof limit === 'number' && limit >= largeStorageBytes ? formatBytes(limit) : null;
};

/**
 * What a first install asks for: the same comparison as an update, against an installation that
 * declares nothing. Permissions count as granted, because the review lists them as the grant itself.
 */
export const pluginInstallChanges = (next: ExtensionManifest): PluginUpdateChange[] => {
  const empty = {
    id: next.id,
    name: next.name,
    version: '',
    contractRange: next.contractRange,
    executable: next.executable,
    permissions: [],
    limits: {},
  } as unknown as ExtensionManifest;
  return pluginUpdateChanges(
    { manifest: empty, grantedPermissions: next.permissions } as unknown as ExtensionInstallation,
    next
  );
};

/**
 * What a reserved credential handle lets a plugin do, in the words an administrator approves.
 * A handle not listed has no plain-language reason; the review still lists it.
 */
const credentialHandlePurposes: Record<string, () => string> = {
  'provider-query-api-key': () => t`adds API Key support`,
};

/**
 * Why a staged update waits for approval, in plain words, for what it adds that Velvet can name:
 * a reserved credential handle the running version does not declare. Empty when nothing it adds
 * has a name, so the caller keeps its general wording.
 */
export const pluginUpdateReasons = (
  running: ExtensionInstallation,
  next: ExtensionManifest
): string[] => {
  const current = new Set(running.manifest.httpBroker?.credentialHandles ?? []);
  return (next.httpBroker?.credentialHandles ?? [])
    .filter((handle) => !current.has(handle) && credentialHandlePurposes[handle])
    .map((handle) => credentialHandlePurposes[handle]!());
};
