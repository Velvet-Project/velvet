import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { createCompiledCatalog } from '@lingui/cli/api';
import { formatter } from '@lingui/format-po';
import type { Plugin } from 'vite';

// runtime.ts merges every locale over English. Ship only its overrides.
export const localeDeltaPlugin = (): Plugin => {
  const po = formatter();
  const read = (filename: string, locale: string) =>
    po.parse(readFileSync(filename, 'utf8'), { filename, locale, sourceLocale: 'en' });
  let source: ReturnType<typeof read> | undefined;
  return {
    name: 'velvet-locale-delta',
    apply: 'build',
    enforce: 'post',
    buildStart() {
      source = undefined;
    },
    async transform(_code, id) {
      const match = id.match(/\/src\/locales\/([^/]+)\/messages\.po$/);
      if (!match || match[1] === 'en') return;
      const locale = match[1];
      const filename = resolve(id, '../../en/messages.po');
      this.addWatchFile(filename);
      const english = await (source ??= read(filename, 'en'));
      const overrides: Record<string, string> = {};
      for (const [key, entry] of Object.entries(await read(id, locale))) {
        const translation = entry.translation;
        if (translation && !entry.obsolete && translation !== english[key]?.translation) {
          overrides[key] = translation;
        }
      }
      const result = createCompiledCatalog(locale, overrides, { namespace: 'json' });
      if (result.errors.length) this.error(`Invalid translations for ${locale}`);
      // English is already required for fallback. Use its sorted IDs as a
      // shared dictionary instead of shipping thousands of random IDs per language.
      const translated = JSON.parse(result.source).messages as Record<string, unknown>;
      const keys = Object.keys(english)
        .filter((key) => !english[key].obsolete)
        .sort();
      const values = keys.map((key) => translated[key] ?? null);
      if (values.filter((entry) => entry !== null).length !== Object.keys(translated).length) {
        this.error(`Unrecognized message ID in ${locale}`);
      }
      return `import { messages as english } from '../en/messages.po';
        const keys = Object.keys(english).sort();
        const values = JSON.parse(${JSON.stringify(JSON.stringify(values))});
        export const messages = {};
        values.forEach((value, i) => { if (value !== null) messages[keys[i]] = value; });`;
    },
  };
};
