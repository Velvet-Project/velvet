import type { Plugin } from 'vite';

import { APP_SHELL_META_NAME } from '../app/appShellPreload';

// The app shell (src/app/App.tsx and its static imports) is imported only after startup has
// read the runtime config, activated the locale and located the account's user data, because
// evaluating it earlier would run its import-time code (module-level `t` labels, the router's
// browser history) too soon. Downloading it does not have to wait: this plugin lists the shell's
// chunks in a <meta> tag, and the entry adds modulepreload links for them as soon as it runs
// (see src/app/appShellPreload.ts). Modulepreload fetches and compiles without evaluating.
//
// The list is a meta tag rather than <link rel="modulepreload"> in the HTML so the files are
// requested by the entry, after its own download, instead of competing with it.

const APP_SHELL_MODULE = /\/src\/app\/App\.tsx$/;

interface ShellChunk {
  type: 'chunk';
  fileName: string;
  imports: string[];
  facadeModuleId: string | null;
  moduleIds?: string[];
  isEntry: boolean;
}

type ShellBundle = Record<string, ShellChunk | { type: 'asset' }>;

/** The shell chunk and its static imports, minus the chunks index.html already loads. */
export const appShellFiles = (
  bundle: ShellBundle,
  base = '/',
  root = APP_SHELL_MODULE
): string[] => {
  const chunks = Object.values(bundle).filter(
    (output): output is ShellChunk => output.type === 'chunk'
  );
  // Rollup leaves facadeModuleId empty on a dynamic entry it merged other modules into, so
  // look for the chunk that contains App.tsx.
  const isShell = (id: string | null | undefined) => !!id && root.test(id);
  const shell = chunks.find(
    (chunk) => isShell(chunk.facadeModuleId) || chunk.moduleIds?.some(isShell)
  );
  if (!shell) return [];

  const eager = new Set<string>();
  const markEager = (fileName: string) => {
    if (eager.has(fileName)) return;
    eager.add(fileName);
    const chunk = bundle[fileName];
    if (chunk?.type === 'chunk') chunk.imports.forEach(markEager);
  };
  chunks.filter((chunk) => chunk.isEntry).forEach((chunk) => markEager(chunk.fileName));

  const files: string[] = [];
  const seen = new Set<string>();
  const visit = (fileName: string) => {
    if (seen.has(fileName) || eager.has(fileName)) return;
    seen.add(fileName);
    files.push(`${base}${fileName}`);
    const chunk = bundle[fileName];
    if (chunk?.type === 'chunk') chunk.imports.forEach(visit);
  };
  visit(shell.fileName);
  return files;
};

export const appShellPreloadPlugin = (): Plugin => {
  let base = '/';
  return {
    name: 'velvet-app-shell-preload',
    apply: 'build',
    configResolved(config) {
      base = config.base;
    },
    transformIndexHtml: {
      order: 'post',
      handler(_html, ctx) {
        if (!ctx.bundle) return;
        const files = appShellFiles(ctx.bundle as unknown as ShellBundle, base);
        if (files.length === 0) return;
        const account = appShellFiles(
          ctx.bundle as unknown as ShellBundle,
          base,
          /\/src\/modules\/user-data\/module\.ts$/
        );
        const shell = new Set(files);
        const home = appShellFiles(
          ctx.bundle as unknown as ShellBundle,
          base,
          /\/src\/app\/pages\/Homepage\.tsx$/
        ).filter((file) => !shell.has(file));
        const scenes = appShellFiles(
          ctx.bundle as unknown as ShellBundle,
          base,
          /\/src\/app\/pages\/CanonicalScenes\.tsx$/
        ).filter((file) => !shell.has(file));
        const entities = appShellFiles(
          ctx.bundle as unknown as ShellBundle,
          base,
          /\/src\/app\/pages\/CanonicalEntities\.tsx$/
        ).filter((file) => !shell.has(file));
        return [
          {
            tag: 'meta',
            attrs: { name: 'velvet-entities', content: entities.join(' ') },
            injectTo: 'head',
          },
          {
            tag: 'meta',
            attrs: { name: 'velvet-account', content: account.join(' ') },
            injectTo: 'head-prepend',
          },
          {
            tag: 'meta',
            attrs: { name: 'velvet-scenes', content: scenes.join(' ') },
            injectTo: 'head',
          },
          {
            tag: 'meta',
            attrs: { name: 'velvet-home', content: home.join(' ') },
            injectTo: 'head',
          },
          {
            tag: 'meta',
            attrs: { name: APP_SHELL_META_NAME, content: files.join(' ') },
            injectTo: 'head',
          },
        ];
      },
    },
  };
};
