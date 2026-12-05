/** Safari plays HLS natively; every other browser plays it through the bundled hls.js. */
export const isSafariUserAgent = (userAgent: string): boolean => {
  const normalized = userAgent.toLowerCase();

  return (
    normalized.includes('safari') &&
    !/(chrome|chromium|crios|fxios|edgios|android)/.test(normalized)
  );
};
