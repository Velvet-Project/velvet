// The first playlist of a protocol player's stream (DeoVR, HereSphere, the VR Hub, Jellyfin/Emby).
// Core needs a moment before a new session has one and answers 425 until then, which players do
// not know. So the gateway waits for it, in one session: who asks for the same stream again within
// a few seconds gets the session already being prepared, not another one.

// Core holds one question for at most 10 s (playbackMasterWait), so each may take a little longer.
const ASK_MS = 15_000;
// One request's whole wait, below the 30 s after which some proxies give up on a silent answer.
const TOTAL_MS = 25_000;
// Between two questions, for a Core that answers 425 at once.
const PAUSE_MS = 500;
// How long a stream nobody is asking for is remembered.
const SHARE_MS = 20_000;
const REMEMBERED_MAX = 500;
// Requests waiting at once, each on a connection to Core. Past these a request asks once.
const WAITING_MAX = 64;
const WAITING_PER_LOGIN = 8;

const PREPARING = 425;

/** Aborts when the player hangs up before its answer is complete. */
const hungUp = (response) => {
  const controller = new AbortController();
  if (response?.destroyed) controller.abort();
  response?.once?.('close', () => controller.abort());
  return controller.signal;
};

const pause = (ms, signal) =>
  new Promise((resolve) => {
    const timer = setTimeout(done, ms);
    function done() {
      clearTimeout(timer);
      signal.removeEventListener('abort', done);
      resolve();
    }
    signal.addEventListener('abort', done, { once: true });
  });

/** What a player gets while its stream is not ready: a 503, which players retry, unlike a 4xx. */
export function answerPreparing(response) {
  response.setHeader('Retry-After', '1');
  response.setHeader('Cache-Control', 'no-store');
  return response.status(503).json({ error: 'playback_preparing' });
}

export function createFirstStreams({
  askMs = ASK_MS,
  totalMs = TOTAL_MS,
  pauseMs = PAUSE_MS,
  shareMs = SHARE_MS,
  rememberedMax = REMEMBERED_MAX,
  waitingMax = WAITING_MAX,
  waitingPerLogin = WAITING_PER_LOGIN,
} = {}) {
  const streams = new Map();
  const waiting = new Map();
  let waitingNow = 0;

  /**
   * Asks for a session's playlist until it is there: `ask(sessionId, { wait, signal })` resolves to
   * Core's answer. Resolves to that answer, `{ preparing: true }` when it is still not ready, or
   * null when the player hung up.
   */
  const ready = async ({ login, sessionId, ask, response, gone = hungUp(response) }) => {
    const own = waiting.get(login) || 0;
    const wait = waitingNow < waitingMax && own < waitingPerLogin;
    if (wait) {
      waitingNow += 1;
      waiting.set(login, own + 1);
    }
    const until = Date.now() + totalMs;
    try {
      for (;;) {
        if (gone.aborted) return null;
        const limit = AbortSignal.timeout(Math.max(1, Math.min(askMs, until - Date.now())));
        let upstream;
        try {
          upstream = await ask(sessionId, { wait, signal: AbortSignal.any([gone, limit]) });
        } catch (error) {
          if (gone.aborted) return null;
          if (limit.aborted) return { preparing: true };
          throw error;
        }
        if (upstream.status !== PREPARING) return upstream;
        await upstream.body?.cancel();
        if (!wait || Date.now() + pauseMs >= until) return { preparing: true };
        await pause(pauseMs, gone);
      }
    } finally {
      if (wait) {
        waitingNow -= 1;
        const left = waiting.get(login) - 1;
        if (left) waiting.set(login, left);
        else waiting.delete(login);
      }
    }
  };

  /**
   * A stream without a session of its own: `start()` makes one, unless this `login` is already
   * being served the same `delivery`. `end(sessionId)` ends one that was never played and that
   * nobody asks for anymore. Resolves to `{ sessionId, upstream }`, `upstream` as from `ready`.
   */
  const open = async ({ login, delivery, start, ask, end, response, head = false }) => {
    const gone = hungUp(response);
    const key = JSON.stringify([login, delivery]);
    let replaced = false;
    for (;;) {
      let stream = streams.get(key);
      const shared = Boolean(stream);
      if (!stream) {
        stream = {
          session: Promise.resolve().then(start),
          asking: 0,
          played: false,
          // Nobody was asking for a while, so it may have ended unnoticed.
          remembered: false,
          timer: null,
        };
        if (streams.size < rememberedMax) streams.set(key, stream);
      }
      const forget = () => {
        if (streams.get(key) === stream) streams.delete(key);
      };
      const { remembered } = stream;
      clearTimeout(stream.timer);
      stream.asking += 1;
      let sessionId = '';
      let over = false;
      try {
        sessionId = await stream.session;
        const upstream = await ready({ login, sessionId, ask, gone });
        // Gone, failed, refused or busy: the next request starts anew.
        over = Boolean(upstream?.status >= 400);
        if (over) forget();
        // A session that was there before may be gone, or failed by a restart of Core: one new one
        // takes its place. A new session's failure is passed on, never repeated.
        const { status } = upstream || {};
        if (!replaced && ((shared && status === 404) || (remembered && status === 409))) {
          replaced = true;
          await upstream.body?.cancel();
          continue;
        }
        if (upstream?.status < 400 && !head) stream.played = true;
        return { sessionId, upstream };
      } catch (error) {
        if (!sessionId) forget();
        throw error;
      } finally {
        stream.asking -= 1;
        if (stream.asking === 0) stream.remembered = true;
        if (sessionId && !over && stream.asking === 0) {
          stream.timer = setTimeout(() => {
            forget();
            if (!stream.played) Promise.resolve(end?.(sessionId)).catch(() => undefined);
          }, shareMs);
          stream.timer.unref?.();
        }
      }
    }
  };

  return { open, ready };
}
