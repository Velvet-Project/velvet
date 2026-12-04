// One Core call as a browser session: a 401 refreshes the access token once and replays; a
// final 401 ends the session. Shared by the Velvet gateway and the headset API.
export async function fetchWithSessionRenewal({
  request,
  response,
  send,
  refreshSessionAccessToken,
  expireSession,
  logger,
  canReplay = true,
}) {
  let upstream = await send();
  if (
    upstream.status === 401 &&
    canReplay &&
    typeof refreshSessionAccessToken === 'function' &&
    request.session?.tokens?.refresh_token
  ) {
    let renewalUnavailable = false;
    try {
      const refreshed = await refreshSessionAccessToken(request);
      if (typeof refreshed === 'string' && refreshed.trim()) {
        await upstream.body?.cancel();
        upstream = await send();
      } else {
        renewalUnavailable = true;
      }
    } catch (error) {
      // Only a definitive refresh-grant rejection ends the session.
      // Outages and provider configuration errors must remain retryable.
      renewalUnavailable = error?.error !== 'invalid_grant';
      logger?.warn('OIDC access token refresh failed', {
        request_id: request.requestId,
        error: error?.message || String(error),
      });
    }
    if (renewalUnavailable) {
      await upstream.body?.cancel();
      return { kind: 'renewal_unavailable' };
    }
  }
  let expired = false;
  if (
    upstream.status === 401 &&
    request.session?.tokens?.access_token &&
    typeof expireSession === 'function'
  ) {
    response.setHeader('X-Velvet-Session-Expired', 'true');
    expired = true;
    try {
      await expireSession(request);
    } catch (error) {
      logger?.warn('Expired OIDC session could not be destroyed', {
        request_id: request.requestId,
        error: error?.message || String(error),
      });
    }
  }
  return { kind: 'response', upstream, expired };
}
