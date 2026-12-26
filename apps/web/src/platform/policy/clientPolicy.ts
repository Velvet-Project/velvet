export type ClientDeviceClass = 'web' | 'ios' | 'android' | 'tv' | 'xr' | 'protocol' | 'unknown';

// Every Web page is the web device class; headsets play through the DeoVR app.
export const resolveBrowserDeviceClass = (): ClientDeviceClass => 'web';

export interface ClientPolicyRules {
  imagesAllowed: boolean;
  galleriesAllowed: boolean;
  originalMediaAllowed: boolean;
  downloadsAllowed: boolean;
  offlineStorageAllowed: boolean;
  castingAllowed: boolean;
  externalPlaybackAllowed: boolean;
  immersivePlaybackAllowed: boolean;
  passthroughAllowed: boolean;
  mixedRealityAllowed: boolean;
  spatialSensingAllowed: boolean;
  interactiveDevicesAllowed: boolean;
  maxDownloadItems: number;
  maxDownloadBytes: number;
  downloadRetentionHours: number;
  maxPlaybackWidth: number;
  maxPlaybackHeight: number;
  maxPlaybackBitrate: number;
  /** Largest flat conversion by height: -1 Auto, 0 no limit. Absent on older servers. */
  maxTranscodeHeight?: number;
  /** Largest VR conversion by width: -1 Auto, 0 no limit. Absent on older servers. */
  maxVRTranscodeWidth?: number;
  allowedRenditionClasses: Array<'stream' | 'original' | 'offline'>;
}

export interface EffectiveClientPolicy {
  version: 'v1';
  environment: 'production' | 'demo';
  revision: number;
  expiresAt: string;
  cacheTtlSeconds: number;
  appliedScopes: string[];
  rules: ClientPolicyRules;
}

export type ClientPolicyPatch = Partial<ClientPolicyRules>;

export interface ClientPolicyScope {
  environment: 'production' | 'demo';
  kind: 'installation' | 'library' | 'role' | 'subject' | 'device_class';
  id: string;
  policy: ClientPolicyPatch;
  revision: number;
  createdAt: string;
  updatedAt: string;
}

const booleanFields = [
  'imagesAllowed',
  'galleriesAllowed',
  'originalMediaAllowed',
  'downloadsAllowed',
  'offlineStorageAllowed',
  'castingAllowed',
  'externalPlaybackAllowed',
  'immersivePlaybackAllowed',
  'passthroughAllowed',
  'mixedRealityAllowed',
  'spatialSensingAllowed',
  'interactiveDevicesAllowed',
] as const;

const positiveNumberFields = [
  'maxDownloadItems',
  'maxDownloadBytes',
  'downloadRetentionHours',
  'maxPlaybackWidth',
  'maxPlaybackHeight',
  'maxPlaybackBitrate',
] as const;

export const parseEffectiveClientPolicy = (value: unknown): EffectiveClientPolicy => {
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    throw new Error('Invalid client policy response');
  }
  const input = value as Record<string, unknown>;
  const rules = input.rules as Record<string, unknown> | undefined;
  if (
    input.version !== 'v1' ||
    (input.environment !== 'production' && input.environment !== 'demo') ||
    // Core's clock in nanoseconds, above Number.MAX_SAFE_INTEGER.
    !Number.isInteger(input.revision) ||
    Number(input.revision) < 0 ||
    typeof input.expiresAt !== 'string' ||
    !Number.isSafeInteger(input.cacheTtlSeconds) ||
    Number(input.cacheTtlSeconds) < 1 ||
    Number(input.cacheTtlSeconds) > 300 ||
    !Array.isArray(input.appliedScopes) ||
    !rules
  ) {
    throw new Error('Invalid client policy response');
  }
  for (const field of booleanFields) {
    if (typeof rules[field] !== 'boolean') throw new Error('Invalid client policy response');
  }
  for (const field of positiveNumberFields) {
    if (!Number.isSafeInteger(rules[field]) || Number(rules[field]) < 1) {
      throw new Error('Invalid client policy response');
    }
  }
  if (
    !Array.isArray(rules.allowedRenditionClasses) ||
    rules.allowedRenditionClasses.length < 1 ||
    rules.allowedRenditionClasses.some(
      (item) => item !== 'stream' && item !== 'original' && item !== 'offline'
    ) ||
    Number.isNaN(Date.parse(input.expiresAt))
  ) {
    throw new Error('Invalid client policy response');
  }
  return value as EffectiveClientPolicy;
};

export const fetchEffectiveClientPolicy = async (
  libraryId = '',
  signal?: AbortSignal,
  deviceClass: ClientDeviceClass = resolveBrowserDeviceClass()
): Promise<EffectiveClientPolicy> => {
  const query = new URLSearchParams({ deviceClass });
  if (libraryId) query.set('libraryId', libraryId);
  const response = await fetch(`/api/v1/client-policy?${query}`, {
    signal,
    headers: { Accept: 'application/json', 'Velvet-Device-Class': deviceClass },
  });
  if (!response.ok) throw new Error('Client policy could not be loaded');
  return parseEffectiveClientPolicy(await response.json());
};

export const isClientPolicyFresh = (policy: EffectiveClientPolicy | null): boolean =>
  policy !== null && Date.parse(policy.expiresAt) > Date.now();

export const purgeDisallowedImageCaches = async (): Promise<void> => {
  if (!('caches' in window)) return;
  const names = await window.caches.keys();
  await Promise.all(
    names.map(async (name) => {
      const cache = await window.caches.open(name);
      const requests = await cache.keys();
      await Promise.all(
        requests
          .filter(({ url }) =>
            /\/(?:images|galleries|artwork|generated-assets)\//.test(new URL(url).pathname)
          )
          .map((request) => cache.delete(request))
      );
    })
  );
};
