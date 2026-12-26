import React from 'react';
import { useQuery } from '@tanstack/react-query';
import { useSessionAuth } from './SessionAuthProvider';
import { observeOfflinePolicy } from '../../modules/user-data/accountSync';
import {
  isClientPolicyFresh,
  purgeDisallowedImageCaches,
  resolveBrowserDeviceClass,
  type ClientDeviceClass,
  type EffectiveClientPolicy,
} from '../../platform/policy/clientPolicy';
import { effectiveClientPolicyQueryOptions } from '../../platform/query/clientPolicyQueryOptions';
import { accountSubject } from '../../platform/query/accountSubject';
import {
  revokeQueryPersistence,
  setQueryPersistenceAllowed,
} from '../../platform/query/persistence';
import { appRouter } from '../../platform/router/appRouter';
import { librariesQueryOptions, resolveLibraryId } from '../../platform/velvet/librarySelection';

interface ClientPolicyContextValue {
  policy: EffectiveClientPolicy | null;
  isReady: boolean;
  imagesAllowed: boolean;
  downloadsAllowed: boolean;
  galleriesAllowed: boolean;
  offlineStorageAllowed: boolean;
  castingAllowed: boolean;
  externalPlaybackAllowed: boolean;
  immersivePlaybackAllowed: boolean;
  passthroughAllowed: boolean;
  mixedRealityAllowed: boolean;
  spatialSensingAllowed: boolean;
  interactiveDevicesAllowed: boolean;
}

const defaultClientPolicyContext: ClientPolicyContextValue =
  import.meta.env.MODE === 'test'
    ? {
        policy: null,
        isReady: true,
        imagesAllowed: true,
        downloadsAllowed: true,
        galleriesAllowed: true,
        offlineStorageAllowed: true,
        castingAllowed: true,
        externalPlaybackAllowed: true,
        immersivePlaybackAllowed: true,
        passthroughAllowed: true,
        mixedRealityAllowed: true,
        spatialSensingAllowed: true,
        interactiveDevicesAllowed: true,
      }
    : {
        policy: null,
        isReady: false,
        imagesAllowed: false,
        downloadsAllowed: false,
        galleriesAllowed: false,
        offlineStorageAllowed: false,
        castingAllowed: false,
        externalPlaybackAllowed: false,
        immersivePlaybackAllowed: false,
        passthroughAllowed: false,
        mixedRealityAllowed: false,
        spatialSensingAllowed: false,
        interactiveDevicesAllowed: false,
      };

const ClientPolicyContext = React.createContext<ClientPolicyContextValue>(
  defaultClientPolicyContext
);

const effectivePolicyValue = (
  policy: EffectiveClientPolicy | null,
  isReady: boolean
): ClientPolicyContextValue => {
  const fresh = isClientPolicyFresh(policy);
  return {
    policy,
    isReady,
    imagesAllowed: fresh && policy?.rules.imagesAllowed === true,
    downloadsAllowed:
      fresh &&
      policy?.rules.downloadsAllowed === true &&
      policy.rules.originalMediaAllowed === true,
    galleriesAllowed: fresh && policy?.rules.galleriesAllowed === true,
    offlineStorageAllowed: fresh && policy?.rules.offlineStorageAllowed === true,
    castingAllowed: fresh && policy?.rules.castingAllowed === true,
    externalPlaybackAllowed: fresh && policy?.rules.externalPlaybackAllowed === true,
    immersivePlaybackAllowed: fresh && policy?.rules.immersivePlaybackAllowed === true,
    passthroughAllowed: fresh && policy?.rules.passthroughAllowed === true,
    mixedRealityAllowed: fresh && policy?.rules.mixedRealityAllowed === true,
    spatialSensingAllowed: fresh && policy?.rules.spatialSensingAllowed === true,
    interactiveDevicesAllowed: fresh && policy?.rules.interactiveDevicesAllowed === true,
  };
};

const useCurrentDeviceClass = (): ClientDeviceClass =>
  React.useSyncExternalStore(
    (onStoreChange) => appRouter.subscribe('onResolved', onStoreChange),
    () => resolveBrowserDeviceClass(),
    () => 'web'
  );

export const ClientPolicyProvider: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const { isAuthenticated, isLoading: isSessionLoading, user } = useSessionAuth();
  const deviceClass = useCurrentDeviceClass();
  const subject = accountSubject(user) ?? '';
  const libraryQuery = useQuery({
    ...librariesQueryOptions(),
    enabled: isAuthenticated,
  });
  const libraryId = resolveLibraryId(libraryQuery.data);
  const previousSubject = React.useRef<string | null>(null);
  React.useLayoutEffect(() => {
    if (isSessionLoading) return;
    // Another library or device class of the same account deletes nothing here: each saved library
    // is checked against its own policy, and the effect below acts once the new policy is known.
    if (previousSubject.current !== null && previousSubject.current !== subject)
      void revokeQueryPersistence(subject || null);
    previousSubject.current = subject;
  }, [isSessionLoading, subject]);
  const query = useQuery({
    ...effectiveClientPolicyQueryOptions(libraryId, deviceClass, subject),
    enabled: isAuthenticated && libraryQuery.isSuccess,
  });
  const policy = isAuthenticated ? (query.data ?? null) : null;
  React.useLayoutEffect(() => {
    observeOfflinePolicy(policy, subject || null);
  }, [policy, subject]);
  const value = React.useMemo(
    () => effectivePolicyValue(policy, !isAuthenticated || policy !== null || query.isSuccess),
    [isAuthenticated, policy, query.isSuccess]
  );

  React.useEffect(() => {
    document.documentElement.dataset.velvetImagesAllowed = value.imagesAllowed ? 'true' : 'false';
    if (!value.imagesAllowed) {
      void purgeDisallowedImageCaches();
    }
  }, [policy?.revision, value.imagesAllowed]);

  React.useEffect(() => {
    if (isSessionLoading || (isAuthenticated && (libraryQuery.isPending || query.isPending)))
      return;
    const allowed =
      value.isReady && value.offlineStorageAllowed && Boolean(subject) && Boolean(libraryId);
    void setQueryPersistenceAllowed(
      allowed,
      allowed && value.policy
        ? { expiresAt: value.policy.expiresAt, deviceClass, subject, libraryId }
        : undefined
    );
  }, [
    deviceClass,
    isAuthenticated,
    isSessionLoading,
    libraryQuery.isPending,
    query.isPending,
    libraryId,
    subject,
    value.isReady,
    value.offlineStorageAllowed,
    value.policy,
  ]);

  return <ClientPolicyContext.Provider value={value}>{children}</ClientPolicyContext.Provider>;
};

// eslint-disable-next-line react-refresh/only-export-components
export const useClientPolicy = (): ClientPolicyContextValue =>
  React.useContext(ClientPolicyContext);

// Library policy overrides are resolved separately so a restrictive library never flashes or
// preloads media under the broader installation policy while navigation is settling.
// eslint-disable-next-line react-refresh/only-export-components
export const useScopedClientPolicy = (
  libraryId: string,
  deviceClass: ClientDeviceClass = 'web'
): ClientPolicyContextValue => {
  const inherited = useClientPolicy();
  const { isAuthenticated, user } = useSessionAuth();
  const query = useQuery({
    ...effectiveClientPolicyQueryOptions(libraryId, deviceClass, accountSubject(user)),
    enabled: isAuthenticated && Boolean(libraryId),
  });
  const value = React.useMemo(
    () =>
      libraryId && isAuthenticated
        ? effectivePolicyValue(query.data ?? null, query.isSuccess)
        : inherited,
    [inherited, isAuthenticated, libraryId, query.data, query.isSuccess]
  );

  React.useEffect(() => {
    if (libraryId && !value.imagesAllowed) void purgeDisallowedImageCaches();
  }, [libraryId, value.imagesAllowed, value.policy?.revision]);

  return value;
};
