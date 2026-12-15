// Starts downloading the app shell while startup is still reading config, the locale and the
// account. The production build lists the shell's chunks in a <meta name="velvet-app-shell">
// tag (src/config/viteAppShellPreload.ts). Modulepreload fetches and compiles the modules
// without evaluating them, so the shell's import-time code still runs only when main.tsx
// imports it. A no-op in development, where the tag is absent.
export const APP_SHELL_META_NAME = 'velvet-app-shell';

export const preloadAppShell = (doc: Document = document): void => {
  const names = [APP_SHELL_META_NAME];
  if (
    doc.location?.pathname === '/' &&
    !(navigator as Navigator & { connection?: { saveData?: boolean } }).connection?.saveData
  )
    names.push('velvet-home');
  if (['/scenes', '/films'].includes(doc.location?.pathname)) names.push('velvet-scenes');
  if (/^\/(studios|performers|categories)\/?$/.test(doc.location?.pathname))
    names.push('velvet-entities');
  preloadChunks(doc, names);
};

export const preloadSceneGrid = (doc: Document = document): void => {
  if (
    doc.hidden ||
    (navigator as Navigator & { connection?: { saveData?: boolean } }).connection?.saveData
  )
    return;
  preloadChunks(doc, ['velvet-scenes'], true);
};

function preloadChunks(doc: Document, names: string[], background = false) {
  const content = names
    .map((name) => doc.querySelector(`meta[name="${name}"]`)?.getAttribute('content'))
    .join(' ');
  if (!content) return;
  const preloaded = new Set(
    Array.from(doc.querySelectorAll<HTMLLinkElement>('link[rel="modulepreload"]'), (link) =>
      link.getAttribute('href')
    )
  );
  const links = doc.createDocumentFragment();
  for (const href of content.split(/\s+/)) {
    if (!href || preloaded.has(href)) continue;
    preloaded.add(href);
    const link = doc.createElement('link');
    link.rel = 'modulepreload';
    link.crossOrigin = '';
    if (background) link.fetchPriority = 'low';
    link.href = href;
    links.appendChild(link);
  }
  doc.head.appendChild(links);
}
