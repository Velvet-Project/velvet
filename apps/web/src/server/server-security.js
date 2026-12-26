const originOf = (value) => {
  try {
    return new URL(value).origin;
  } catch {
    return null;
  }
};

const buildContentSecurityDirectives = ({ oidcAuthority } = {}) => {
  const oidcOrigin = oidcAuthority ? originOf(oidcAuthority) : null;
  return {
    defaultSrc: ["'self'"],
    // No inline scripts (index.html loads /velvet-entry.js), no eval and no WebAssembly.
    scriptSrc: ["'self'"],
    scriptSrcAttr: ["'none'"],
    // React and Vidstack set style attributes at runtime; inline styles stay allowed.
    styleSrc: ["'self'", "'unsafe-inline'", 'https://fonts.googleapis.com'],
    fontSrc: ["'self'", 'data:', 'https://fonts.gstatic.com'],
    imgSrc: ["'self'", 'data:', 'blob:'],
    mediaSrc: ["'self'", 'blob:'],
    connectSrc: ["'self'", 'blob:', ...(oidcAuthority ? [oidcAuthority] : [])],
    workerSrc: ["'self'", 'blob:'],
    frameSrc: ["'none'"],
    frameAncestors: ["'none'"],
    objectSrc: ["'none'"],
    baseUri: ["'self'"],
    // Sign-out is a form POST that the gateway redirects to the provider's end-session page.
    formAction: ["'self'", ...(oidcOrigin ? [oidcOrigin] : [])],
    // Off (Helmet adds it): on a plain HTTP page it sends the app's own scripts and styles to HTTPS.
    upgradeInsecureRequests: null,
  };
};

// Client apps (/apps/<slug>/) may compile WebAssembly; nothing else is relaxed.
export const buildClientAppContentSecurityDirectives = (options = {}) => ({
  ...buildContentSecurityDirectives(options),
  scriptSrc: ["'self'", "'wasm-unsafe-eval'"],
});

export const buildHelmetOptions = ({ oidcAuthority } = {}) => ({
  contentSecurityPolicy: {
    directives: buildContentSecurityDirectives({ oidcAuthority }),
  },
  crossOriginEmbedderPolicy: false,
  // Other sites get no referrer. Not no-referrer: with it a browser sends `Origin: null` on the
  // sign-out form, which the cross-site request guard refuses.
  referrerPolicy: { policy: 'same-origin' },
  crossOriginResourcePolicy: { policy: 'cross-origin' },
  // For Web's own host name only (Helmet adds the names below it): other services there may use HTTP.
  strictTransportSecurity: { includeSubDomains: false },
});
