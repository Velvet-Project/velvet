/**
 * The owner's favorites, ratings, resume points and history, written through Core as a player
 * credential's owner. Core checks scope and forwards each call to the user-data plugin; nothing
 * is kept here. Every write names its category's clear generation, read once per client (one
 * client serves one request).
 */
const USER_DATA = '/api/v1/user-data';

const generationIn = (generations, category) => {
  const value = generations?.[category];
  return Number.isSafeInteger(value) && value >= 0 ? value : null;
};

export function createOwnerUserData({ request: send, coreHeaders, libraryId, logger = console }) {
  // A thrown or rejected request (Core unreachable) is logged and reads as 'unavailable'.
  const request = async (...args) => {
    try {
      return await send(...args);
    } catch (error) {
      logger.warn?.('HereSphere owner request failed:', error?.message);
      return null;
    }
  };
  let generations = null;
  const readGenerations = async () => {
    const answer = await request(coreHeaders, USER_DATA);
    generations = answer?.status === 200 ? answer.json?.clearGenerations || null : null;
    return generations;
  };

  // 'saved', 'dropped' (refused by a clear), 'unavailable' or 'failed'.
  // retryAfterClear: a favorite is an edit made now, so it adopts the new generation and retries
  // once; resume and history may predate the clear (as in Web), so they are dropped.
  const write = async (category, path, { method = 'PUT', body, retryAfterClear = false } = {}) => {
    let generation = generationIn(generations || (await readGenerations()), category);
    for (let attempt = 0; attempt < 2; attempt += 1) {
      if (generation === null) return 'unavailable';
      const answer = await request(
        coreHeaders,
        `${path}${path.includes('?') ? '&' : '?'}clearGeneration=${generation}`,
        {
          method,
          ...(body ? { body } : {}),
        }
      );
      if (!answer) return 'unavailable';
      if (answer.status >= 200 && answer.status < 300) return 'saved';
      const error = answer.json?.error;
      if (answer.status === 409 && error?.code === 'user_data_erased') {
        if (!retryAfterClear) return 'dropped';
        generations = { ...(generations || {}), ...(error.details?.clearGenerations || {}) };
        generation =
          generationIn(generations, category) ?? generationIn(await readGenerations(), category);
      } else if (answer.status === 428) {
        generation = generationIn(await readGenerations(), category);
      } else {
        return answer.status === 503 ? 'unavailable' : 'failed';
      }
    }
    return 'dropped';
  };

  const scenePath = (sceneId, leaf) =>
    `/api/v1/libraries/${encodeURIComponent(libraryId)}/scenes/${encodeURIComponent(sceneId)}/${leaf}`;

  return {
    setFavorite: (sceneId, favorite) =>
      write('scene_favorites', scenePath(sceneId, 'favorite'), {
        method: favorite ? 'PUT' : 'DELETE',
        retryAfterClear: true,
      }),
    // A rating of 0.5 to 5 in halves; null clears it. An edit made now, so it retries after a clear.
    setRating: (sceneId, rating) =>
      write('ratings', scenePath(sceneId, 'rating'), {
        method: rating === null ? 'DELETE' : 'PUT',
        ...(rating === null ? {} : { body: { rating } }),
        retryAfterClear: true,
      }),
    putResume: (sceneId, positionMs, durationMs) =>
      write('resume', scenePath(sceneId, 'resume'), { body: { positionMs, durationMs } }),
    recordHistory: (sceneId, input) =>
      write('history', `/api/v1/history/${encodeURIComponent(sceneId)}`, { body: input }),
  };
}
