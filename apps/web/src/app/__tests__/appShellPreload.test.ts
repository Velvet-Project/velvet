import { afterEach, describe, expect, it } from 'vitest';

import { preloadAppShell, preloadSceneGrid } from '../appShellPreload';

const modulepreloads = () =>
  Array.from(document.head.querySelectorAll('link[rel="modulepreload"]'), (link) =>
    link.getAttribute('href')
  );

describe('preloadAppShell', () => {
  afterEach(() => {
    document.head.innerHTML = '';
  });

  it('adds a modulepreload link for each app shell chunk the build lists', () => {
    document.head.innerHTML =
      '<link rel="modulepreload" href="/assets/vendor-react.js">' +
      '<meta name="velvet-app-shell" content="/assets/App.js /assets/vendor-react.js /assets/sdk.js">';

    preloadAppShell();
    preloadAppShell();

    expect(modulepreloads()).toEqual([
      '/assets/vendor-react.js',
      '/assets/App.js',
      '/assets/sdk.js',
    ]);
  });

  it('only preloads Home dependencies on the root route, once per file', () => {
    document.head.innerHTML =
      '<meta name="velvet-app-shell" content="/shell.js"><meta name="velvet-home" content="/shell.js /home.js">';
    const original = location.href;
    try {
      history.replaceState(null, '', '/scenes');
      preloadAppShell();
      expect(modulepreloads()).toEqual(['/shell.js']);
      history.replaceState(null, '', '/');
      preloadAppShell();
      expect(modulepreloads()).toEqual(['/shell.js', '/home.js']);
    } finally {
      history.replaceState(null, '', original);
    }
  });

  it('warms the shared grid once at low priority, after Home', () => {
    document.head.innerHTML = '<meta name="velvet-scenes" content="/grid.js /cards.js">';
    preloadAppShell();
    expect(modulepreloads()).toEqual([]);
    preloadSceneGrid();
    preloadSceneGrid();
    expect(modulepreloads()).toEqual(['/grid.js', '/cards.js']);
    expect(document.head.querySelector('link')?.fetchPriority).toBe('low');
  });

  it.each(['/scenes', '/films'])('starts the shared grid immediately on %s', (path) => {
    document.head.innerHTML =
      '<meta name="velvet-scenes" content="/grid.js"><meta name="velvet-home" content="/home.js">';
    const original = location.href;
    try {
      history.replaceState(null, '', path);
      preloadAppShell();
      expect(modulepreloads()).toEqual(['/grid.js']);
    } finally {
      history.replaceState(null, '', original);
    }
  });

  it.each(['/studios', '/performers/', '/categories'])(
    'starts the directory on %s only',
    (path) => {
      document.head.innerHTML = '<meta name="velvet-entities" content="/directory.js">';
      const original = location.href;
      try {
        history.replaceState(null, '', '/studio/123');
        preloadAppShell();
        expect(modulepreloads()).toEqual([]);
        history.replaceState(null, '', path);
        preloadAppShell();
        expect(modulepreloads()).toEqual(['/directory.js']);
      } finally {
        history.replaceState(null, '', original);
      }
    }
  );

  it('does nothing without the build list (development)', () => {
    preloadAppShell();

    expect(modulepreloads()).toEqual([]);
  });
});
