import { afterEach, describe, expect, it, vi } from 'vitest';

describe('main bootstrap', () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.resetModules();
    vi.doUnmock('react-dom/client');
    vi.doUnmock('../../config/runtime');
    vi.doUnmock('../../modules/user-data/module');
    vi.doUnmock('../../i18n/runtime');
    vi.doUnmock('../../app/preloadErrorRecovery');
    vi.doUnmock('../../app/App');
    vi.doUnmock('@tanstack/react-db');
    vi.unstubAllGlobals();
    document.body.innerHTML = '';
    document.head.innerHTML = '';
  });

  it('activates the initial locale before loading translated app modules', async () => {
    vi.resetModules();
    document.body.innerHTML = '<div id="root"></div>';
    document.head.innerHTML =
      '<meta name="velvet-version" content="0.4.0-beta.1"><meta name="velvet-build" content="release-123">';
    const events: string[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        Response.json({
          enabled: false,
          state: 'disabled',
          plugins: [],
          modules: { userData: { status: 'disabled', provider: 'plugin' } },
        })
      )
    );

    vi.doMock('react-dom/client', () => ({
      createRoot: () => ({
        render: () => {
          events.push('render');
        },
      }),
    }));
    vi.doMock('../../config/runtime', () => ({
      configService: {
        getConfigSync: () => ({}),
        preload: vi.fn(async () => {
          events.push('config');
        }),
      },
    }));
    const locale = Promise.withResolvers<void>();
    const account = Promise.withResolvers<void>();
    vi.doMock('../../modules/user-data/module', () => ({
      bootstrapUserDataModule: () => {
        events.push('account');
        return account.promise;
      },
      warmHomeQueries: () => events.push('warm-home'),
    }));
    vi.doMock('../../i18n/runtime', () => ({
      activateInitialLocale: vi.fn(async () => {
        events.push('locale');
        await locale.promise;
      }),
    }));
    vi.doMock('../../app/preloadErrorRecovery', () => ({
      installVitePreloadErrorRecovery: vi.fn(() => {
        events.push('preload-recovery');
        return vi.fn();
      }),
    }));
    vi.doMock('../../app/App', () => {
      events.push('app-module');
      return { default: () => null };
    });

    await import('../../main');

    expect(await import('../../config/build')).toMatchObject({
      appVersion: '0.4.0-beta.1',
      buildId: 'release-123',
    });
    await vi.waitFor(() => expect(events).toContain('account'));
    expect(events).toContain('locale');
    expect(events).not.toContain('app-module');
    account.resolve();
    locale.resolve();
    await vi.waitFor(() => expect(events).toContain('render'));
    expect(events).toContain('warm-home');
    expect(events.indexOf('warm-home')).toBeLessThan(events.indexOf('app-module'));
    expect(events.indexOf('preload-recovery')).toBeGreaterThanOrEqual(0);
    expect(events.indexOf('app-module')).toBeGreaterThan(events.indexOf('preload-recovery'));
    expect(events.indexOf('locale')).toBeGreaterThanOrEqual(0);
    expect(events.indexOf('app-module')).toBeGreaterThan(events.indexOf('locale'));
  });

  it('downloads the app shell during startup without evaluating it or loading TanStack DB', async () => {
    vi.resetModules();
    document.body.innerHTML = '<div id="root"></div>';
    document.head.innerHTML =
      '<meta name="velvet-app-shell" content="/assets/App-abc.js /assets/sdk-def.js">';
    const events: string[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => Response.json({ enabled: false, state: 'disabled', plugins: [] }))
    );
    const shellPreloads = () =>
      Array.from(document.head.querySelectorAll('link[rel="modulepreload"]'), (link) =>
        link.getAttribute('href')
      );

    vi.doMock('react-dom/client', () => ({
      createRoot: () => ({ render: () => events.push('render') }),
    }));
    vi.doMock('../../config/runtime', () => ({
      configService: {
        getConfigSync: () => ({}),
        preload: vi.fn(async () => events.push('config')),
      },
    }));
    vi.doMock('../../i18n/runtime', () => ({
      activateInitialLocale: vi.fn(async () => {
        events.push(`locale with ${shellPreloads().length} shell preloads`);
        await Promise.resolve();
        events.push(`pending locale with ${shellPreloads().length} shell preloads`);
      }),
    }));
    vi.doMock('../../app/preloadErrorRecovery', () => ({
      installVitePreloadErrorRecovery: vi.fn(() => vi.fn()),
    }));
    vi.doMock('@tanstack/react-db', async (importOriginal) => {
      events.push('react-db');
      return importOriginal();
    });
    vi.doMock('../../app/App', () => {
      events.push('app-module');
      return { default: () => null };
    });

    await import('../../main');

    await vi.waitFor(() => expect(events).toContain('render'));
    expect(events).toContain('locale with 0 shell preloads');
    expect(events).toContain('pending locale with 2 shell preloads');
    expect(shellPreloads()).toEqual(['/assets/App-abc.js', '/assets/sdk-def.js']);
    expect(events).not.toContain('react-db');
    expect(events.indexOf('app-module')).toBeGreaterThan(events.indexOf('config'));
  });
});
