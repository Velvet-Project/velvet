import '@testing-library/jest-dom/vitest';
import { beforeEach } from 'vitest';
import { i18n } from '@lingui/core';

const NativeResponse = globalThis.Response;

class TestResponse extends NativeResponse {
  constructor(body?: BodyInit | null, init: ResponseInit = {}) {
    const trimmed = typeof body === 'string' ? body.trimStart() : '';
    const headers = new Headers(init.headers);
    if (!headers.has('Content-Type') && (trimmed.startsWith('{') || trimmed.startsWith('['))) {
      headers.set('Content-Type', 'application/json');
    }
    super(body, { ...init, headers });
  }
}

globalThis.Response = TestResponse;

const createStorageMock = (): Storage => {
  let store = new Map<string, string>();

  return {
    get length() {
      return store.size;
    },
    clear() {
      store = new Map<string, string>();
    },
    getItem(key: string) {
      return store.has(key) ? (store.get(key) ?? null) : null;
    },
    key(index: number) {
      return Array.from(store.keys())[index] ?? null;
    },
    removeItem(key: string) {
      store.delete(key);
    },
    setItem(key: string, value: string) {
      store.set(key, String(value));
    },
  };
};

const hasStorageMethods = (storage: unknown): storage is Storage =>
  typeof storage === 'object' &&
  storage !== null &&
  typeof (storage as Storage).getItem === 'function' &&
  typeof (storage as Storage).setItem === 'function' &&
  typeof (storage as Storage).removeItem === 'function' &&
  typeof (storage as Storage).clear === 'function';

const ensureStorage = (name: 'localStorage' | 'sessionStorage') => {
  const existing = globalThis[name];
  if (hasStorageMethods(existing)) {
    return;
  }

  const storage = createStorageMock();

  Object.defineProperty(globalThis, name, {
    value: storage,
    configurable: true,
    writable: true,
  });

  if (typeof window !== 'undefined') {
    Object.defineProperty(window, name, {
      value: storage,
      configurable: true,
      writable: true,
    });
  }
};

const ensureWindowScrollTo = () => {
  if (typeof window === 'undefined') return;

  Object.defineProperty(window, 'scrollTo', {
    value: () => undefined,
    configurable: true,
    writable: true,
  });
};

// jsdom has no Element.scrollTo; the router uses it to reset the app scroll surface.
const ensureElementScrollTo = () => {
  if (typeof Element === 'undefined' || typeof Element.prototype.scrollTo === 'function') return;

  Element.prototype.scrollTo = function scrollTo(
    this: Element,
    optionsOrX?: ScrollToOptions | number,
    y?: number
  ) {
    const options = typeof optionsOrX === 'object' ? optionsOrX : { left: optionsOrX, top: y };
    if (typeof options?.top === 'number') this.scrollTop = options.top;
    if (typeof options?.left === 'number') this.scrollLeft = options.left;
  };
};

ensureStorage('localStorage');
ensureStorage('sessionStorage');
ensureWindowScrollTo();
ensureElementScrollTo();
// jsdom exposes these methods without implementing media playback or a canvas context.
if (typeof HTMLMediaElement !== 'undefined') {
  HTMLMediaElement.prototype.load = () => undefined;
  HTMLMediaElement.prototype.play = () => Promise.resolve();
  HTMLMediaElement.prototype.pause = () => undefined;
}
if (typeof HTMLCanvasElement !== 'undefined') {
  HTMLCanvasElement.prototype.getContext = () => null;
}
// Headless UI observes dropdown movement; jsdom has no layout or ResizeObserver.
globalThis.ResizeObserver = class {
  observe() {}
  unobserve() {}
  disconnect() {}
};
i18n.load('en', {});
i18n.activate('en');

beforeEach(() => {
  ensureStorage('localStorage');
  ensureStorage('sessionStorage');
  ensureWindowScrollTo();
});
