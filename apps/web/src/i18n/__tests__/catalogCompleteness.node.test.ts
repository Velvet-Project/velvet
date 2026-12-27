// @vitest-environment node
import { getCatalogs } from '@lingui/cli/api';
import { getConfig } from '@lingui/conf';
import { expect, it } from 'vitest';

const MENU_LOCALES = ['es', 'fr', 'de', 'ja', 'ru', 'fa', 'it', 'pt', 'ar', 'he'];
const LATIN = new Set(['es', 'fr', 'de', 'it', 'pt']);

// Names, codes and examples that are the same in every language.
const UNTRANSLATED = new Set([
  'AMD AMF (D3D11)',
  'ARM V4L2 M2M',
  'Apple VideoToolbox',
  'Blob ID',
  'Français',
  'Intel Quick Sync',
  'NVIDIA (CUDA / NVENC)',
  'PostgreSQL + pgvector',
  'SQLite + sqlite-vec',
  'Velvet Project',
  '@mail.com>',
  'attachment_001.mp4',
  'esc',
  'noreply@',
  'old-source-id=new-source-id',
  'old/prefix=new/prefix',
  '{0} ms',
]);

const words = (text: string) => text.replace(/\{\w+\}/g, ' ').match(/[A-Za-z]*[a-z]{2,}/g) ?? [];

// Latin languages share short words with English ("Studio"), so only sentences count there.
const isEnglish = (locale: string, source: string, translation: string) =>
  translation === source &&
  !UNTRANSLATED.has(source) &&
  words(source).length >= (LATIN.has(locale) ? 3 : 1);

// Compares texts only: `lingui check sync` also fails when a source line moves.
it('lists and translates every source text', async () => {
  const [catalog] = await getCatalogs(getConfig());
  const source = (await catalog.collect()) ?? {};
  const catalogs = await catalog.readAll();
  const ids = Object.keys(source);
  expect(ids.length).toBeGreaterThan(3000);

  const missing: Record<string, string[]> = {};
  for (const [locale, texts] of Object.entries(catalogs)) {
    const absent = ids.filter((id) => !texts?.[id] || texts[id].obsolete);
    if (absent.length) missing[locale] = absent.map((id) => source[id].message ?? id);
  }
  expect(missing, 'Run `npm run lingui:extract` and translate the new texts').toEqual({});

  const untranslated: Record<string, string[]> = {};
  for (const locale of MENU_LOCALES) {
    const open = Object.entries(source).flatMap(([id, { message = id }]) => {
      const translation = catalogs[locale]?.[id]?.translation?.trim();
      return !translation || isEnglish(locale, message.trim(), translation) ? [message] : [];
    });
    if (open.length) untranslated[locale] = open;
  }
  expect(untranslated, 'Translate these texts in every menu language').toEqual({});
}, 60_000);
