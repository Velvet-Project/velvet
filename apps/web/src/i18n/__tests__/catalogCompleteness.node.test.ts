// @vitest-environment node
import { getCatalogs } from '@lingui/cli/api';
import { getConfig } from '@lingui/conf';
import { expect, it } from 'vitest';

// Compares texts only: `lingui check sync` also fails when a source line moves.
it('lists every source text in every language catalog', async () => {
  const [catalog] = await getCatalogs(getConfig());
  const source = await catalog.collect();
  const ids = Object.keys(source ?? {});
  expect(ids.length).toBeGreaterThan(3000);

  const missing: Record<string, string[]> = {};
  for (const [locale, texts] of Object.entries(await catalog.readAll())) {
    const absent = ids.filter((id) => !texts?.[id] || texts[id].obsolete);
    if (absent.length) missing[locale] = absent.map((id) => source?.[id].message ?? id);
  }
  expect(missing, 'Run `npm run lingui:extract` and translate the new texts').toEqual({});
}, 60_000);
