import { afterEach, describe, expect, it } from 'vitest';

import { preloadAppShell } from '../appShellPreload';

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

  it('does nothing without the build list (development)', () => {
    preloadAppShell();

    expect(modulepreloads()).toEqual([]);
  });
});
