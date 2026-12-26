import React, { useEffect, useId, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { XMarkIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';
import { queryKeys } from '../platform/query/keys';
import { readGeneratedThumbnailTimeline } from '../platform/velvet/generatedAssetContent';
import { oneEyeRect, type PackedEye } from '../platform/velvet/stereoEye';

const timestamp = (ms: number) => {
  const seconds = Math.floor(ms / 1000);
  const minutes = Math.floor(seconds / 60);
  return `${minutes >= 60 ? `${Math.floor(minutes / 60)}:` : ''}${(minutes % 60).toString().padStart(2, '0')}:${(seconds % 60).toString().padStart(2, '0')}`;
};

interface Props {
  url: string | undefined;
  durationMs: number;
  active: boolean;
  onActiveChange: (active: boolean) => void;
  /** Receives the final position when scrubbing ends, not every pointer move. */
  onPositionChange?: (positionMs: number) => void;
  /** Shows only this eye of each stereo-packed sprite cell. */
  eye?: PackedEye;
  /** Center a padded landscape sprite cell in the same portrait frame as its clip. */
  verticalFrame?: boolean;
}

export default function SceneCardScrubber(props: Props) {
  if (!props.url) return null;
  return <ReadySceneCardScrubber {...props} url={props.url} />;
}

function ReadySceneCardScrubber({
  url,
  durationMs,
  active,
  onActiveChange,
  onPositionChange,
  eye,
  verticalFrame,
}: Props & { url: string }) {
  const slider = useRef<HTMLInputElement>(null);
  const clipId = `scene-card-cell-${useId().replace(/[^a-zA-Z0-9_-]/g, '')}`;
  const [position, setPosition] = useState(0);
  // Pointer moves arrive at 60-120Hz; draw at most once per frame and keep the latest
  // position for the final continuation commit.
  const latestPosition = useRef(0);
  const frame = useRef<number | null>(null);
  useEffect(
    () => () => {
      if (frame.current !== null) cancelAnimationFrame(frame.current);
    },
    []
  );
  const [sprite, setSprite] = useState({ url: '', width: 0, height: 0, failed: false });
  const timeline = useQuery({
    queryKey: queryKeys.sceneCardTimeline(url),
    queryFn: ({ signal }) => readGeneratedThumbnailTimeline(url, signal),
    enabled: active,
    staleTime: 5 * 60_000,
    retry: false,
    refetchOnWindowFocus: false,
  });
  const cues = timeline.data;
  const end = Math.min(durationMs, cues?.[cues.length - 1].end ?? durationMs);
  const selected = Math.min(position, Math.max(0, end - 1));
  const cue = cues?.find((item) => selected >= item.start && selected < item.end);
  // A stereo-packed cell shows one eye, at that eye's aspect.
  const cell = cue && oneEyeRect(cue, eye);
  const failed = timeline.isError || (sprite.url === cue?.url && sprite.failed);
  const finish = () => {
    if (frame.current !== null) {
      cancelAnimationFrame(frame.current);
      frame.current = null;
      setPosition(latestPosition.current);
    }
    onPositionChange?.(Math.min(latestPosition.current, Math.max(0, end - 1)));
    onActiveChange(false);
  };
  const close = () => {
    finish();
    slider.current?.focus();
  };
  return (
    <>
      {active && (
        <div
          className="pointer-events-none absolute inset-0 z-30 flex flex-col justify-end"
          onKeyDown={(event) => {
            if (event.key === 'Escape') {
              event.stopPropagation();
              close();
            }
          }}
        >
          {cue && cell && !failed && (
            <>
              <img
                src={cue.url}
                alt=""
                hidden
                onLoad={(event) =>
                  setSprite({
                    url: cue.url,
                    width: event.currentTarget.naturalWidth,
                    height: event.currentTarget.naturalHeight,
                    failed: false,
                  })
                }
                onError={() => setSprite({ url: cue.url, width: 0, height: 0, failed: true })}
              />
              <svg
                role="img"
                aria-label={t`Preview at ${timestamp(selected)}`}
                viewBox={`${cell.x} ${cell.y} ${cell.width} ${cell.height}`}
                preserveAspectRatio={verticalFrame && !eye ? 'xMidYMid slice' : 'xMidYMid meet'}
                className="pointer-events-none absolute inset-0 h-full w-full bg-noir-950"
              >
                {/* The viewBox only scales the cell: around a narrower cell (one eye of a
                    side-by-side sprite) the neighboring pixels would show, so draw only the cell. */}
                <clipPath id={clipId}>
                  <rect x={cell.x} y={cell.y} width={cell.width} height={cell.height} />
                </clipPath>
                <image
                  clipPath={`url(#${clipId})`}
                  href={cue.url}
                  width={
                    sprite.url === cue.url && sprite.width
                      ? sprite.width
                      : Math.max(
                          ...(cues ?? [])
                            .filter((item) => item.url === cue.url)
                            .map((item) => item.x + item.width)
                        )
                  }
                  height={
                    sprite.url === cue.url && sprite.height
                      ? sprite.height
                      : Math.max(
                          ...(cues ?? [])
                            .filter((item) => item.url === cue.url)
                            .map((item) => item.y + item.height)
                        )
                  }
                />
              </svg>
            </>
          )}
          {(!cues || failed) && (
            <p
              role="status"
              className="pointer-events-none relative m-auto rounded bg-noir-950/90 px-3 py-2 text-xs text-pearl-100"
            >
              {failed ? t`Thumbnails unavailable` : t`Loading thumbnails…`}
            </p>
          )}
          <button
            type="button"
            aria-label={t`Close scrubber`}
            onClick={close}
            className="scene-card-scrub-close pointer-events-auto absolute end-1 top-1 z-40 flex h-11 w-11 items-center justify-center rounded bg-noir-950/90 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-500"
          >
            <XMarkIcon className="h-5 w-5" aria-hidden="true" />
          </button>
        </div>
      )}
      <div
        className="absolute start-0 end-12 bottom-0 z-40 h-11 focus-within:ring-2 focus-within:ring-inset focus-within:ring-crimson-500"
        onPointerLeave={(event) => {
          if (event.pointerType === 'mouse') finish();
        }}
        onKeyDown={(event) => {
          if (event.key === 'Escape' && active) {
            event.stopPropagation();
            close();
          }
        }}
      >
        <input
          ref={slider}
          type="range"
          dir="ltr"
          min={0}
          max={Math.max(0, end - 1)}
          step={1000}
          value={selected}
          aria-label={t`Preview position`}
          aria-valuetext={timestamp(selected)}
          onPointerMove={(event) => {
            if (event.pointerType !== 'mouse') return;
            const bounds = event.currentTarget.getBoundingClientRect();
            if (bounds.width <= 0) return;
            // Preview and player time both advance from the physical left edge.
            const next = Math.round(
              Math.max(0, Math.min(1, (event.clientX - bounds.left) / bounds.width)) * end
            );
            latestPosition.current = next;
            if (frame.current === null) {
              frame.current = requestAnimationFrame(() => {
                frame.current = null;
                setPosition(latestPosition.current);
              });
            }
            if (!active) onActiveChange(true);
          }}
          onPointerDown={() => onActiveChange(true)}
          onFocus={() => {
            if (!active) onActiveChange(true);
          }}
          onChange={(event) => {
            latestPosition.current = Number(event.target.value);
            setPosition(latestPosition.current);
            if (!active) onActiveChange(true);
          }}
          className="scene-card-scrub-ribbon absolute inset-0 m-0 h-full w-full cursor-ew-resize"
        />
        <div
          aria-hidden="true"
          dir="ltr"
          className="pointer-events-none absolute inset-x-0 bottom-0 h-1 bg-pearl-100/30"
        >
          <div
            className="h-full bg-crimson-500"
            style={{ width: `${active ? (selected / Math.max(1, end - 1)) * 100 : 0}%` }}
          />
        </div>
        {active && (
          <output className="pointer-events-none absolute bottom-3 start-2 rounded bg-noir-950/90 px-2 py-1 font-mono text-xs tabular-nums text-pearl-100">
            <bdi>{timestamp(selected)}</bdi>
          </output>
        )}
      </div>
    </>
  );
}
