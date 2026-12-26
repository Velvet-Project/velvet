// Node's default is 16 KB for the request line and all headers together. A scene list or search
// names up to 350 hidden items, about 19 KB, next to the cookies.
const MAX_HEADER_BYTES = 32 * 1024;

/**
 * Options for every listener Web opens (HTTP and HTTPS). Behind a proxy, its upstream connection
 * stays available between page visits. Direct installations retain Node's default idle timeout.
 * Request deadlines are unchanged.
 */
export const listenerOptions = ({ behindProxy, rangeCount, proxySecret } = {}) => ({
  maxHeaderSize: MAX_HEADER_BYTES,
  ...(behindProxy || rangeCount || proxySecret ? { keepAliveTimeout: 95_000 } : {}),
});
