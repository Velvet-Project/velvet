import React, { useCallback, useEffect, useRef, useState } from 'react';
import { useSettings } from '../app/context/SettingsProvider';
import { useClientPolicy } from '../app/context/ClientPolicyProvider';
import { useReducedMotion } from '../platform/velvet/webMotionPolicy';
import { useSharedMediaQuery } from '../hooks/useSharedMediaQuery';
import { reducedDataPreferred } from '../modules/scrubber-priority/useScrubberPriority';
import ScenePreviewVideo from './ScenePreviewVideo';
import LazySceneStreamPreview from './LazySceneStreamPreview';

import { GENERATED_CONTENT_URL } from '../platform/velvet/generatedAssetContent';
import type { PreviewEye } from './scenePreviewSelection';

export const useSceneCardPreview = (
  url: string | null | undefined,
  allowed = true,
  suspended = false,
  /**
   * Streaming from the scrubbed position. A stereo display (a VR device) plays the stream whole;
   * a flat one shows the eye the server chose.
   */
  continuation?: {
    sceneId: string;
    timelineUrl: string;
    positionMs: number;
    display?: 'flat' | 'stereo';
  },
  /** Shows only this eye of a stereo-packed preview clip (see selectScenePreview). */
  eye?: PreviewEye
) => {
  const { videoPreviewEnabled, blurImagesEnabled } = useSettings();
  const { imagesAllowed } = useClientPolicy();
  const reducedMotion = useReducedMotion();
  const canHover = useSharedMediaQuery('(hover: hover) and (pointer: fine)');
  const [hovered, setHovered] = useState(false);
  const [focused, setFocused] = useState(false);
  const [dismissed, setDismissed] = useState(false);
  const pointerFocus = useRef(false);
  const [readyUrl, setReadyUrl] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);
  const manualPreviewAllowed = allowed && imagesAllowed && !blurImagesEnabled;
  const eligible =
    manualPreviewAllowed &&
    videoPreviewEnabled &&
    !suspended &&
    !reducedMotion &&
    Boolean((url && GENERATED_CONTENT_URL.test(url)) || continuation);
  const active = eligible && ((hovered && canHover) || focused) && !dismissed;
  const onFailure = useCallback(() => setFailed(true), []);

  useEffect(() => {
    if (!active) return;
    const escape = (event: KeyboardEvent) => {
      if (
        event.key === 'Escape' &&
        !event.defaultPrevented &&
        !(
          event.target instanceof Element &&
          event.target.closest('[role="dialog"],[role="menu"],dialog')
        )
      ) {
        setDismissed(true);
      }
    };
    window.addEventListener('keydown', escape);
    return () => window.removeEventListener('keydown', escape);
  }, [active]);

  const onKeyboardIntent = useCallback(() => {
    pointerFocus.current = false;
  }, []);
  useEffect(
    () => () => document.removeEventListener('keydown', onKeyboardIntent, true),
    [onKeyboardIntent]
  );

  useEffect(() => {
    setReadyUrl(null);
    setFailed(false);
    if (!active || document.hidden || reducedDataPreferred()) return;
    // Scrubbing already establishes intent. Only a fresh hover needs the delay.
    const timeline = continuation?.timelineUrl;
    if (timeline) setReadyUrl(timeline);
    const timeout = timeline ? undefined : window.setTimeout(() => setReadyUrl(url ?? null), 200);
    const onVisibilityChange = () => {
      if (document.hidden) {
        setHovered(false);
        setFocused(false);
      }
    };
    // Do not start or keep a pointer preview while the page moves under it.
    const onScroll = () => setHovered(false);
    document.addEventListener('scroll', onScroll, true);
    document.addEventListener('visibilitychange', onVisibilityChange);
    return () => {
      window.clearTimeout(timeout);
      document.removeEventListener('scroll', onScroll, true);
      document.removeEventListener('visibilitychange', onVisibilityChange);
    };
  }, [active, url, continuation?.timelineUrl]);

  return {
    manualPreviewAllowed,
    interactions: {
      onPointerEnter: (event: React.PointerEvent<HTMLElement>) => {
        if (event.pointerType === 'touch' || !canHover || document.hidden) return;
        setHovered(true);
        setDismissed(false);
      },
      onPointerLeave: () => {
        setHovered(false);
      },
      onPointerDown: (event: React.PointerEvent<HTMLElement>) => {
        pointerFocus.current = true;
        // Touch focus may arrive after pointerup. Listen only after a pointer interaction.
        document.addEventListener('keydown', onKeyboardIntent, { capture: true, once: true });
        if (event.pointerType === 'touch') {
          setHovered(false);
          setFocused(false);
        }
      },
      onPointerCancel: () => {
        setHovered(false);
      },
      onFocus: () => {
        if (document.hidden || pointerFocus.current) return;
        setFocused(true);
        setDismissed(false);
      },
      onBlur: (event: React.FocusEvent<HTMLElement>) => {
        if (!event.currentTarget.contains(event.relatedTarget)) setFocused(false);
      },
      onKeyDown: (event: React.KeyboardEvent<HTMLElement>) => {
        if (event.key === 'Escape') setDismissed(true);
      },
    },
    preview:
      active && readyUrl && !failed ? (
        continuation ? (
          <LazySceneStreamPreview {...continuation} onFailure={onFailure} />
        ) : url && readyUrl === url ? (
          <ScenePreviewVideo key={url} url={url} onFailure={onFailure} eye={eye} />
        ) : null
      ) : null,
  };
};
