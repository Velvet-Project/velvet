import React, { useEffect, useState } from 'react';
import { t } from '@lingui/core/macro';
import { mediaProtocol } from '../platform/performance/playbackTiming';

// Mount inside Settings. Do not retain URLs, identify hosts or infer why a
// browser negotiated TCP. Browsers choose their own transport to the server.
export default function PlaybackConnection({ session }: { session: string }) {
  const [protocol, setProtocol] = useState<string>();
  useEffect(() => {
    if (typeof PerformanceObserver === 'undefined') return;
    const observer = new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) {
        const value = mediaProtocol(entry as PerformanceResourceTiming, location.origin, session);
        if (value) setProtocol(value);
      }
    });
    try {
      observer.observe({ type: 'resource', buffered: true });
    } catch {
      observer.disconnect();
    }
    return () => observer.disconnect();
  }, [session]);
  return (
    <div className="px-3 py-2 text-xs text-pearl-400">
      {t`Server address`} · {protocol ?? t`Unknown`}
    </div>
  );
}
