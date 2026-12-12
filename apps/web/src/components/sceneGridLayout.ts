// Shared browsing density for scene results on catalog and entity pages.
export const sceneGridClassName =
  'grid list-none grid-cols-2 gap-x-3 gap-y-5 md:grid-cols-3 lg:grid-cols-4 xl:grid-cols-5';

export const filmGridClassName = (wide: boolean) =>
  wide
    ? 'grid list-none grid-cols-2 gap-x-3 gap-y-5 md:grid-cols-3 lg:grid-cols-4'
    : 'grid list-none grid-cols-2 gap-x-3 gap-y-5 min-[480px]:grid-cols-3 sm:grid-cols-4 md:grid-cols-5 lg:grid-cols-6 xl:grid-cols-7';
