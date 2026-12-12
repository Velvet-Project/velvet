import React, { useEffect, useRef, useState } from 'react';
import { t } from '@lingui/core/macro';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  getCatalogArtwork,
  selectCatalogArtwork,
  uploadCatalogArtwork,
  type ArtworkTarget,
} from '../platform/velvet/generatedAssetsSdk';
import { queryKeys } from '../platform/query/keys';
import PolicyImage from './PolicyImage';

/** Framing is baked into a separate upload; every edit starts from the retained original. */
export default function ArtworkFramingEditor({
  target,
  imagesAllowed,
  onChanged,
  showCurrentArtwork = false,
  startWithOriginal = false,
}: {
  target: ArtworkTarget;
  imagesAllowed: boolean;
  onChanged: () => void;
  showCurrentArtwork?: boolean;
  startWithOriginal?: boolean;
}): React.ReactElement | null {
  const client = useQueryClient();
  const artwork = useQuery({
    queryKey: queryKeys.catalogArtwork(target),
    queryFn: ({ signal }) => getCatalogArtwork(target, signal),
    enabled: imagesAllowed,
    retry: false,
    refetchInterval: 5000,
  });
  const [open, setOpen] = useState(false);
  const [size, setSize] = useState({ width: 0, height: 0 });
  const [aspect, setAspect] = useState(target.targetKind === 'performer' ? 2 / 3 : 16 / 9);
  const [zoom, setZoom] = useState(1);
  const [horizontal, setHorizontal] = useState(50);
  const [vertical, setVertical] = useState(50);
  const [imageError, setImageError] = useState(false);
  const image = useRef<HTMLImageElement>(null);
  const previousAsset = useRef('');
  useEffect(() => {
    if (artwork.data?.status !== 'ready') return;
    if (previousAsset.current && previousAsset.current !== artwork.data.assetId) onChanged();
    previousAsset.current = artwork.data.assetId;
  }, [artwork.data?.assetId, artwork.data?.status, onChanged]);
  const baseWidth = Math.min(size.width, size.height * aspect);
  const cropWidth = baseWidth / zoom;
  const cropHeight = cropWidth / aspect;
  const framing = {
    sourceAssetId: artwork.data?.framing?.sourceAssetId ?? artwork.data?.assetId ?? '',
    x: size.width ? ((size.width - cropWidth) * horizontal) / 100 / size.width : 0,
    y: size.height ? ((size.height - cropHeight) * vertical) / 100 / size.height : 0,
    width: size.width ? cropWidth / size.width : 1,
    height: size.height ? cropHeight / size.height : 1,
  };
  const invalidate = () => {
    void client.invalidateQueries({ queryKey: queryKeys.catalogArtwork(target) });
    onChanged();
  };
  const save = useMutation({
    mutationFn: async (fullImage: boolean) => {
      if (fullImage) return selectCatalogArtwork(target, framing.sourceAssetId);
      if (!image.current || !size.width || !size.height || imageError)
        throw new Error('image_unavailable');
      const canvas = document.createElement('canvas');
      const scale = Math.min(1, 2048 / Math.max(cropWidth, cropHeight));
      canvas.width = Math.max(1, Math.round(cropWidth * scale));
      canvas.height = Math.max(1, Math.round(cropHeight * scale));
      const context = canvas.getContext('2d');
      if (!context) throw new Error('canvas_unavailable');
      context.drawImage(
        image.current,
        framing.x * size.width,
        framing.y * size.height,
        cropWidth,
        cropHeight,
        0,
        0,
        canvas.width,
        canvas.height
      );
      const blob = await new Promise<Blob>((resolve, reject) =>
        canvas.toBlob(
          (result) => (result ? resolve(result) : reject(new Error('image_encode_failed'))),
          'image/jpeg',
          0.92
        )
      );
      const dataBase64 = await new Promise<string>((resolve, reject) => {
        const reader = new FileReader();
        reader.onerror = () => reject(new Error('image_read_failed'));
        reader.onload = () => resolve(String(reader.result).split(',')[1]);
        reader.readAsDataURL(blob);
      });
      return uploadCatalogArtwork(target, { filename: 'framed-artwork.jpg', dataBase64, framing });
    },
    onSuccess: () => {
      setOpen(false);
      invalidate();
    },
  });
  if (!imagesAllowed || artwork.data?.status !== 'ready' || !artwork.data.url) return null;
  const source = artwork.data.framingSourceUrl || artwork.data.url;
  const control =
    'min-h-[44px] rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-200 focus-visible:outline focus-visible:outline-2 focus-visible:outline-crimson-400 disabled:opacity-50';
  return (
    <section aria-label={t`Artwork framing`} className="my-4">
      {showCurrentArtwork && !open && (
        <div className="mb-4">
          <h3 className="mb-3 text-sm font-medium text-pearl-200">{t`Current portrait`}</h3>
          <PolicyImage
            allowed={imagesAllowed}
            src={artwork.data.url}
            alt={t`Current portrait`}
            className="h-52 w-40 rounded-md object-cover"
          />
        </div>
      )}
      <div className="flex flex-wrap gap-3">
        <button
          type="button"
          className={control}
          disabled={save.isPending}
          onClick={() => {
            setOpen(!open);
            setSize({ width: 0, height: 0 });
            setImageError(false);
            save.reset();
          }}
        >
          {open ? t`Cancel framing` : t`Frame artwork`}
        </button>
        {artwork.data.framing && (
          <button
            type="button"
            className={control}
            disabled={save.isPending}
            onClick={() => save.mutate(true)}
          >{t`Full image`}</button>
        )}
      </div>
      {open && (
        <div className="mt-4 grid items-start gap-5 sm:grid-cols-2">
          <div
            className="relative max-h-80 w-full overflow-hidden rounded-md bg-noir-950"
            style={{ aspectRatio: aspect, maxWidth: Math.min(480, 320 * aspect) }}
          >
            <PolicyImage
              ref={image}
              allowed={imagesAllowed}
              src={source}
              alt={t`Artwork framing preview`}
              className="absolute max-w-none"
              style={
                size.width
                  ? {
                      width: `${100 / framing.width}%`,
                      height: `${100 / framing.height}%`,
                      left: `${(-100 * framing.x) / framing.width}%`,
                      top: `${(-100 * framing.y) / framing.height}%`,
                    }
                  : { width: '100%', height: '100%', objectFit: 'contain' }
              }
              onError={() => setImageError(true)}
              onLoad={(event) => {
                const width = event.currentTarget.naturalWidth,
                  height = event.currentTarget.naturalHeight;
                setSize({ width, height });
                const previous = artwork.data?.framing;
                if (previous) {
                  const ratio = (previous.width * width) / (previous.height * height);
                  setAspect(ratio);
                  setZoom(Math.min(width, height * ratio) / (previous.width * width));
                  setHorizontal(
                    previous.width < 1 ? (previous.x / (1 - previous.width)) * 100 : 50
                  );
                  setVertical(
                    previous.height < 1 ? (previous.y / (1 - previous.height)) * 100 : 50
                  );
                } else {
                  if (startWithOriginal && width && height) setAspect(width / height);
                  setZoom(1);
                  setHorizontal(50);
                  setVertical(50);
                }
              }}
            />
          </div>
          <div className="min-w-0 space-y-3">
            <p className="text-sm text-pearl-400">{t`Adjust the framing. The original image is kept.`}</p>
            <label className="block text-sm text-pearl-200">
              {t`Aspect ratio`}
              <select
                aria-label={t`Aspect ratio`}
                className={`${control} mt-1 block w-full`}
                value={aspect}
                onChange={(e) => {
                  setAspect(Number(e.target.value));
                  setZoom(1);
                }}
              >
                <option value={16 / 9}>{t`Landscape · 16:9`}</option>
                <option value={2 / 3}>{t`Portrait · 2:3`}</option>
                <option value={1}>{t`Square · 1:1`}</option>
                {![16 / 9, 2 / 3, 1].includes(aspect) && (
                  <option value={aspect}>{t`Current framing`}</option>
                )}
              </select>
            </label>
            {[
              { name: t`Zoom`, value: zoom, min: 1, max: 3, step: 0.01, set: setZoom },
              {
                // Crop x is measured from the physical left of the image.
                dir: 'ltr' as const,
                name: t`Horizontal position`,
                value: horizontal,
                min: 0,
                max: 100,
                step: 1,
                set: setHorizontal,
              },
              {
                name: t`Vertical position`,
                value: vertical,
                min: 0,
                max: 100,
                step: 1,
                set: setVertical,
              },
            ].map((slider) => (
              <label key={slider.name} className="block text-sm text-pearl-200">
                {slider.name}
                <input
                  aria-label={slider.name}
                  type="range"
                  dir={slider.dir}
                  min={slider.min}
                  max={slider.max}
                  step={slider.step}
                  value={slider.value}
                  onChange={(e) => slider.set(Number(e.target.value))}
                  className="block min-h-[44px] w-full accent-crimson-400"
                />
              </label>
            ))}
            <button
              type="button"
              className={control}
              disabled={save.isPending || !size.width || imageError}
              onClick={() => save.mutate(false)}
            >
              {save.isPending ? t`Saving framing…` : t`Apply framing`}
            </button>
          </div>
        </div>
      )}
      {(imageError || save.isError) && (
        <p
          role="alert"
          className="mt-3 text-sm text-crimson-300"
        >{t`Framing could not be saved. Your previous selection is unchanged. Try again.`}</p>
      )}
      {save.isSuccess && (
        <p
          role="status"
          className="mt-3 text-sm text-pearl-300"
        >{t`Artwork updated. A new crop appears when processing finishes.`}</p>
      )}
    </section>
  );
}
