// @vitest-environment node
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';

const readSource = (path: string) => readFileSync(resolve(process.cwd(), path), 'utf8');

describe('Apple-aligned design primitives', () => {
  it('uses native typography without a remote font dependency', () => {
    const css = readSource('src/index.css');
    const tailwind = readSource('tailwind.config.js');

    expect(css).not.toContain('fonts.googleapis.com');
    expect(css).toContain('-apple-system');
    expect(tailwind).toContain('SF Pro Text');
    expect(tailwind).toContain('SFMono-Regular');
  });

  it('provides immediate press and reduced-transparency behavior', () => {
    const css = readSource('src/index.css');

    expect(css).toContain('touch-action: manipulation');
    expect(css).toContain(':active');
    expect(css).toContain('prefers-reduced-transparency: reduce');
    expect(css).toContain('prefers-contrast: more');
  });

  it('reserves clearance below content for the fixed mobile navigation', () => {
    const css = readSource('src/index.css');
    const layout = readSource('src/components/Layout.tsx');

    expect(css).toContain('padding-bottom: calc(env(safe-area-inset-bottom, 0px) + 6rem)');
    expect(layout).toContain('mx-auto min-h-full max-w-[1920px]');
    expect(layout).toContain('aria-hidden="true" className="h-8 lg:hidden"');
  });

  /**
   * The tab bar's clearance spacers are the last children of the
   * min-height page wrapper, not siblings after it, so a page shorter than the screen does not
   * scroll by their 8rem. Catches the spacers moving back outside the wrapper. jsdom lays nothing
   * out, so this reads the source; about 5 ms.
   */
  it('keeps the tab bar clearance inside the min-height page wrapper', () => {
    const layout = readSource('src/components/Layout.tsx');
    const wrapper = layout.match(
      /<div className="mx-auto min-h-full max-w-\[1920px\]">([\s\S]*?)<\/AppScrollSurfaceProvider>/
    )?.[1];

    expect(wrapper).toBeDefined();
    const inside = wrapper!.slice(0, wrapper!.lastIndexOf('</div>'));
    expect(inside).toContain('{children ?? <Outlet />}');
    expect(inside).toContain('aria-hidden="true" className="h-8 lg:hidden"');
    expect(inside).toContain('aria-hidden="true" className="pb-safe-nav lg:hidden"');
    expect(layout.split('</AppScrollSurfaceProvider>')[1]).not.toMatch(/pb-safe-nav|h-8 lg:hidden/);
  });

  it('keeps constrained desktop navigation inside the header', () => {
    const layout = readSource('src/components/Layout.tsx');
    const navigation = readSource('src/components/PillNav.tsx');

    // One search owner collapses to the compact control between lg and xl.
    expect(layout).toContain("'(min-width: 1024px) and (max-width: 1279px)'");
    expect(layout).toContain('compact={isCompactSearch}');
    expect(layout).toContain('compactSearchOpen={isCompactSearch && searchOpen}');
    // Compact search moves both catalog peers into More together.
    expect(navigation).toContain('compactSearchOpen ? 1 : 3');
    expect(navigation).not.toContain('rounded-xl border border-noir-800/80');
  });

  it('keeps marquee titles block-level so hover cannot change card height', () => {
    const css = readSource('src/index.css');
    const marqueeRule = css.match(/\.scene-card-text-scroll\s*\{([^}]*)\}/)?.[1] ?? '';

    expect(marqueeRule).toContain('display: block');
    expect(marqueeRule).not.toContain('display: inline-block');
  });
});
