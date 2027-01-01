import React, { useEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { t } from '@lingui/core/macro';
import {
  ChevronLeftIcon,
  ChevronRightIcon,
  ExclamationTriangleIcon,
  PhotoIcon,
  PlayIcon,
  PauseIcon,
  XMarkIcon,
} from '@heroicons/react/24/outline';

import type { CatalogGallery, CatalogImage } from '../platform/velvet/imageGallerySdk';
import { useClientPolicy } from '../app/context/ClientPolicyProvider';
import { catalogImageArtwork, type CatalogArtworkState } from '../modules/artwork/catalogArtwork';

const AlbumPhoto = React.lazy(() => import('./AlbumPhoto'));

export type CatalogImageLayout = 'uniform' | 'original' | 'square' | 'mosaic';

interface CatalogImageGridProps {
  images?: CatalogImage[];
  gallery?: CatalogGallery;
  children?: React.ReactNode;
  layout?: CatalogImageLayout;
  showCaptions?: boolean;
  selectable?: boolean;
  selectedIds?: ReadonlySet<string>;
  onSelectionChange?: (imageId: string, selected: boolean) => void;
  maxSelection?: number;
  libraryId?: string;
  imagesAllowed?: boolean;
}

const assetStatusLabel = (state: CatalogArtworkState): string => {
  if (state === 'regenerating') return t`Thumbnail regenerating`;
  if (state === 'original-unavailable') return t`Original unavailable`;
  if (state === 'failed') return t`Thumbnail failed`;
  if (state === 'stale') return t`Thumbnail stale`;
  return t`Thumbnail unavailable`;
};

const CatalogImageGrid: React.FC<CatalogImageGridProps> = ({
  images: photos,
  gallery,
  children,
  layout = 'uniform',
  showCaptions = true,
  selectable = false,
  selectedIds = new Set<string>(),
  onSelectionChange,
  maxSelection = 100,
  libraryId = '',
  imagesAllowed,
}) => {
  const globalPolicy = useClientPolicy();
  const canShowImages = imagesAllowed ?? (libraryId ? false : globalPolicy.imagesAllowed);
  // Chapters divide the grid visually. Swipes and slides follow the whole album.
  const { images, groups } = useMemo(() => {
    if (!gallery)
      return { images: photos ?? [], groups: [{ title: '', start: 0, end: photos?.length ?? 0 }] };
    const images: CatalogImage[] = [];
    const items = [...gallery.items].sort((a, b) => a.position - b.position);
    const byChapter = new Map<number | null, CatalogImage[]>();
    for (const item of items) {
      const chapter = byChapter.get(item.chapterIndex);
      if (chapter) chapter.push(item.image);
      else byChapter.set(item.chapterIndex, [item.image]);
    }
    const groups = [...gallery.chapters, { index: null, title: '' }].map(({ index, title }) => {
      const start = images.length;
      for (const image of byChapter.get(index) ?? []) images.push(image);
      return { title, start, end: images.length };
    });
    return { images, groups };
  }, [photos, gallery]);

  const [selectedIndex, setSelectedIndex] = useState<number | null>(null);
  const closeButtonRef = useRef<HTMLButtonElement>(null);
  const dialogRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const selectedImage = selectedIndex === null ? null : (images[selectedIndex] ?? null);
  const selectedArtwork = selectedImage ? catalogImageArtwork(selectedImage, canShowImages) : null;
  const viewer = selectedArtwork?.viewer;
  const isViewerOpen = !!selectedImage;
  const [playing, setPlaying] = useState(false);
  // Only advance through viewable stills in the loaded gallery. Clips stay manual.
  const slides = useMemo(() => {
    if (!canShowImages || (!gallery && !isViewerOpen)) return [];
    return images.flatMap((image, index) =>
      catalogImageArtwork(image, true).viewer?.kind === 'image' ? [index] : []
    );
  }, [canShowImages, images, gallery, isViewerOpen]);
  const nextSlide =
    selectedIndex !== null && viewer?.kind === 'image' && slides.length > 1
      ? slides[(slides.indexOf(selectedIndex) + 1) % slides.length]
      : null;
  useEffect(() => {
    if (!isViewerOpen) setSelectedIndex(null);
    if (!playing) return;
    if (nextSlide === null || document.hidden) {
      setPlaying(false);
      return;
    }
    const pause = () => setPlaying(false);
    const timer = window.setTimeout(() => setSelectedIndex(nextSlide), 5000);
    document.addEventListener('visibilitychange', pause);
    return () => {
      window.clearTimeout(timer);
      document.removeEventListener('visibilitychange', pause);
    };
  }, [playing, nextSlide, isViewerOpen]);
  const title = selectedImage?.title || t`Untitled image`;

  useEffect(() => {
    if (!isViewerOpen) return undefined;
    const appRoot = document.getElementById('root') as (HTMLElement & { inert: boolean }) | null;
    const wasInert = appRoot?.inert ?? false;
    if (appRoot) appRoot.inert = true;
    closeButtonRef.current?.focus();
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') setSelectedIndex(null);
      if (
        (event.key === 'Home' || event.key === 'End') &&
        !(event.target instanceof HTMLVideoElement)
      ) {
        event.preventDefault();
        setPlaying(false);
        setSelectedIndex(event.key === 'Home' ? 0 : images.length - 1);
      }
      if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
        event.preventDefault();
        setPlaying(false);
        const rtl = !!dialogRef.current && getComputedStyle(dialogRef.current).direction === 'rtl';
        const step = (event.key === 'ArrowRight') !== rtl ? 1 : -1;
        setSelectedIndex((current) =>
          current === null ? 0 : (current + step + images.length) % images.length
        );
      }
      if (event.key === 'Tab') {
        const focusable = Array.from(
          dialogRef.current?.querySelectorAll<HTMLElement>(
            'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), video[controls], [tabindex]:not([tabindex="-1"])'
          ) ?? []
        );
        if (focusable.length === 0) {
          event.preventDefault();
          return;
        }
        const first = focusable[0];
        const last = focusable[focusable.length - 1];
        if (event.shiftKey && document.activeElement === first) {
          event.preventDefault();
          last.focus();
        } else if (!event.shiftKey && document.activeElement === last) {
          event.preventDefault();
          first.focus();
        }
      }
    };
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('keydown', onKeyDown);
      if (appRoot) appRoot.inert = wasInert;
      triggerRef.current?.focus();
    };
  }, [images.length, isViewerOpen]);

  const relationshipNames = useMemo(
    () => selectedImage?.relationships.map((relationship) => relationship.name) ?? [],
    [selectedImage]
  );

  if (images.length === 0) {
    return (
      <div className="py-10 text-center">
        <PhotoIcon className="mx-auto h-6 w-6 text-pearl-600" aria-hidden="true" />
        <p className="mt-3 text-sm font-medium text-pearl-300">{t`No images yet`}</p>
        <p className="mx-auto mt-1 max-w-sm text-sm text-pearl-500">
          {t`Still images will appear here as your library is scanned.`}
        </p>
      </div>
    );
  }

  const grid = (start: number, end: number) => (
    <ul
      className={
        layout === 'mosaic'
          ? 'gallery-mosaic'
          : layout === 'square'
            ? 'grid grid-cols-3 gap-1 sm:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6'
            : layout === 'original'
              ? `catalog-photo-rows ${showCaptions ? '' : 'catalog-album-photos'}`
              : 'grid grid-cols-2 items-start gap-3 sm:grid-cols-3 lg:grid-cols-4 2xl:grid-cols-6'
      }
    >
      {images.slice(start, end).map((image, index) => {
        const artwork = catalogImageArtwork(image, canShowImages);
        const ratio = image.width > 0 && image.height > 0 ? image.width / image.height : 3 / 4;
        return (
          <li
            key={image.id}
            className="relative min-w-0"
            style={{ '--photo-ratio': ratio } as React.CSSProperties}
          >
            {selectable && (
              <label className="absolute start-2 top-2 z-10 flex min-h-[44px] min-w-[44px] items-center justify-center rounded-md bg-noir-950/85">
                <input
                  type="checkbox"
                  checked={selectedIds.has(image.id)}
                  disabled={!selectedIds.has(image.id) && selectedIds.size >= maxSelection}
                  onChange={(event) => onSelectionChange?.(image.id, event.target.checked)}
                  aria-label={t`Select ${image.title || t`untitled image`}`}
                  className="h-5 w-5 accent-crimson-600"
                />
              </label>
            )}
            <button
              type="button"
              onClick={(event) => {
                triggerRef.current = event.currentTarget;
                setSelectedIndex(start + index);
              }}
              className={`group w-full overflow-hidden text-start focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 ${layout === 'mosaic' ? 'flex h-full flex-col' : 'block'} ${showCaptions ? 'rounded-lg border border-noir-700 bg-noir-850 transition-colors hover:border-noir-500' : 'rounded-md'}`}
              aria-label={t`Open ${image.title || t`untitled image`}`}
            >
              <div
                className={`relative w-full bg-noir-900 ${layout === 'uniform' ? 'aspect-[3/4]' : layout === 'square' ? 'aspect-square' : layout === 'mosaic' ? 'min-h-0 flex-1' : ''}`}
                style={layout === 'original' ? { aspectRatio: 'var(--photo-ratio)' } : undefined}
              >
                {artwork.url ? (
                  <img
                    src={artwork.url}
                    alt=""
                    loading="lazy"
                    onLoad={(event) => {
                      if (image.width > 0 && image.height > 0) return;
                      const { naturalWidth, naturalHeight } = event.currentTarget;
                      if (naturalWidth <= 0 || naturalHeight <= 0) return;
                      const loadedRatio = naturalWidth / naturalHeight;
                      const photo = event.currentTarget;
                      photo.closest('li')?.style.setProperty('--photo-ratio', String(loadedRatio));
                    }}
                    className={`absolute inset-0 h-full w-full ${layout === 'original' ? 'object-contain' : 'object-cover'}`}
                  />
                ) : (
                  <div className="absolute inset-0 flex h-full flex-col items-center justify-center gap-3 p-4 text-center text-pearl-500">
                    {artwork.originalMissing ? (
                      <ExclamationTriangleIcon className="h-8 w-8" />
                    ) : (
                      <PhotoIcon className="h-8 w-8" />
                    )}
                    <span className="text-xs">{assetStatusLabel(artwork.state)}</span>
                  </div>
                )}
              </div>
              {showCaptions && (
                <div className="p-3">
                  <h2 className="truncate text-sm font-medium text-pearl-100">
                    {image.title || t`Untitled image`}
                  </h2>
                  <p className="mt-1 truncate text-xs text-pearl-500">
                    {image.width > 0 && image.height > 0
                      ? `${image.width} × ${image.height}`
                      : t`Dimensions pending`}
                  </p>
                </div>
              )}
            </button>
          </li>
        );
      })}
    </ul>
  );

  return (
    <>
      {gallery && (
        <div className="flex flex-wrap items-center gap-2">
          {children}
          {slides.length > 1 && (
            <button
              type="button"
              className="inline-flex min-h-11 items-center gap-2 rounded-md px-3 text-sm text-pearl-100 hover:bg-noir-800"
              onClick={(event) => {
                triggerRef.current = event.currentTarget;
                setSelectedIndex(slides[0]);
                setPlaying(true);
              }}
            >
              <PlayIcon className="h-4 w-4" aria-hidden="true" />
              {t`Start slideshow`}
            </button>
          )}
        </div>
      )}
      {groups.map(
        ({ title, start, end }, index) =>
          end > start && (
            <React.Fragment key={index}>
              {title && <h3 className="break-words text-sm font-medium text-pearl-300">{title}</h3>}
              {grid(start, end)}
            </React.Fragment>
          )
      )}
      {selectedImage &&
        selectedIndex !== null &&
        typeof document !== 'undefined' &&
        createPortal(
          <div
            ref={dialogRef}
            className="fixed inset-0 z-50 flex flex-col bg-noir-950/95 pt-[env(safe-area-inset-top)] pb-[env(safe-area-inset-bottom)] pl-[env(safe-area-inset-left)] pr-[env(safe-area-inset-right)]"
            role="dialog"
            aria-modal="true"
            aria-labelledby="catalog-image-title"
          >
            <header className="flex min-h-[64px] items-center gap-1 border-b border-noir-700 px-2 sm:px-4">
              <div className="min-w-0 flex-1">
                <h2
                  id="catalog-image-title"
                  className="truncate text-base font-medium text-pearl-50"
                >
                  <bdi>{title}</bdi>
                </h2>
                <p aria-live="polite" className="text-xs text-pearl-500">
                  {t`${selectedIndex + 1} of ${images.length}`}
                </p>
              </div>
              {nextSlide !== null && (
                <button
                  type="button"
                  aria-label={playing ? t`Pause slideshow` : t`Start slideshow`}
                  onClick={() => setPlaying(!playing)}
                  className="flex min-h-[44px] min-w-[44px] items-center justify-center rounded-md text-pearl-200 hover:bg-noir-800"
                >
                  {playing ? <PauseIcon className="h-6 w-6" /> : <PlayIcon className="h-6 w-6" />}
                </button>
              )}
              <button
                ref={closeButtonRef}
                type="button"
                onClick={() => setSelectedIndex(null)}
                className="flex min-h-[44px] min-w-[44px] items-center justify-center rounded-md text-pearl-200 hover:bg-noir-800"
                aria-label={t`Close image viewer`}
              >
                <XMarkIcon className="h-6 w-6" />
              </button>
            </header>

            <div
              className="relative flex min-h-0 flex-1 items-center justify-center p-4 sm:p-8"
              onPointerDownCapture={() => setPlaying(false)}
              onClickCapture={() => setPlaying(false)}
            >
              {images.length > 1 && (
                <button
                  type="button"
                  onClick={() =>
                    setSelectedIndex((selectedIndex - 1 + images.length) % images.length)
                  }
                  className="absolute start-2 z-10 flex min-h-[44px] min-w-[44px] items-center justify-center rounded-md bg-noir-900/90 text-pearl-100 hover:bg-noir-800 sm:start-4"
                  aria-label={t`Previous image`}
                >
                  <ChevronLeftIcon className="h-7 w-7 rtl:-scale-x-100" />
                </button>
              )}
              {viewer?.kind === 'image' ? (
                <React.Suspense
                  fallback={
                    <img
                      src={viewer.url}
                      alt={title}
                      className="max-h-full max-w-full object-contain"
                    />
                  }
                >
                  <AlbumPhoto
                    key={selectedImage.id}
                    src={viewer.url}
                    title={title}
                    cached={viewer.cachedThumbnail}
                    onPage={
                      images.length > 1
                        ? (step) =>
                            setSelectedIndex((selectedIndex + step + images.length) % images.length)
                        : undefined
                    }
                    onDismiss={() => setSelectedIndex(null)}
                  />
                </React.Suspense>
              ) : viewer?.kind === 'clip' ? (
                <video
                  src={viewer.url}
                  controls
                  dir="ltr"
                  playsInline
                  aria-label={t`${title} preview clip`}
                  className="max-h-full max-w-full"
                />
              ) : (
                <div role="status" className="max-w-sm text-center text-pearl-300">
                  <ExclamationTriangleIcon className="mx-auto h-10 w-10 text-amber-400" />
                  <p className="mt-3 font-medium">{assetStatusLabel(selectedArtwork!.state)}</p>
                  <p className="mt-1 text-sm text-pearl-500">
                    {t`Velvet keeps this catalog identity while the asset is missing or being rebuilt.`}
                  </p>
                </div>
              )}
              {images.length > 1 && (
                <button
                  type="button"
                  onClick={() => setSelectedIndex((selectedIndex + 1) % images.length)}
                  className="absolute end-2 z-10 flex min-h-[44px] min-w-[44px] items-center justify-center rounded-md bg-noir-900/90 text-pearl-100 hover:bg-noir-800 sm:end-4"
                  aria-label={t`Next image`}
                >
                  <ChevronRightIcon className="h-7 w-7 rtl:-scale-x-100" />
                </button>
              )}
            </div>

            {(selectedImage.description || relationshipNames.length > 0) && (
              <footer className="max-h-[25dvh] overflow-y-auto break-words overscroll-contain border-t border-noir-700 px-4 py-3 text-sm text-pearl-300">
                {selectedImage.description && <p>{selectedImage.description}</p>}
                {relationshipNames.length > 0 && (
                  <p className="mt-1 text-xs text-pearl-500">{relationshipNames.join(' · ')}</p>
                )}
              </footer>
            )}
          </div>,
          document.body
        )}
    </>
  );
};

export default CatalogImageGrid;
