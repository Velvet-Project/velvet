// A stand-in for Core's owner user-data routes, answering as playback.ownerRequest and ownerJson do.
import { vi } from 'vitest';

const HISTORY_PATH = /^\/api\/v1\/history\/([^/]+)$/;
const CONTINUE_PATH = /^\/api\/v1\/libraries\/([^/]+)\/continue\/([^/]+)$/;
const ENTITY_FAVORITE_PATH = /^\/api\/v1\/favorites\/(performers|studios|tags)\/([^/]+)$/;
const RATING_PATH = /^\/api\/v1\/libraries\/([^/]+)\/scenes\/([^/]+)\/rating$/;
const RATED_AT = '2026-12-02T12:00:00Z';
const ENTITY_FAVORITES_PATH = /^\/api\/v1\/favorites\/(performers|studios|tags)$/;
const RESUME_PATH = /^\/api\/v1\/libraries\/([^/]+)\/scenes\/([^/]+)\/resume$/;
const HANDOFF_PATH = /^\/api\/v1\/scenes\/([^/]+)\/external-playback$/;
const HANDOFF_GRANT_PATH = /^\/api\/v1\/external-playback\/([^/]+)$/;
// Core's limit on a viewer's active external playback grants.
const HANDOFF_LIMIT = 4;

export function createFakeOwnerCore({
  libraryId = 'lib',
  favorites = [],
  mode = 'account',
  pageSize = 200,
  ratings = {},
  ratingsServed = true,
} = {}) {
  const state = {
    // Scene favorites in Core's order, newest first; a PUT adds to the front.
    favorites: new Set(favorites),
    resume: new Map(),
    history: [],
    hidden: new Set(),
    entityFavorites: { performers: new Map(), studios: new Map(), tags: new Map() },
    ratings: new Map(Object.entries(ratings)),
    // A user-data plugin older than home-rails.v10 has no ratings and no ratings generation.
    ratingsServed,
    generations: {
      resume: 0,
      scene_favorites: 0,
      history: 0,
      'entity_favorites.performers': 0,
      'entity_favorites.studios': 0,
      'entity_favorites.tags': 0,
      ...(ratingsServed ? { ratings: 0 } : {}),
    },
    mode,
    // The stored visual settings document's value; null answers 404 settings_not_found.
    visual: null,
    feedback: [],
    // A status every write answers with instead of storing (503 is user_data_unavailable).
    refuseWrites: 0,
    // A path whose reads answer 503.
    unreadable: '',
    // External players (Core's playback targets) and the active handoffs, by grant id.
    playbackTargets: [{ id: 'deovr', name: 'DeoVR' }],
    handoffs: new Map(),
  };
  const answer = (status, json = null) => ({ status, headers: new Headers(), json });
  const refusal = (status, code, details) =>
    answer(status, {
      error: { code, message: code, requestId: 'fake', ...(details ? { details } : {}) },
    });
  const libraryPath = `/api/v1/libraries/${libraryId}`;

  // One cursor page of `rows` (the asked limit, at most pageSize); the cursor is the next index.
  const paged = (url, rows) => {
    const start = Number(url.searchParams.get('cursor') || 0);
    const end = start + Math.min(Number(url.searchParams.get('limit') || pageSize), pageSize);
    return answer(200, {
      items: rows.slice(start, end),
      nextCursor: end < rows.length ? String(end) : null,
    });
  };

  // A write applies only with its category's current clear generation, as the plugin's does.
  const write = (category, url, apply) => {
    if (state.refuseWrites) return refusal(state.refuseWrites, 'user_data_unavailable');
    const generation = url.searchParams.get('clearGeneration');
    if (generation === null) return refusal(428, 'clear_generation_required');
    if (Number(generation) !== state.generations[category]) {
      return refusal(409, 'user_data_erased', {
        category,
        clearGenerations: { ...state.generations },
      });
    }
    apply();
    return answer(204);
  };

  const read = (url) => {
    if (url.pathname === state.unreadable) return refusal(503, 'user_data_unavailable');
    if (url.pathname === '/api/v1/user-data') {
      return answer(200, { clearGenerations: { ...state.generations } });
    }
    if (url.pathname === '/api/v1/user-settings/preferences') {
      // Null: never stored.
      return state.mode === null
        ? refusal(404, 'settings_not_found')
        : answer(200, { value: { recommendationMode: state.mode } });
    }
    if (url.pathname === '/api/v1/history') {
      return answer(200, { items: state.history.map((entry) => ({ ...entry })) });
    }
    if (url.pathname === '/api/v1/user-settings/visual') {
      return state.visual
        ? answer(200, { value: { ...state.visual }, updatedAt: RATED_AT })
        : refusal(404, 'settings_not_found');
    }
    if (url.pathname === '/api/v1/account/recommendation-feedback') {
      return answer(200, { items: state.feedback.map((entry) => ({ ...entry })) });
    }
    const entityFavorites = url.pathname.match(ENTITY_FAVORITES_PATH);
    if (entityFavorites) {
      return answer(200, {
        items: [...state.entityFavorites[entityFavorites[1]]].map(([id, value]) => ({
          id,
          name: value.name,
          createdAt: RATED_AT,
        })),
      });
    }
    if (url.pathname === `${libraryPath}/favorites`) {
      const rows = [...state.favorites].map((id) => ({ createdAt: RATED_AT, scene: { id } }));
      return paged(url, rows);
    }
    // Continue: the resume points not hidden, the latest written first.
    if (url.pathname === `${libraryPath}/continue`) {
      const rows = [...state.resume]
        .filter(([id]) => !state.hidden.has(id))
        .reverse()
        .map(([id, point]) => ({
          positionMs: point.positionMs,
          durationMs: point.durationMs,
          updatedAt: RATED_AT,
          scene: { id },
        }));
      return paged(url, rows);
    }
    if (url.pathname === '/api/v1/playlists') return answer(200, { items: [] });
    if (url.pathname === `${libraryPath}/ratings`) {
      if (!state.ratingsServed) return refusal(503, 'user_data_upgrade_required');
      const rows = [...state.ratings].map(([sceneId, rating]) => ({
        sceneId,
        rating,
        updatedAt: RATED_AT,
      }));
      const start = Number(url.searchParams.get('cursor') || 0);
      const end = start + pageSize;
      return answer(200, {
        items: rows.slice(start, end),
        nextCursor: end < rows.length ? String(end) : null,
      });
    }
    const resumed = url.pathname.match(RESUME_PATH);
    if (resumed && resumed[1] === libraryId) {
      const point = state.resume.get(resumed[2]);
      return point
        ? answer(200, { ...point, updatedAt: RATED_AT })
        : refusal(404, 'resume_not_found');
    }
    if (url.pathname === '/api/v1/playback-targets') {
      return answer(200, { items: state.playbackTargets.map((target) => ({ ...target })) });
    }
    if (url.pathname === '/api/v1/external-playback') {
      return answer(200, { items: [...state.handoffs.values()].map((entry) => ({ ...entry })) });
    }
    const rated = url.pathname.match(RATING_PATH);
    if (rated && rated[1] === libraryId) {
      if (!state.ratingsServed) return refusal(503, 'user_data_upgrade_required');
      const rating = state.ratings.get(rated[2]) ?? null;
      return answer(200, { rating, updatedAt: rating === null ? null : RATED_AT });
    }
    return refusal(404, 'not_found');
  };

  const request = vi.fn(async (headers, path, { method = 'GET', body } = {}) => {
    if (!headers) return null;
    const url = new URL(path, 'http://core.invalid');
    if (method === 'GET') return read(url);
    const scene = url.pathname.startsWith(`${libraryPath}/scenes/`)
      ? url.pathname.slice(`${libraryPath}/scenes/`.length).split('/')
      : [];
    if (scene[1] === 'favorite' && (method === 'PUT' || method === 'DELETE')) {
      return write('scene_favorites', url, () => {
        state.favorites.delete(scene[0]);
        if (method === 'PUT') state.favorites = new Set([scene[0], ...state.favorites]);
      });
    }
    if (scene[1] === 'rating' && (method === 'PUT' || method === 'DELETE')) {
      if (!state.ratingsServed) return refusal(503, 'user_data_upgrade_required');
      return write('ratings', url, () =>
        method === 'PUT' ? state.ratings.set(scene[0], body.rating) : state.ratings.delete(scene[0])
      );
    }
    if (scene[1] === 'resume' && method === 'PUT') {
      if (!(body?.positionMs >= 0 && body.positionMs <= body.durationMs)) {
        return refusal(400, 'invalid_request');
      }
      return write('resume', url, () => state.resume.set(scene[0], { ...body }));
    }
    const hidden = url.pathname.match(CONTINUE_PATH);
    if (hidden && hidden[1] === libraryId && method === 'DELETE') {
      // A hidden scene keeps its resume point.
      return write('resume', url, () => state.hidden.add(hidden[2]));
    }
    const entity = url.pathname.match(ENTITY_FAVORITE_PATH);
    if (entity && (method === 'PUT' || method === 'DELETE')) {
      const [, kind, id] = entity;
      // Core requires a name on the PUT (EntityFavoriteInput).
      if (method === 'PUT' && !(typeof body?.name === 'string' && body.name)) {
        return refusal(400, 'invalid_request');
      }
      return write(`entity_favorites.${kind}`, url, () =>
        method === 'PUT'
          ? state.entityFavorites[kind].set(id, { ...body })
          : state.entityFavorites[kind].delete(id)
      );
    }
    if (url.pathname === '/api/v1/history' && method === 'DELETE') {
      if (state.refuseWrites) return refusal(state.refuseWrites, 'user_data_unavailable');
      if (url.searchParams.has('clearGeneration')) return refusal(400, 'invalid_request');
      state.history = [];
      state.generations.history += 1;
      return answer(204);
    }
    const history = url.pathname.match(HISTORY_PATH);
    if (history && method === 'PUT') {
      return write('history', url, () => state.history.push({ sceneId: history[1], ...body }));
    }
    const handoff = url.pathname.match(HANDOFF_PATH);
    if (handoff && method === 'POST') {
      if (!state.playbackTargets.some((target) => target.id === body?.targetId)) {
        return refusal(404, 'external_player_not_found');
      }
      if (state.handoffs.size >= HANDOFF_LIMIT) return refusal(429, 'external_playback_limit');
      const number = state.handoffs.size + 1;
      const id = String(number).padStart(32, 'a');
      const entry = {
        id,
        targetId: body.targetId,
        sceneId: handoff[1],
        expiresAt: '2026-12-04T18:00:00Z',
      };
      state.handoffs.set(id, entry);
      return answer(201, {
        id,
        launchUrl: `deovr://core.invalid/api/v1/playback-grants/launch-secret-${number}/video.json`,
        expiresAt: entry.expiresAt,
      });
    }
    const revoked = url.pathname.match(HANDOFF_GRANT_PATH);
    if (revoked && method === 'DELETE') {
      return state.handoffs.delete(revoked[1]) ? answer(204) : refusal(404, 'playback_not_found');
    }
    return refusal(404, 'not_found');
  });

  const json = vi.fn(async (headers, path) => {
    const reply = await request(headers, path);
    if (!reply) return null;
    if (reply.status < 200 || reply.status >= 300) {
      const failure = new Error(`Velvet owner request failed (${reply.status})`);
      failure.status = reply.status;
      throw failure;
    }
    return reply.json;
  });

  return {
    state,
    request,
    json,
    // A clear made elsewhere (Web): the category's generation moves on.
    clear: (category) => {
      state.generations[category] += 1;
    },
    // Every call that was not a read, as [headers, path, options].
    writes: () =>
      request.mock.calls.filter(([, , options]) => options?.method && options.method !== 'GET'),
  };
}
