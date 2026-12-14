import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { runInNewContext } from 'node:vm';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { i18n } from '@lingui/core';
import { plural, t } from '@lingui/core/macro';
import { build } from 'vite';

import { klingonAvailabilityPlugin } from '../../config/viteKlingonAvailability';
import { formatShortDate } from '../../utils/formatting';

const buildLocalePage = async (klingon: string): Promise<HTMLMetaElement[]> => {
  const root = mkdtempSync(join(tmpdir(), 'velvet-locale-test-'));
  try {
    for (const [locale, catalog] of [
      ['en', 'msgid "Favorites"\nmsgstr "Favorites"\n\nmsgid "Play"\nmsgstr "Play"\n'],
      ['tlh', `msgid "Favorites"\nmsgstr "Dochmey'e' DaparHa'bogh"\n\n${klingon}`],
    ]) {
      const directory = join(root, 'src/locales', locale);
      mkdirSync(directory, { recursive: true });
      writeFileSync(join(directory, 'messages.po'), catalog);
    }
    writeFileSync(
      join(root, 'index.html'),
      '<!doctype html><html><head></head><body></body></html>'
    );
    const result = await build({
      root,
      configFile: false,
      logLevel: 'silent',
      plugins: [klingonAvailabilityPlugin()],
      build: { write: false },
    });
    if (!('output' in result)) throw new Error('Expected a single build output');
    const html = result.output.find(
      (file) => file.type === 'asset' && file.fileName === 'index.html'
    );
    if (html?.type !== 'asset' || typeof html.source !== 'string') {
      throw new Error('Expected an HTML asset');
    }
    const page = new DOMParser().parseFromString(html.source, 'text/html');
    return [...page.head.querySelectorAll('meta')];
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
};

describe('i18n runtime', () => {
  const builtMetadata: HTMLMetaElement[] = [];

  afterEach(async () => {
    builtMetadata.splice(0).forEach((meta) => meta.remove());
    vi.restoreAllMocks();
    vi.doUnmock('../../locales/en/messages.po');
    vi.doUnmock('../../locales/es/messages.po');
    vi.doUnmock('../../locales/fr/messages.po');
    vi.resetModules();
    const { dynamicActivate } = await import('../runtime');
    await dynamicActivate('en');
    window.localStorage.removeItem('app_locale');
    vi.resetModules();
  });

  it.each([
    ['en-GB', 'ar', 'en-GB'],
    ['EN-au', 'fr', 'en-GB'],
    ['tlh', 'he', 'he'],
    [null, 'tlh', 'en'],
    ['unavailable', 'en-NZ', 'en-GB'],
    [null, 'en-AU', 'en-GB'],
    [null, 'en-GB', 'en-GB'],
    [null, 'en-Latn-AU', 'en-GB'],
    [null, 'en-CA', 'en'],
    [null, 'iw-IL', 'he'],
    [null, 'pl-PL', 'en'],
  ])('activates %s / %s as %s on startup', async (stored, language, expected) => {
    if (stored !== null) window.localStorage.setItem('app_locale', stored);
    vi.spyOn(window.navigator, 'language', 'get').mockReturnValue(language);

    const { activateInitialLocale } = await import('../runtime');
    await activateInitialLocale();

    expect(i18n.locale).toBe(expected);
    expect(document.documentElement.lang).toBe(expected);
    expect(window.localStorage.getItem('app_locale')).toBe(stored);
  });

  it.each([
    ['empty', 'msgid "Play"\nmsgstr ""\n'],
    ['missing', ''],
    ['fuzzy', '#, fuzzy\nmsgid "Play"\nmsgstr "yIbej"\n'],
  ])('hides Klingon and falls back when a catalog entry is %s', async (_status, catalog) => {
    builtMetadata.push(...(await buildLocalePage(catalog)));
    document.head.append(...builtMetadata);
    window.localStorage.setItem('app_locale', 'tlh');
    vi.spyOn(window.navigator, 'language', 'get').mockReturnValue('he');

    const { APP_LOCALES, activateInitialLocale, dynamicActivate } = await import('../runtime');
    expect(APP_LOCALES).not.toContain('tlh');
    await expect(activateInitialLocale()).resolves.toBe('he');
    await expect(dynamicActivate('tlh')).rejects.toThrow();
  });

  it('offers a complete Klingon catalog and honors the saved preference', async () => {
    builtMetadata.push(...(await buildLocalePage('msgid "Play"\nmsgstr "yIbej"\n')));
    document.head.append(...builtMetadata);
    window.localStorage.setItem('app_locale', 'tlh');
    vi.spyOn(window.navigator, 'language', 'get').mockReturnValue('ar-EG');

    const { APP_LOCALES, activateInitialLocale } = await import('../runtime');
    expect(APP_LOCALES).toContain('tlh');
    await expect(activateInitialLocale()).resolves.toBe('tlh');
    expect(document.documentElement.dir).toBe('ltr');
    expect(t`Favorites`).toBe("Dochmey'e' DaparHa'bogh");
    expect(formatShortDate('2026-01-05')).toBe('Jan 5, 2026');
    expect(i18n.number(1234.5, { style: 'currency', currency: 'USD' })).toBe('$1,234.50');

    const sceneCount = (total: number) => plural(total, { one: '# scene', other: '# scenes' });
    expect(sceneCount(1)).toBe("1 HaSta 'ay'");
    expect(sceneCount(1500)).toBe("1,500 HaSta 'ay'mey");
  });

  it('uses the UK English catalog and the intended date and number locale', async () => {
    const { dynamicActivate } = await import('../runtime');
    vi.spyOn(window.navigator, 'language', 'get').mockReturnValue('fr-FR');
    await dynamicActivate('en-GB');

    expect(t`Favorites`).toBe('Favourites');
    expect(formatShortDate('2026-01-05')).toBe('5 Jan 2026');
    expect(i18n.number(1234.5, { style: 'currency', currency: 'USD' })).toBe('US$1,234.50');
  });

  it('sets the document language and direction for every supported locale', async () => {
    const { APP_LOCALES, dynamicActivate } = await import('../runtime');

    for (const locale of APP_LOCALES) {
      await dynamicActivate(locale);
      expect(document.documentElement).toHaveAttribute('lang', locale);
      expect(document.documentElement).toHaveAttribute(
        'dir',
        ['ar', 'fa', 'he'].includes(locale) ? 'rtl' : 'ltr'
      );
    }

    await dynamicActivate('en');
    expect(document.documentElement).toHaveAttribute('dir', 'ltr');
  });

  it.each([
    ['he-IL', 'en-US', 'rtl'],
    ['en', 'fa-IR', 'ltr'],
    [null, 'ar-EG', 'rtl'],
    [null, 'iw-IL', 'rtl'],
    ['invalid', 'ar-EG', 'rtl'],
    ['tlh', 'ar-EG', 'rtl'],
    [undefined, 'fa-IR', 'rtl'],
    [null, 'en-US', 'ltr'],
  ])('sets direction before the app bundle for %s with browser %s', (stored, language, dir) => {
    const entry = readFileSync('public/velvet-entry.js', 'utf8');
    const document = window.document.implementation.createHTMLDocument();
    document.documentElement.dir = 'ltr';

    runInNewContext(entry, {
      document,
      navigator: { language },
      window: {
        localStorage: {
          getItem: () => {
            if (stored === undefined) throw new Error('Storage unavailable');
            return stored;
          },
        },
      },
      fetch: async () => new Response(null, { status: 204 }),
    });

    expect(document.documentElement.dir).toBe(dir);
  });

  it.each(['OculusBrowser', 'DeoVR', 'Pico', 'Chrome'])(
    'limits the viewport override and beacon to headsets (%s)',
    (userAgent) => {
      const document = window.document.implementation.createHTMLDocument();
      document.head.innerHTML = '<meta name="viewport" content="width=device-width">';
      const sendBeacon = vi.fn();
      runInNewContext(readFileSync('public/velvet-entry.js', 'utf8'), {
        document,
        Blob,
        navigator: { userAgent, language: 'en', sendBeacon },
        window: { screen: { width: 1024, height: 768 } },
        fetch: async () => Response.json({}),
      });
      document.dispatchEvent(new Event('DOMContentLoaded'));
      const headset = userAgent !== 'Chrome';
      expect(document.querySelector('meta')?.content.includes('width=1280')).toBe(headset);
      expect(sendBeacon).toHaveBeenCalledTimes(headset ? 1 : 0);
    }
  );

  it('falls back to English messages when a locale catalog lacks entries', async () => {
    vi.resetModules();
    vi.doMock('../../locales/en/messages.po', () => ({
      messages: {
        frkIHJ: ['Discovery'],
        NNka9f: ['Choose the content category used by browse and search surfaces.'],
        UEOR2s: ['Video type'],
      },
    }));
    vi.doMock('../../locales/es/messages.po', () => ({
      messages: {
        UEOR2s: ['Tipo de video'],
      },
    }));

    const { dynamicActivate } = await import('../runtime');
    await dynamicActivate('es');

    expect(i18n._('frkIHJ')).toBe('Discovery');
    expect(i18n._('NNka9f')).toBe(
      'Choose the content category used by browse and search surfaces.'
    );
    expect(i18n._('UEOR2s')).toBe('Tipo de video');
  });

  it('ships English copy for the Stash connection migration workflow', async () => {
    vi.resetModules();
    const { messages } = await import('../../locales/en/messages.po');

    expect(Object.values(messages).flat()).toContain('Connect to Stash');
    expect(Object.values(messages).flat()).toContain('Test connection');
  });

  it('maps scene editor controls and metadata status to English labels', async () => {
    vi.resetModules();
    const { dynamicActivate } = await import('../runtime');
    await dynamicActivate('en');

    const editorMessages = [
      ['Ir5dbK', 'Change match'],
      ['9GyPDQ', 'Change match — Provider'],
      ['xk5TQm', 'Find match'],
      ['rMWbrA', 'Find match — Provider'],
      ['dgIj5S', 'Fingerprint status could not be loaded. Try again.'],
      ['yYvIAR', 'Matches could not be loaded.'],
      ['fAUSZy', 'Needs attention'],
      ['ZkvOuc', 'Processing details'],
      ['Q6n4F4', 'Refresh metadata'],
    ] as const;

    for (const [id, label] of editorMessages) {
      expect(i18n._(id, { 0: 'Provider' })).toBe(label);
    }

    // Switching locale loads that catalog rather than leaking IDs or staying on English.
    await dynamicActivate('es');
    expect(i18n._('Q6n4F4')).toBe('Actualizar metadatos');
  });

  it('requests the locale catalog and the English fallback concurrently', async () => {
    vi.resetModules();
    const started: string[] = [];
    let releaseSpanish: () => void = () => {};
    const spanishGate = new Promise<void>((resolve) => {
      releaseSpanish = resolve;
    });
    vi.doMock('../../locales/en/messages.po', async () => {
      started.push('en');
      return { messages: { UEOR2s: ['Video type'], frkIHJ: ['Discovery'] } };
    });
    vi.doMock('../../locales/es/messages.po', async () => {
      started.push('es');
      await spanishGate;
      return { messages: { UEOR2s: ['Tipo de video'] } };
    });

    const { dynamicActivate } = await import('../runtime');
    const activation = dynamicActivate('es');
    await vi.waitFor(() => expect(started).toEqual(expect.arrayContaining(['es', 'en'])));
    releaseSpanish();
    await activation;

    expect(i18n.locale).toBe('es');
    expect(i18n._('UEOR2s')).toBe('Tipo de video');
    expect(i18n._('frkIHJ')).toBe('Discovery');
  });

  it('activates the last requested locale when an earlier catalog loads later', async () => {
    vi.resetModules();
    let releaseSpanish: () => void = () => {};
    const spanishGate = new Promise<void>((resolve) => {
      releaseSpanish = resolve;
    });
    vi.doMock('../../locales/en/messages.po', () => ({ messages: { UEOR2s: ['Video type'] } }));
    vi.doMock('../../locales/es/messages.po', async () => {
      await spanishGate;
      return { messages: { UEOR2s: ['Tipo de video'] } };
    });
    vi.doMock('../../locales/fr/messages.po', () => ({
      messages: { UEOR2s: ['Type de vidéo'] },
    }));

    const { dynamicActivate } = await import('../runtime');
    const slowSpanish = dynamicActivate('es');
    await dynamicActivate('fr');
    expect(i18n.locale).toBe('fr');

    releaseSpanish();
    await slowSpanish;

    expect(i18n.locale).toBe('fr');
    expect(i18n._('UEOR2s')).toBe('Type de vidéo');
    expect(window.localStorage.getItem('app_locale')).toBe('fr');
    expect(document.documentElement.lang).toBe('fr');
  });

  it('still rejects when the requested catalog cannot be imported', async () => {
    vi.resetModules();
    vi.doMock('../../locales/en/messages.po', () => ({ messages: { UEOR2s: ['Video type'] } }));
    vi.doMock('../../locales/es/messages.po', async () => {
      throw new Error('chunk failed');
    });

    const { dynamicActivate } = await import('../runtime');
    await dynamicActivate('en');
    await expect(dynamicActivate('es')).rejects.toThrow();
    expect(i18n.locale).toBe('en');
  });
});
