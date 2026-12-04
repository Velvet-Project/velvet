import crypto from 'crypto';

export const normalizePlaybackProgress = (positionSeconds, durationSeconds) => {
  const normalizedDuration = Math.max(0, Number(durationSeconds) || 0);
  const normalizedPosition = Math.max(0, Number(positionSeconds) || 0);

  return {
    positionSeconds:
      normalizedDuration > 0
        ? Math.min(normalizedPosition, normalizedDuration)
        : normalizedPosition,
    durationSeconds: normalizedDuration,
  };
};

const MAX_PROTOCOL_SESSIONS = 128;
const MAX_PROTOCOL_REPORTS_PER_SESSION = 8;
const VALID_LIFECYCLE_KINDS = new Set(['started', 'progress', 'stopped']);
const protocolSessions = new Map();
const protocolQueues = new Map();
const protocolQueueDepth = new Map();
const pendingProtocolEvents = new Map();
const CANONICAL_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;
const PROTOCOL_TAIL_TTL_SECONDS = 6 * 60 * 60;

export const createProtocolLifecycleTailStore = (keyValueStore) => {
  const keyFor = (userId, canonicalSceneId) => {
    const digest = crypto
      .createHash('sha256')
      .update(`${userId}\u0000${canonicalSceneId}`)
      .digest('hex');
    return `playback:protocol-tail:${digest}`;
  };

  return {
    load: async (userId, canonicalSceneId) =>
      keyValueStore?.get?.(keyFor(userId, canonicalSceneId)),
    save: async (userId, canonicalSceneId, tail) =>
      Boolean(
        await keyValueStore?.set?.(
          keyFor(userId, canonicalSceneId),
          {
            sequence: tail.sequence,
            kind: tail.kind,
            eventId: tail.eventId,
            updatedAt: new Date().toISOString(),
          },
          PROTOCOL_TAIL_TTL_SECONDS
        )
      ),
  };
};

const nextProtocolLifecycle = (userId, canonicalSceneId, requestedKind) => {
  const key = `${userId}\u0000${canonicalSceneId}`;
  const current = protocolSessions.get(key) || { sequence: 0, kind: '' };
  const kind =
    current.kind === '' || current.kind === 'stopped'
      ? 'started'
      : requestedKind === 'started'
        ? 'progress'
        : requestedKind;
  return { key, sequence: current.sequence + 1, kind };
};

const acceptProtocolLifecycle = (lifecycle) => {
  protocolSessions.delete(lifecycle.key);
  if (lifecycle.kind !== 'stopped') {
    protocolSessions.set(lifecycle.key, {
      sequence: lifecycle.sequence,
      kind: lifecycle.kind,
    });
  }
  if (protocolSessions.size > MAX_PROTOCOL_SESSIONS) {
    protocolSessions.delete(protocolSessions.keys().next().value);
  }
};

export const toNormalizedProtocolPlaybackEvent = (
  canonicalSceneId,
  positionSeconds,
  durationSeconds,
  kind = 'progress',
  { eventId = crypto.randomUUID(), sequence = 0, playbackRate = 1, loopStartMs, loopEndMs } = {}
) => {
  const progress = normalizePlaybackProgress(positionSeconds, durationSeconds);
  return {
    eventId,
    sequence,
    kind,
    canonicalSceneId: String(canonicalSceneId),
    positionMs: Math.round(progress.positionSeconds * 1000),
    durationMs: Math.round(progress.durationSeconds * 1000),
    playbackRate: Math.min(4, Math.max(0.25, Number(playbackRate) || 1)),
    ...(Number.isFinite(loopStartMs) ? { loopStartMs } : {}),
    ...(Number.isFinite(loopEndMs) ? { loopEndMs } : {}),
    reason: 'protocol',
  };
};

export const reportProtocolPlaybackProgress = (
  playbackStore,
  userId,
  itemId,
  positionSeconds,
  durationSeconds,
  {
    kind = 'progress',
    resolveCanonicalSceneId,
    loadLifecycleTail,
    lifecycleTailStore,
    playbackRate,
    loopStartMs,
    loopEndMs,
  } = {}
) => {
  if (!playbackStore || !userId || !itemId) return false;
  if (!VALID_LIFECYCLE_KINDS.has(kind)) return false;
  if (
    (loopStartMs != null && (!Number.isFinite(loopStartMs) || loopStartMs < 0)) ||
    (loopEndMs != null && (!Number.isFinite(loopEndMs) || loopEndMs < 0)) ||
    (loopStartMs != null && loopEndMs != null && loopEndMs <= loopStartMs)
  ) {
    return false;
  }
  const normalized = normalizePlaybackProgress(positionSeconds, durationSeconds);
  if (
    (loopStartMs != null && loopStartMs > normalized.durationSeconds * 1000) ||
    (loopEndMs != null && loopEndMs > normalized.durationSeconds * 1000)
  ) {
    return false;
  }
  return Promise.resolve(
    typeof resolveCanonicalSceneId === 'function'
      ? resolveCanonicalSceneId(itemId)
      : CANONICAL_ID.test(String(itemId))
        ? String(itemId)
        : null
  ).then((canonicalSceneId) => {
    if (!canonicalSceneId || !CANONICAL_ID.test(String(canonicalSceneId))) {
      // Until the protocol catalog cutover supplies canonical IDs, preserve the
      // existing client-local resume behavior without inventing a Core identity.
      return playbackStore.updatePlaybackProgress(
        userId,
        String(itemId),
        normalizePlaybackProgress(positionSeconds, durationSeconds).positionSeconds,
        normalizePlaybackProgress(positionSeconds, durationSeconds).durationSeconds
      );
    }
    if (normalizePlaybackProgress(positionSeconds, durationSeconds).durationSeconds <= 0) {
      return false;
    }
    const loadTail =
      typeof lifecycleTailStore?.load === 'function'
        ? () => lifecycleTailStore.load(userId, canonicalSceneId)
        : typeof loadLifecycleTail === 'function'
          ? () => loadLifecycleTail(canonicalSceneId)
          : null;
    if (!loadTail) return false;
    const key = `${userId}\u0000${canonicalSceneId}`;
    if (!protocolQueues.has(key) && protocolQueues.size >= MAX_PROTOCOL_SESSIONS) {
      return false;
    }
    const queueDepth = protocolQueueDepth.get(key) || 0;
    if (queueDepth >= MAX_PROTOCOL_REPORTS_PER_SESSION) return false;
    protocolQueueDepth.set(key, queueDepth + 1);
    const run = async () => {
      if (!protocolSessions.has(key)) {
        const tail = await loadTail();
        if (
          tail &&
          Number.isSafeInteger(tail.sequence) &&
          tail.sequence >= 0 &&
          (tail.kind === '' || VALID_LIFECYCLE_KINDS.has(tail.kind))
        ) {
          protocolSessions.set(key, { sequence: tail.sequence, kind: tail.kind });
        }
      }
      const lifecycle = nextProtocolLifecycle(userId, canonicalSceneId, kind);
      const pending = pendingProtocolEvents.get(key);
      const event =
        pending && pending.sequence === lifecycle.sequence
          ? pending
          : toNormalizedProtocolPlaybackEvent(
              canonicalSceneId,
              positionSeconds,
              durationSeconds,
              lifecycle.kind,
              {
                sequence: lifecycle.sequence,
                playbackRate,
                loopStartMs,
                loopEndMs,
              }
            );
      pendingProtocolEvents.set(key, event);
      if (pendingProtocolEvents.size > MAX_PROTOCOL_SESSIONS) {
        pendingProtocolEvents.delete(pendingProtocolEvents.keys().next().value);
      }
      const accepted =
        typeof lifecycleTailStore?.save === 'function'
          ? await lifecycleTailStore.save(userId, canonicalSceneId, event)
          : await playbackStore.updatePlaybackProgress(
              userId,
              event.canonicalSceneId,
              event.positionMs / 1000,
              event.durationMs / 1000,
              event
            );
      if (accepted) {
        acceptProtocolLifecycle(lifecycle);
        pendingProtocolEvents.delete(key);
        if (typeof lifecycleTailStore?.save === 'function') {
          try {
            await playbackStore.updatePlaybackProgress(
              userId,
              event.canonicalSceneId,
              event.positionMs / 1000,
              event.durationMs / 1000,
              event
            );
          } catch {
            // Optional user-data persistence must not roll back the operational tail.
          }
        }
      }
      return accepted;
    };
    const queued = (protocolQueues.get(key) || Promise.resolve()).then(run, run);
    const tracked = queued.catch(() => undefined);
    protocolQueues.set(key, tracked);
    return queued.finally(() => {
      const remainingDepth = (protocolQueueDepth.get(key) || 1) - 1;
      if (remainingDepth > 0) protocolQueueDepth.set(key, remainingDepth);
      else protocolQueueDepth.delete(key);
      if (protocolQueues.get(key) === tracked) protocolQueues.delete(key);
    });
  });
};

export const resetProtocolPlaybackLifecycleForTests = () => {
  protocolSessions.clear();
  protocolQueues.clear();
  protocolQueueDepth.clear();
  pendingProtocolEvents.clear();
};
