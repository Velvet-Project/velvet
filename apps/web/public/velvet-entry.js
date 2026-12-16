// Pre-bundle entry tasks. Loaded as a classic, parser-blocking script from index.html so the
// viewport override applies before first layout. Kept external (not inline) so the gateway's
// Content-Security-Policy can use `script-src 'self'` without 'unsafe-inline'.
(function () {
  // Keep the first layout in sync with i18n/runtime.ts, including the legacy Hebrew tag.
  var locale = navigator.language;
  try {
    var stored = window.localStorage.getItem('app_locale');
    if (
      /^(ar|de|en|es|fa|fr|he|it|iw|ja|pt|ru)(-|$)/i.test(stored) ||
      (/^tlh(-|$)/i.test(stored) && document.querySelector('meta[name="velvet-klingon-complete"]'))
    ) {
      locale = stored;
    }
  } catch {
    // Fall back to the browser language when storage is unavailable.
  }
  document.documentElement.dir = /^(ar|fa|he|iw)(-|$)/i.test(locale) ? 'rtl' : 'ltr';
})();

(function () {
  // DeoVR / Quest / Pico viewport override
  // These browsers report a very large virtual viewport that makes UI elements
  // feel oversized. Lock to 1280px wide for a comfortable viewing distance.
  var ua = navigator.userAgent || '';
  if (!/DeoVR|OculusBrowser|Pico/i.test(ua)) return;
  var vp = document.querySelector('meta[name="viewport"]');
  if (vp) vp.setAttribute('content', 'width=1280, initial-scale=1.0, user-scalable=no');

  // Only headset browsers need the viewport diagnostic.
  function buildPayload() {
    return {
      source: 'spa-entry-beacon',
      viewport: window.innerWidth + 'x' + window.innerHeight,
      screen: window.screen.width + 'x' + window.screen.height,
      dpr: window.devicePixelRatio || 1,
    };
  }

  function sendViewportDebug() {
    try {
      var payload = JSON.stringify(buildPayload());

      if (navigator.sendBeacon) {
        navigator.sendBeacon(
          '/api/client-debug/viewport',
          new Blob([payload], { type: 'application/json' })
        );
        return;
      }

      fetch('/api/client-debug/viewport', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: payload,
        keepalive: true,
      }).catch(function () {});
    } catch (e) {
      // Best effort only.
    }
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', sendViewportDebug, { once: true });
  } else {
    sendViewportDebug();
  }
})();

// Add a preconnect for the configured browser identity provider.
(function () {
  try {
    var configPromise = window.__velvetRuntimeConfigPromise;
    var embedded = document.querySelector('meta[name="velvet-config"]');
    if (!configPromise && embedded && embedded.content) {
      window.__velvetRuntimeConfig = JSON.parse(decodeURIComponent(embedded.content));
      configPromise = Promise.resolve(window.__velvetRuntimeConfig);
      window.__velvetRuntimeConfigPromise = configPromise;
    }
    if (!configPromise) {
      configPromise = fetch('/api/config').then(function (res) {
        if (!res.ok) throw new Error('Config fetch failed: ' + res.status);
        return res.json().then(function (cfg) {
          window.__velvetRuntimeConfig = cfg;
          return cfg;
        });
      });
      window.__velvetRuntimeConfigPromise = configPromise;
    }

    configPromise
      .then(function (cfg) {
        var authority = (cfg && cfg.VITE_OIDC_AUTHORITY) || '';
        if (authority) {
          var link = document.createElement('link');
          link.rel = 'preconnect';
          link.href = authority;
          document.head.appendChild(link);
        }
      })
      .catch(function () {});
  } catch (e) {
    // Best effort only.
  }
})();

// Fetch the account module while the main bundle loads. Device activation
// doesn't use the browser account. Evaluation still waits for bootstrap.
(function () {
  var account = document.querySelector('meta[name="velvet-account"]');
  if (!account || !account.content) return;
  if (/^\/activate\/?$/.test(window.location.pathname)) return;
  account.content.split(' ').forEach(function (href) {
    var link = document.createElement('link');
    link.rel = 'modulepreload';
    link.crossOrigin = '';
    link.href = href;
    document.head.appendChild(link);
  });
})();
