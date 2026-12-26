import React from 'react';
import { homeCardLayout } from '../../../app/pages/homepageRail';

export default function HomepageContinueWatchingSkeleton({
  columns,
  thumbnailSize,
}: {
  columns: number;
  thumbnailSize: string;
}) {
  return (
    <div
      aria-hidden="true"
      data-testid="continue-watching-skeleton"
      className="mb-8 motion-allowed:animate-pulse"
    >
      <div className="flex h-16 items-center">
        <div className="h-6 w-48 rounded bg-noir-800" />
      </div>
      <div className={`grid ${homeCardLayout(thumbnailSize)}`}>
        {Array.from({ length: columns }, (_, index) => (
          <div key={index} className="overflow-hidden rounded-lg bg-noir-900">
            <div
              className={`${thumbnailSize === 'vertical' ? 'aspect-[9/16]' : 'aspect-video'} bg-noir-800`}
            />
            <div className="h-24" />
          </div>
        ))}
      </div>
    </div>
  );
}
