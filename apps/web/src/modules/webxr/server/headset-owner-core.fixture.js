// A stand-in for Core's owner user-data routes, answering as playback.ownerRequest and ownerJson do.
import { vi } from 'vitest';

const HISTORY_PATH = /^\/api\/v1\/history\/([^/]+)$/;
const RATING_PATH = /^\/api\/v1\/libraries\/([^/]+)\/scenes\/([^/]+)\/rating$/;
const RATED_AT = '2026-12-02T12:00:00Z';

export function createFakeOwnerCore({
  libraryId = 'lib',
  favorites = [],
  mode = 'account',
  pageSize = 200,
  ratings = {},
  ratingsServed = true,
} = {}) {
  const state = {
    favorites: new Set(favorites),
    resume: new Map(),
    history: [],
    ratings: new Map(Object.entries(ratings)),
    // A user-data plugin older than home-rails.v10 has no ratings and no ratings generation.
    ratingsServed,
    generations: {
      resume: 0,
      scene_favorites: 0,
      history: 0,
      ...(ratingsServed ? { ratings: 0 } : {}),
    },
    mode,
    // A status every write answers with instead of storing (503 is user_data_unavailable).
    refuseWrites: 0,
  };
  const answer = (status, json = null) => ({ status, headers: new Headers(), json });
  const refusal = (status, code, details) =>
    answer(status, {
      error: { code, message: code, requestId: 'fake', ...(details ? { details } : {}) },
    });
  const libraryPath = `/api/v1/libraries/${libraryId}`;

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
    if (url.pathname === '/api/v1/user-data') {
      return answer(200, { clearGenerations: { ...state.generations } });
    }
    if (url.pathname === '/api/v1/user-settings/preferences') {
      return answer(200, { value: { recommendationMode: state.mode } });
    }
    if (url.pathname === '/api/v1/history') {
      return answer(200, { items: state.history.map((entry) => ({ ...entry })) });
    }
    if (url.pathname === `${libraryPath}/favorites`) {
      const ids = [...state.favorites];
      const start = Number(url.searchParams.get('cursor') || 0);
      const end = start + pageSize;
      return answer(200, {
        items: ids.slice(start, end).map((id) => ({ scene: { id } })),
        nextCursor: end < ids.length ? String(end) : null,
      });
    }
    if (url.pathname === `${libraryPath}/continue`)
      return answer(200, { items: [], nextCursor: null });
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
      return write('scene_favorites', url, () =>
        method === 'PUT' ? state.favorites.add(scene[0]) : state.favorites.delete(scene[0])
      );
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
    const history = url.pathname.match(HISTORY_PATH);
    if (history && method === 'PUT') {
      return write('history', url, () => state.history.push({ sceneId: history[1], ...body }));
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
