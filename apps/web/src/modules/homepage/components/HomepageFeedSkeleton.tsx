import React from 'react';
import { t } from '@lingui/core/macro';
import { homeCardLayout } from '../../../app/pages/homepageRail';
export default function HomepageFeedSkeleton({
  columns,
  thumbnailSize,
}: {
  columns: number;
  thumbnailSize: string;
}) {
  const gridClassName = `grid ${homeCardLayout(thumbnailSize)}`;
  return (
    <div aria-busy="true" data-testid="homepage-feed-skeleton">
      <p role="status" className="sr-only">{t`Loading…`}</p>
      <div aria-hidden="true" className="motion-allowed:animate-pulse">
        <div className="pb-2">
          <div className="h-6 w-40 rounded bg-noir-800" />
        </div>
        <div className={gridClassName}>
          {Array.from({ length: columns * 2 }, (_, slot) => (
            <div key={slot}>
              <div
                className={`${thumbnailSize === 'vertical' ? 'aspect-[9/16]' : 'aspect-video'} rounded-lg bg-noir-850`}
              />
              <div className="mt-2 h-4 w-3/4 rounded bg-noir-850" />
            </div>
          ))}
        </div>
      </div>
    </div>
  );
}
