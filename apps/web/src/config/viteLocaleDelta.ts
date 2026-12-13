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
  // Group similar phrases before compression. Every locale uses the same
  // insertion order from the English JSON object, including numeric keys.
  const dictionary = async (filename: string) => {
    const english = await read(filename, 'en');
    const entries = Object.entries(english)
      .filter(([, entry]) => !entry.obsolete)
      .map(([key, entry]) => [key, entry.translation ?? ''] as const)
      .sort(([, a], [, b]) => (a < b ? -1 : a > b ? 1 : 0));
    const catalog = createCompiledCatalog('en', Object.fromEntries(entries), { namespace: 'json' });
    if (catalog.errors.length) throw new Error('Invalid English catalog');
    const compiled = JSON.parse(catalog.source).messages;
    const messages = Object.fromEntries(entries.map(([key]) => [key, compiled[key]]));
    return { english, messages, keys: Object.keys(messages) };
  };
  let source: ReturnType<typeof dictionary> | undefined;
  return {
    name: 'velvet-locale-delta',
    apply: 'build',
    enforce: 'post',
    buildStart() {
      source = undefined;
    },
    async transform(_code, id) {
      const match = id.match(/\/src\/locales\/([^/]+)\/messages\.po$/);
      if (!match) return;
      const locale = match[1];
      const filename = resolve(id, '../../en/messages.po');
      const { english, messages, keys } = await (source ??= dictionary(filename));
      if (locale === 'en') {
        // Random-looking IDs interrupt compression of the sorted English text.
        // Pack Lingui's fixed-width hashes together, retaining custom IDs verbatim.
        const ids =
          keys.length && keys.every((key) => /^[A-Za-z0-9_-]{6}$/.test(key))
            ? `${JSON.stringify(keys.join(''))}.match(/.{6}/g)`
            : JSON.stringify(keys);
        return `const ids = ${ids};
          const values = JSON.parse(${JSON.stringify(JSON.stringify(Object.values(messages)))});
          export const messages = Object.fromEntries(ids.map((id, i) => [id, values[i]]));`;
      }
      this.addWatchFile(filename);
      const overrides: Record<string, string> = {};
      for (const [key, entry] of Object.entries(await read(id, locale))) {
        const translation = entry.translation;
        if (translation && !entry.obsolete && translation !== english[key]?.translation) {
          overrides[key] = translation;
        }
      }
      const result = createCompiledCatalog(locale, overrides, { namespace: 'json' });
      if (result.errors.length) this.error(`Invalid translations for ${locale}`);
      const translated = JSON.parse(result.source).messages as Record<string, unknown>;
      const values = keys.map((key) => translated[key] ?? null);
      if (values.filter((entry) => entry !== null).length !== Object.keys(translated).length) {
        this.error(`Unrecognized message ID in ${locale}`);
      }
      return `import { messages as english } from '../en/messages.po';
        const keys = Object.keys(english);
        const values = JSON.parse(${JSON.stringify(JSON.stringify(values))});
        export const messages = {};
        values.forEach((value, i) => { if (value !== null) messages[keys[i]] = value; });`;
    },
  };
};
