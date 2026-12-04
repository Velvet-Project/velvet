import { useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useSessionAuth } from '../../../app/context/SessionAuthProvider';
import {
  clientAppsQueryOptions,
  type ClientApp,
} from '../../../platform/query/clientAppsQueryOptions';
import { useIsVRHeadset } from './useVRHeadsetDetection';

export const WEBXR_PLAYER_CONTRACT = 'webxr-player-v1';
export const vrHubHref = (slug: string) => `/apps/${encodeURIComponent(slug)}/`;
export const vrHubSceneHref = (slug: string, sceneId: string) =>
  `${vrHubHref(slug)}?scene=${encodeURIComponent(sceneId)}`;

// A quiet immersive-vr probe for PC VR browsers that do not say "headset".
function useImmersiveVRSupport(enabled: boolean): boolean {
  const [supported, setSupported] = useState(false);
  useEffect(() => {
    if (!enabled || typeof navigator === 'undefined' || !navigator.xr) return;
    let live = true;
    navigator.xr.isSessionSupported('immersive-vr').then(
      (value) => live && setSupported(value),
      () => undefined
    );
    return () => {
      live = false;
    };
  }, [enabled]);
  return supported;
}

// Whether the entries could show; runs no query, so it needs no QueryClientProvider.
export function useVRHubEligible(): boolean {
  const { user } = useSessionAuth();
  const isHeadset = useIsVRHeadset();
  const xrCapable = useImmersiveVRSupport(!isHeadset && Boolean(user?.id));
  return Boolean(user?.id) && (isHeadset || xrCapable);
}

export function useVRHubApp(): ClientApp | null {
  const { user } = useSessionAuth();
  const canShow = useVRHubEligible();
  const apps = useQuery(clientAppsQueryOptions(user?.id, canShow));
  if (!canShow) return null;
  return apps.data?.find((app) => app.contract === WEBXR_PLAYER_CONTRACT) ?? null;
}
