import rateLimit from 'express-rate-limit';

import { clientAddressKey } from './client-address.js';

/**
 * express-rate-limit keyed on the client address (client-address.js): the socket peer, or the
 * forwarded client only behind a proxy or CDN range listed in VELVET_WEB_TRUSTED_PROXIES. Never
 * req.ip. Behind an unlisted proxy every client shares the proxy's budget, so list the proxy there.
 * The only express-rate-limit user in Web (trust-policy-guard.node.test.js); a caller's options
 * cannot replace the key.
 *
 * `trustedProxies` is the parsed list, or a function returning it, for a limiter built before the
 * gateway hands its list over (the Jellyfin module's).
 *
 * `partition` optionally splits one address's budget into separate buckets (one per signed-in
 * client, say): it returns a short opaque string, and the key stays the address followed by it, so
 * a partition can only narrow a bucket, never move a request to another address's.
 */
export const addressRateLimit = ({ trustedProxies = null, partition = null, ...options }) => {
  const listOf = typeof trustedProxies === 'function' ? trustedProxies : () => trustedProxies;
  const partitionOf = typeof partition === 'function' ? partition : () => '';
  const keyOf = (request) => {
    const address = clientAddressKey(request, listOf());
    const part = partitionOf(request);
    return part ? `${address}|${part}` : address;
  };
  const limiter = rateLimit({
    standardHeaders: true,
    legacyHeaders: false,
    ...options,
    keyGenerator: keyOf,
    // The key is already an address bucket (IPv6 folded to /64), not req.ip.
    validate: { keyGeneratorIpFallback: false },
  });
  /** The hits counted for request's bucket in the current window, without counting this one. */
  limiter.hitsFor = async (request) => {
    const info = await limiter.getKey(keyOf(request));
    return info && info.resetTime?.getTime() > Date.now() ? info.totalHits : 0;
  };
  return limiter;
};
