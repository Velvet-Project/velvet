/**
 * Path segments that are bearer credentials: the segment right after each prefix grants access on
 * its own, so it is never written to a log (logger.js redacts it). The routes that carry one:
 * - the DeoVR adapter's media, `/deovr/m/:grant/...` (`/m/:grant/...` relative to its mount), which
 *   HereSphere's media links use too, and HereSphere's event server, `/heresphere/e/:grant`;
 * - the VR Hub's playback events, `/api/headset/v1/events/:grant`, and its external playback
 *   handles, `/api/headset/v1/handoffs/:grantId` (`/events/...` and `/handoffs/...` relative to
 *   the mount, which is what the request log sees);
 * - Core's playback grants, `/api/v1/playback-grants/{grant}/...`;
 * - Core's external playback grants, `/api/v1/external-playback/{grantId}`;
 * - Core's device links, `/api/v1/timed-action-links/{token}/...`;
 * - Core's device download links, `/api/v1/device-download-files/{token}/...`.
 * A route added with a grant, token or ticket in its path must be listed here; the logger tests
 * check every gateway route (velvet-gateway-routes.js) against this list.
 */
export const BEARER_PATH_PREFIXES = Object.freeze([
  '/deovr/m/',
  '/m/',
  '/heresphere/e/',
  '/api/headset/v1/events/',
  '/api/headset/v1/handoffs/',
  '/events/',
  '/handoffs/',
  '/api/v1/playback-grants/',
  '/api/v1/protocol-resources/',
  '/api/v1/external-playback/',
  '/api/v1/timed-action-links/',
  '/api/v1/device-download-files/',
]);

// Path parameters whose value is a bearer credential.
export const BEARER_PATH_PARAMETERS = Object.freeze(['grant', 'grantId', 'token', 'ticket']);

const escape = (text) => text.replace(/[.*+?^${}()|[\]\\/]/g, '\\$&');

/** Matches a bearer prefix and the segment after it (the segment is group 2). */
export const BEARER_PATH_SEGMENT = new RegExp(
  `(${BEARER_PATH_PREFIXES.map(escape).join('|')})([^/\\s?#'"]+)`,
  'gi'
);
