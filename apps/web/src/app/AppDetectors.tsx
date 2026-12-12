import React, { useEffect } from 'react';
import { Navigate, useLocation } from '@tanstack/react-router';
import { useJellyfinMode } from '../modules/jellyfin/hooks/useJellyfinMode';
import { useVRHeadsetDetection } from '../modules/webxr/hooks/useVRHeadsetDetection';

const debugLog = (...args: unknown[]) => {
  if (import.meta.env.DEV) {
    console.log(...args);
  }
};

const VRModeDetector: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const location = useLocation();

  useEffect(() => {
    const params = new URLSearchParams(location.searchStr);
    const vrParam = params.get('vr');

    if (vrParam === '1' || vrParam === 'true') {
      localStorage.setItem('vr_mode', 'true');
      debugLog('🎮 VR mode enabled via URL param');
    } else if (vrParam === '0' || vrParam === 'false') {
      localStorage.removeItem('vr_mode');
      debugLog('🎮 VR mode disabled via URL param');
    }
  }, [location.searchStr]);

  return <>{children}</>;
};

const VRHeadsetDetector: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  useVRHeadsetDetection();
  return <>{children}</>;
};

const JellyfinModeDetector: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const { isJellyfinMode, isMobileApp } = useJellyfinMode();
  const location = useLocation();

  if (isJellyfinMode || isMobileApp) {
    const path = location.pathname.toLowerCase();
    const isJellyfinRoute = path.startsWith('/jellyfin') || path === '/jellyfin-login';
    const isSceneRoute = path.startsWith('/scene/') || path.startsWith('/film/');

    if (!isJellyfinRoute && !isSceneRoute && path === '/') {
      return <Navigate to="/jellyfin-login" replace />;
    }
  }

  return <>{children}</>;
};

export const AppDetectors: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  return (
    <VRModeDetector>
      <VRHeadsetDetector>
        <JellyfinModeDetector>{children}</JellyfinModeDetector>
      </VRHeadsetDetector>
    </VRModeDetector>
  );
};
