/**
 * A per-address budget for refused sign-ins. A request is refused only when its address has already
 * used the budget; in-flight requests never count (express-rate-limit adds one on arrival), so a
 * burst of signed-in reads is never throttled. Keyed on the gateway's client address.
 */
import { clientAddressKey } from '../../../server/client-address.js';

export function createFailedLoginLimiter({
  windowMs,
  max,
  trustedProxies = null,
  message,
  now = Date.now,
  maxEntries = 10_000,
}) {
  const listOf = typeof trustedProxies === 'function' ? trustedProxies : () => trustedProxies;
  // Insertion-ordered, so the oldest address is evicted first.
  const entries = new Map();
  const keyOf = (req) => clientAddressKey(req, listOf());
  const liveEntry = (key) => {
    const entry = entries.get(key);
    if (entry && entry.resetAt <= now()) {
      entries.delete(key);
      return undefined;
    }
    return entry;
  };

  const gate = (req, res, next) => {
    const entry = liveEntry(keyOf(req));
    if (entry && entry.hits >= max) {
      res.setHeader('Retry-After', String(Math.max(1, Math.ceil((entry.resetAt - now()) / 1000))));
      return res.status(429).json(message);
    }
    return next();
  };

  const recordFailure = (req) => {
    const key = keyOf(req);
    const entry = liveEntry(key);
    if (entry) {
      entry.hits += 1;
      return;
    }
    if (entries.size >= maxEntries) entries.delete(entries.keys().next().value);
    entries.set(key, { hits: 1, resetAt: now() + windowMs });
  };

  return { gate, recordFailure };
}
