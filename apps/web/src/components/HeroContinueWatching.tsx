// src/components/HeroContinueWatching.tsx
import React from 'react';
import { Link } from '@tanstack/react-router';
import { PlayIcon, InformationCircleIcon } from '@heroicons/react/24/solid';
import { t } from '@lingui/core/macro';

import { useAppScrollSurface } from '../app/context/AppScrollSurfaceContext';
import { useClientPolicy } from '../app/context/ClientPolicyProvider';
import { useAppLocale } from '../i18n/LinguiAppProvider';
import { useDiscreetMode } from '../modules/discreet/discreetMode';
import type { SceneWithPlaybackProgress } from '../modules/homepage/homeFeed';
import { useReducedMotion } from '../platform/velvet/webMotionPolicy';
import { useSceneCoverDisplay } from '../platform/velvet/sceneCoverDisplay';
import PolicyImage from './PolicyImage';
import SmartImage from './SmartImage';
import { toCanonicalScene } from './sceneCardScene';

interface HeroContinueWatchingProps {
  scene: SceneWithPlaybackProgress | null;
  actions?: React.ReactNode;
}

const formatDuration = (seconds: number): string => {
  const h = Math.floor(seconds / 3600);
  const m = Math.floor((seconds % 3600) / 60);
  const s = Math.floor(seconds % 60);
  if (h > 0) return `${h}:${m.toString().padStart(2, '0')}:${s.toString().padStart(2, '0')}`;
  return `${m}:${s.toString().padStart(2, '0')}`;
};

const isKnownDuration = (seconds: number): boolean => Number.isFinite(seconds) && seconds > 0;

function useHeroBackdropMotion(surface: HTMLElement | null, enabled: boolean) {
  const parallaxRef = React.useRef<HTMLDivElement>(null);
  const driftRef = React.useRef<HTMLDivElement>(null);

  React.useLayoutEffect(() => {
    const layer = parallaxRef.current;
    const driftLayer = driftRef.current;
    const banner = layer?.parentElement;
    if (
      !enabled ||
      !surface ||
      !layer ||
      !driftLayer ||
      !banner ||
      typeof driftLayer.animate !== 'function' ||
      typeof IntersectionObserver !== 'function'
    )
      return;

    let visible = false;
    let running = false;
    let drift: Animation | undefined;
    let frame: number | undefined;

    const onScroll = () => {
      if (frame !== undefined) return;
      frame = requestAnimationFrame(() => {
        frame = undefined;
        const offset = Math.max(0, surface.scrollTop) * 0.3;
        // The inner layer extends 30% above the banner to cover this entire translation.
        layer.style.transform = `translate3d(0, min(${offset}px, 30%), 0)`;
      });
    };

    const stop = () => {
      running = false;
      surface.removeEventListener('scroll', onScroll);
      if (frame !== undefined) cancelAnimationFrame(frame);
      frame = undefined;
      layer.style.willChange = driftLayer.style.willChange = '';
    };

    const reset = () => {
      stop();
      drift?.cancel();
      drift = undefined;
      delete layer.dataset.parallax;
      layer.style.transform = '';
    };

    const syncMotion = () => {
      const shouldRun = visible && !document.hidden;
      if (running === shouldRun) return;
      if (!shouldRun) {
        stop();
        drift?.pause();
        return;
      }

      running = true;
      layer.dataset.parallax = '';
      layer.style.willChange = driftLayer.style.willChange = 'transform';
      if (drift) {
        drift.play();
      } else {
        drift = driftLayer.animate(
          [
            { transform: 'translateX(-1%) scale(1.03)' },
            { transform: 'translateX(1%) scale(1.08)' },
          ],
          { duration: 25_000, direction: 'alternate', easing: 'ease-in-out', iterations: Infinity }
        );
      }
      surface.addEventListener('scroll', onScroll, { passive: true });
      onScroll();
    };

    const observer = new IntersectionObserver(
      (entries) => {
        visible = entries.at(-1)?.isIntersecting ?? false;
        syncMotion();
      },
      { root: surface }
    );
    observer.observe(banner);
    document.addEventListener('visibilitychange', syncMotion);

    return () => {
      observer.disconnect();
      document.removeEventListener('visibilitychange', syncMotion);
      reset();
    };
  }, [enabled, surface]);

  return { parallaxRef, driftRef };
}

/**
 * The banner behind the hero's text: the scene's cover through the same display rules as its
 * card (a ready cover, else the backup still while the server holds the cover), and the
 * placeholder when there is neither or the picture fails to load. The content endpoint serves one
 * size, so the banner crops that cover; the gradients above it keep the text readable.
 */
const HeroBackdrop: React.FC<{ scene: SceneWithPlaybackProgress; imagesAllowed: boolean }> = ({
  scene,
  imagesAllowed,
}) => {
  const canonical = React.useMemo(() => toCanonicalScene(scene), [scene]);
  const { display, onError: onBackupError } = useSceneCoverDisplay(canonical);
  const [failedCover, setFailedCover] = React.useState('');

  if (display.kind === 'placeholder' || display.url === failedCover) {
    return <SmartImage src="/placeholder.svg" alt="" className="h-full w-full object-cover" />;
  }
  return (
    <PolicyImage
      key={display.url}
      src={display.url}
      allowed={imagesAllowed}
      alt=""
      data-testid="hero-backdrop"
      data-cover={display.kind}
      loading="eager"
      fetchPriority="high"
      decoding="async"
      onError={display.kind === 'backup' ? onBackupError : () => setFailedCover(display.url)}
      className="h-full w-full object-cover object-top"
    />
  );
};

const HeroContinueWatching: React.FC<HeroContinueWatchingProps> = ({ scene, actions }) => {
  useAppLocale();
  const surface = useAppScrollSurface();
  const { imagesAllowed } = useClientPolicy();
  const discreet = useDiscreetMode();
  const reducedMotion = useReducedMotion();
  const animateBackdrop = Boolean(scene && imagesAllowed && !discreet && !reducedMotion);
  const { parallaxRef, driftRef } = useHeroBackdropMotion(surface, animateBackdrop);

  if (!scene) return null;

  const progress = scene._playbackProgress;
  const savedDuration = progress?.durationSeconds ?? 0;
  const durationSeconds = isKnownDuration(savedDuration)
    ? savedDuration
    : (scene.files?.find((file) => isKnownDuration(file.duration))?.duration ?? 0);
  const savedPosition = progress?.positionSeconds ?? 0;
  const positionSeconds = Number.isFinite(savedPosition)
    ? Math.min(durationSeconds, Math.max(0, savedPosition))
    : 0;
  const studioName = scene.studio?.name?.trim() || t`Unknown Studio`;
  const performers = scene.performers ?? [];
  const performerNames = performers
    .slice(0, 3)
    .map((performer) => performer.name?.trim() || t`Unknown Performer`)
    .join(', ');
  const watchedFraction = durationSeconds > 0 ? positionSeconds / durationSeconds : 0;
  const remainingSeconds = durationSeconds - positionSeconds;
  const remainingMinutes = Math.ceil(remainingSeconds / 60);
  const remainingDuration = formatDuration(remainingSeconds);
  const totalDuration = formatDuration(durationSeconds);
  const remainingLabel =
    positionSeconds < 30 && remainingSeconds > 0
      ? totalDuration
      : remainingMinutes * 60 > durationSeconds
        ? t`${remainingDuration} remaining of ${totalDuration}`
        : t`${remainingMinutes} min remaining of ${totalDuration}`;

  // The banner's aspect is a minimum height, not a crop: the spacer and the content
  // share one grid cell, so a long title, a narrow screen or a large text setting makes the hero
  // taller instead of cutting its text. The cover and its gradients fill whatever height results.
  return (
    <section className="relative mb-6 grid w-full grid-cols-1 overflow-hidden rounded-xl bg-noir-900">
      <div ref={parallaxRef} className="group/hero pointer-events-none absolute inset-0">
        <div ref={driftRef} className="absolute inset-0 group-data-[parallax]/hero:-top-[30%]">
          <HeroBackdrop scene={scene} imagesAllowed={imagesAllowed} />
        </div>
      </div>
      {/* Gradient overlays keep the text readable over any cover. */}
      <div className="absolute inset-0 bg-gradient-to-r from-noir-950/90 via-noir-950/60 to-transparent rtl:bg-gradient-to-l" />
      <div className="absolute inset-0 bg-gradient-to-t from-noir-950/80 via-transparent to-transparent" />
      <div
        aria-hidden="true"
        data-testid="hero-min-height"
        className="col-start-1 row-start-1 aspect-[21/9] sm:aspect-[3/1] lg:aspect-[4/1]"
      />

      <div
        data-testid="hero-content"
        className="relative col-start-1 row-start-1 flex min-w-0 flex-col self-end p-4 sm:p-6 lg:p-8"
      >
        <p className="text-pearl-400 text-xs sm:text-sm font-medium">{t`Continue Watching`}</p>
        <h2
          className="mt-1 max-w-3xl line-clamp-2 break-words font-display text-lg font-bold leading-snug text-pearl-50 sm:text-2xl lg:text-3xl"
          title={scene.title}
        >
          <bdi>{scene.title}</bdi>
        </h2>

        <p className="mt-2 max-w-3xl truncate text-pearl-300 text-xs sm:text-sm">
          <bdi>{studioName}</bdi>
          {performerNames && (
            <>
              <span className="mx-2 text-pearl-600" aria-hidden="true">
                |
              </span>
              <bdi>{performerNames}</bdi>
            </>
          )}
        </p>

        {durationSeconds > 0 && <p className="mt-1 text-pearl-400 text-xs">{remainingLabel}</p>}

        <div className="mt-4 flex flex-wrap items-center gap-3">
          <Link
            to="/scene/$id"
            params={{ id: scene.id }}
            className="inline-flex items-center gap-2 px-5 py-2.5 bg-pearl-50 text-noir-950 rounded-lg font-semibold text-sm hover:bg-pearl-200 transition-colors min-h-[44px]"
            aria-label={t`Resume`}
          >
            <PlayIcon className="h-5 w-5" />
            {t`Resume`}
          </Link>
          <Link
            to="/scene/$id"
            params={{ id: scene.id }}
            className="inline-flex items-center gap-2 px-5 py-2.5 bg-noir-700/60 text-pearl-50 rounded-lg font-semibold text-sm hover:bg-noir-600/60 transition-colors border border-noir-600/50 min-h-[44px]"
            aria-label={t`Details`}
          >
            <InformationCircleIcon className="h-5 w-5" />
            {t`Details`}
          </Link>
          {actions}
        </div>

        <div
          className="mt-4 w-full h-1 bg-noir-950/80 rounded-full overflow-hidden"
          role="progressbar"
          aria-label={t`Watched`}
          aria-valuenow={Math.round(watchedFraction * 100)}
          aria-valuemin={0}
          aria-valuemax={100}
        >
          <div
            className="h-full origin-left rounded-full bg-crimson-500 duration-300 transition-transform rtl:origin-right"
            style={{ transform: `scaleX(${watchedFraction})` }}
          />
        </div>
      </div>
    </section>
  );
};

export default React.memo(HeroContinueWatching);
