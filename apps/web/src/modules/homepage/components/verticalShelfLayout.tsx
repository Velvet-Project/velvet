import React from 'react';

// Keep the same footprint while waiting for intersection, the lazy chunk and the first page.
export const verticalGrid = 'grid grid-cols-2 gap-3 sm:grid-cols-4 lg:grid-cols-5';
export const verticalPlaceholder = (
  <div
    aria-hidden="true"
    className="mb-8 motion-allowed:animate-pulse"
    data-testid="vertical-shelf-skeleton"
  >
    <div className="flex h-12 items-center sm:h-[50px]">
      <div className="h-6 w-28 rounded bg-noir-800" />
    </div>
    <div className={`mt-3 ${verticalGrid}`}>
      {Array.from({ length: 5 }, (_, i) => (
        <div key={i} className={i === 4 ? 'hidden lg:block' : undefined}>
          <div className="aspect-[9/16] rounded-lg bg-noir-850" />
          <div className="min-h-24 pt-2">
            <div className="h-4 w-3/4 rounded bg-noir-850" />
          </div>
        </div>
      ))}
    </div>
  </div>
);
