// @vitest-environment node
import { describe, expect, it } from 'vitest';

import { getManualChunkName, manualChunkGroups } from '../viteManualChunks';

const modulePath = (packageName: string, file = 'index.js') =>
  `/repo/node_modules/${packageName}/${file}`;

describe('vite manual chunking', () => {
  it('groups shared route hooks without pulling the whole router into their chunk', () => {
    for (const hook of ['useLocation', 'useMatch', 'useNavigate', 'useSearch', 'useRouter']) {
      expect(getManualChunkName(modulePath('@tanstack/react-router', `dist/esm/${hook}.js`))).toBe(
        'router-hooks'
      );
    }
    expect(
      getManualChunkName(modulePath('@tanstack/react-router', 'dist/esm/router.js'))
    ).toBeUndefined();
  });

  it('keeps the scroll surface context in a chunk of its own, below every vendor group', () => {
    const group = manualChunkGroups.find((candidate) => candidate.name === 'app-scroll-surface');
    expect(group?.test('/repo/src/app/context/AppScrollSurfaceContext.ts')).toBe(true);
    expect(group?.test('/repo/src/app/context/AppScrollSurfaceProvider.tsx')).toBe(false);
    const vendorPriorities = manualChunkGroups
      .filter((candidate) => candidate.name.startsWith('vendor-'))
      .map((candidate) => candidate.priority);
    expect(Math.min(...vendorPriorities)).toBeGreaterThan(group!.priority);
  });

  it('does not force TanStack packages into a manual vendor chunk', () => {
    expect(getManualChunkName(modulePath('@tanstack/react-query/build/modern'))).toBeUndefined();
    expect(
      getManualChunkName(modulePath('@tanstack/react-query-persist-client/build/modern'))
    ).toBeUndefined();
    expect(getManualChunkName(modulePath('@tanstack/react-router/dist'))).toBeUndefined();
    expect(getManualChunkName(modulePath('@tanstack/react-form/dist'))).toBeUndefined();
    expect(getManualChunkName(modulePath('@tanstack/react-virtual/dist'))).toBeUndefined();
  });

  it('keeps the Vite preload helper out of the player chunk so the entry never imports it', () => {
    // Vidstack uses dynamic imports internally, so Rollup would otherwise pull the
    // preload helper into vendor-player and make the entry statically depend on it.
    expect(getManualChunkName('\0vite/preload-helper.js')).toBe('vendor-react');
    expect(getManualChunkName('\0vite/modulepreload-polyfill.js')).toBe('vendor-react');
    expect(getManualChunkName('\0commonjsHelpers.js')).toBe('vendor-react');
  });

  it('keeps shared floating-ui out of the player chunk', () => {
    expect(getManualChunkName(modulePath('@floating-ui/dom', 'dist/floating-ui.dom.mjs'))).toBe(
      'vendor-floating-ui'
    );
    expect(getManualChunkName(modulePath('@floating-ui/core'))).toBe('vendor-floating-ui');
    expect(getManualChunkName(modulePath('@floating-ui/utils'))).toBe('vendor-floating-ui');
  });

  it('leaves the floating-ui React bindings, which the player never uses, to Rolldown', () => {
    expect(
      getManualChunkName(modulePath('@floating-ui/react', 'dist/floating-ui.react.mjs'))
    ).toBeUndefined();
    expect(
      getManualChunkName(modulePath('@floating-ui/react-dom', 'dist/floating-ui.react-dom.mjs'))
    ).toBeUndefined();
  });

  it('keeps three, which resolves to its single build file, in one vendor chunk', () => {
    expect(getManualChunkName(modulePath('three', 'build/three.module.js'))).toBe('vendor-three');
    expect(getManualChunkName(modulePath('three', 'build/three.core.js'))).toBe('vendor-three');
  });

  it('splits hls.js from the Vidstack player chunk', () => {
    expect(getManualChunkName(modulePath('hls.js', 'dist/hls.mjs'))).toBe('vendor-hls');
    expect(getManualChunkName(modulePath('@vidstack/react', 'dev/chunks/x.js'))).toBe(
      'vendor-player'
    );
    expect(getManualChunkName(modulePath('media-icons', 'dist/icons/play.js'))).toBe(
      'vendor-player'
    );
  });

  it('also leaves framework-independent TanStack packages to Rollup', () => {
    expect(getManualChunkName(modulePath('@tanstack/query-core/build/modern'))).toBeUndefined();
    expect(getManualChunkName(modulePath('@tanstack/pacer/dist'))).toBeUndefined();
    expect(getManualChunkName(modulePath('@tanstack/table-core/build/lib'))).toBeUndefined();
  });

  it('ranks shared first-paint chunks above the lazily loaded player', () => {
    // Rolldown gives a module to the highest-priority group that captures it, including
    // dependencies pulled in by another group.
    const priority = (name: string) =>
      manualChunkGroups.find((group) => group.name === name)?.priority ?? 0;
    const groupFor = (id: string) =>
      [...manualChunkGroups].sort((a, b) => b.priority - a.priority).find((g) => g.test(id))?.name;

    expect(priority('vendor-react')).toBeGreaterThan(priority('vendor-player'));
    expect(priority('vendor-floating-ui')).toBeGreaterThan(priority('vendor-player'));
    expect(priority('vendor-three')).toBeGreaterThan(priority('vendor-xr-examples'));
    expect(groupFor('\0vite/preload-helper.js')).toBe('vendor-react');
    expect(groupFor(modulePath('@vidstack/react', 'prod/vidstack.js'))).toBe('vendor-player');
  });
});
