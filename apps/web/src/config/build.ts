// Read the release once from the revalidated shell. Embedding it in a shared JS
// chunk changes the URLs of every importer even for gateway-only deployments.
const meta = (name: string) =>
  typeof document === 'undefined'
    ? undefined
    : document.head.querySelector<HTMLMetaElement>(`meta[name="${name}"]`)?.content;

export const appVersion = meta('velvet-version') || import.meta.env.MODE || 'unknown';
export const buildId = meta('velvet-build');
