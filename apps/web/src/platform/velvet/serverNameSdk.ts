import { getSystemInfo } from './generated';
import { callVelvetSdk, compatibleVelvetSignal } from './sdkTransport';

/** The server name system info answers a signed-in caller; empty when none is set. */
export const readServerName = async (signal?: AbortSignal): Promise<string> =>
  (
    await callVelvetSdk(() =>
      getSystemInfo({ signal: compatibleVelvetSignal(signal), throwOnError: true })
    )
  ).serverName?.trim() ?? '';
