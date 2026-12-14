// Batches journey samples and ships them to Velvet Server. Best-effort: failed batches are
// dropped, and a server that reports collection disabled stops all sending for the session.
import type { JourneySample } from './journeys';

export type JourneySendResult = 'sent' | 'failed' | 'disabled';

/** Transport seam; the production implementation uses the generated SDK (journeySdkSender.ts). */
export type JourneySender = (
  samples: JourneySample[],
  options: { keepalive: boolean }
) => Promise<JourneySendResult>;

interface JourneyReporterOptions {
  send: JourneySender;
  target: Pick<Window, 'addEventListener' | 'removeEventListener'>;
  document: Pick<Document, 'addEventListener' | 'removeEventListener' | 'visibilityState'>;
  onHidden?: () => void;
  maxBatch?: number;
  flushIntervalMs?: number;
}

export interface JourneyReporter {
  record: (sample: JourneySample) => void;
  flush: (options?: { keepalive?: boolean }) => Promise<void>;
  isDisabled: () => boolean;
  stop: () => void;
}

export const createJourneyReporter = ({
  send,
  target,
  document: doc,
  onHidden,
  maxBatch = 50,
  flushIntervalMs = 30_000,
}: JourneyReporterOptions): JourneyReporter => {
  let queue: JourneySample[] = [];
  let disabled = false;

  const flush = async ({ keepalive = false }: { keepalive?: boolean } = {}) => {
    while (!disabled && queue.length > 0) {
      const batch = queue.slice(0, maxBatch);
      queue = queue.slice(maxBatch);
      let result: JourneySendResult;
      try {
        result = await send(batch, { keepalive });
      } catch {
        result = 'failed';
      }
      if (result === 'failed') {
        // A lost response may still mean the server stored the batch. Do not double count it.
        console.warn('Performance timing upload failed.');
      }
      if (result === 'disabled') {
        disabled = true;
        queue = [];
      }
      // On unload only one keepalive request is reliable; ship the rest next time.
      if (keepalive) return;
    }
  };

  const onVisibilityChange = () => {
    if (doc.visibilityState !== 'hidden') return;
    onHidden?.();
    void flush({ keepalive: true });
  };
  const onPageHide = () => {
    onHidden?.();
    void flush({ keepalive: true });
  };

  doc.addEventListener('visibilitychange', onVisibilityChange);
  target.addEventListener('pagehide', onPageHide);
  const interval = setInterval(() => void flush(), flushIntervalMs);

  return {
    record: (sample) => {
      if (disabled) return;
      queue.push(sample);
      if (queue.length >= maxBatch) void flush();
    },
    flush,
    isDisabled: () => disabled,
    stop: () => {
      clearInterval(interval);
      doc.removeEventListener('visibilitychange', onVisibilityChange);
      target.removeEventListener('pagehide', onPageHide);
    },
  };
};
