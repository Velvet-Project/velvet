export const GENERATED_CONTENT_URL =
  /^\/api\/v1\/libraries\/[a-zA-Z0-9-]+\/generated-assets\/[a-zA-Z0-9-]+\/content$/;

export function libraryAssetUrl(libraryId: string, url?: string) {
  return url &&
    GENERATED_CONTENT_URL.test(url) &&
    url.startsWith(`/api/v1/libraries/${libraryId}/generated-assets/`)
    ? url
    : undefined;
}
