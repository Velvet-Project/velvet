/**
 * The owner's favorites, ratings, resume points and history, written through Core as a player
 * credential's owner. Core checks scope and forwards each call to the user-data plugin; nothing
 * is kept here. Every write names its category's clear generation, read once per client (one
 * client serves one request).
 */
const USER_DATA = '/api/v1/user-data';

// Core's ViewingHistoryInput limits; anything larger is a 400, so details are clamped.
const HISTORY_ID = /^[A-Za-z0-9][A-Za-z0-9-]{0,63}$/;
const HISTORY_LIMITS = { title: 300, thumbnailUrl: 1024, name: 120, performers: 20, tags: 30 };

const historyRef = (entity) => {
  const id = String(entity?.id || '');
  const name = String(entity?.name || '').slice(0, HISTORY_LIMITS.name);
  return HISTORY_ID.test(id) && name ? { id, name } : null;
};
const historyRefs = (entities, max) =>
  (entities || []).map(historyRef).filter(Boolean).slice(0, max);

/** A scene's title, artwork, studio, cast and tags for its history entry; only valid fields. */
export function historySceneDetails(summary) {
  if (!summary) return {};
  const details = {};
  const title = String(summary.title || '').slice(0, HISTORY_LIMITS.title);
  if (title) details.title = title;
  const artwork = summary.artworkState === 'ready' ? String(summary.artworkUrl || '') : '';
  if (artwork && artwork.length <= HISTORY_LIMITS.thumbnailUrl) details.thumbnailUrl = artwork;
  const studio = historyRefs(summary.studios, 1)[0];
  if (studio) details.studio = studio;
  const performers = historyRefs(summary.performers, HISTORY_LIMITS.performers);
  if (performers.length) details.performers = performers;
  const tags = historyRefs(summary.tags, HISTORY_LIMITS.tags);
  if (tags.length) details.tags = tags;
  return details;
}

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
      logger.warn?.('Headset owner request failed:', error?.message);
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

  const libraryPath = `/api/v1/libraries/${encodeURIComponent(libraryId)}`;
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
    // Hides a scene from Continue Watching; its resume point stays.
    hideContinue: (sceneId) =>
      write('resume', `${libraryPath}/continue/${encodeURIComponent(sceneId)}`, {
        method: 'DELETE',
      }),
    // Follows or unfollows a performer, studio or tag; the PUT names it ({ name, imageUrl? }).
    setEntityFavorite: (kind, entityId, on, { name, imageUrl } = {}) =>
      write(
        `entity_favorites.${kind}`,
        `/api/v1/favorites/${encodeURIComponent(kind)}/${encodeURIComponent(entityId)}`,
        {
          method: on ? 'PUT' : 'DELETE',
          ...(on ? { body: { name, ...(imageUrl ? { imageUrl } : {}) } } : {}),
          retryAfterClear: true,
        }
      ),
    // Clears the owner's history for the account (unchecked when unknown); sends no generation.
    // 'saved' or 'failed'.
    clearHistory: async (expectedAccount) => {
      const query = expectedAccount
        ? `?expectedAccount=${encodeURIComponent(expectedAccount)}`
        : '';
      const answer = await request(coreHeaders, `/api/v1/history${query}`, { method: 'DELETE' });
      return answer && answer.status >= 200 && answer.status < 300 ? 'saved' : 'failed';
    },
  };
}
