// Discovery only. The public TLS proxy owns QUIC and the TCP fallback.
export function configureHttp3Advertisement(app, env) {
  const mode = env.VELVET_WEB_HTTP3?.trim().toLowerCase();
  if (!mode || mode === 'false') return;
  if (mode !== 'true' && mode !== 'clear') {
    throw new Error('VELVET_WEB_HTTP3 must be true, false or clear.');
  }
  const origin = URL.parse(env.PUBLIC_URL);
  if (origin?.protocol !== 'https:' || origin.href !== origin.origin + '/' || origin.port === '0') {
    throw new Error('VELVET_WEB_HTTP3 requires an HTTPS origin in PUBLIC_URL.');
  }
  const value = mode === 'clear' ? 'clear' : `h3=":${origin.port || '443'}"; ma=300`;
  // req.host and req.secure follow the gateway's proxy trust policy.
  app.use((req, res, next) => {
    const host = req.host?.toLowerCase();
    if (req.secure && (host === origin.host || (!origin.port && host === origin.host + ':443'))) {
      res.setHeader('Alt-Svc', value);
    }
    next();
  });
}
