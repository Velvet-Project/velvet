import { getFavoriteSceneIds, getFavoriteScenes } from '../personalization-data.js';
import {
  PROTOCOL_ENTITY_PAGE_SIZE,
  mapProtocolSort,
  normalizeProtocolItemsQuery,
  scoreProtocolScene,
} from '../../modules/webxr/server/protocol-browse-query.js';
import { createListPositions } from './scene-list-memory.js';

// Core answers 426 to any other version.
const API_VERSION = 'v1';
// The acting-account contract: on a catalog read made for a player, the gateway names
// the player's owner in one Velvet-Acting-Account value, the owner's principal digest exactly as
// Core reports it in `accountId` from /api/v1/account/device-credentials/current (64 lowercase hex
// characters), unchanged. Core honors it only from the gateway's service credentials (the
// protocol service token and the bootstrap device token) and ignores it from anyone else. The
// nominal-frame-rate probe uses the same header and value; never send a hash of the 32-hex
// Jellyfin-shaped `userId`.
export const ACTING_ACCOUNT_HEADER = 'Velvet-Acting-Account';
const PRINCIPAL_DIGEST = /^[0-9a-f]{64}$/;

/** The acting-account header for a player owner's Core `accountId`, or none. */
export const actingAccountHeaders = (accountId) =>
  PRINCIPAL_DIGEST.test(String(accountId ?? '')) ? { [ACTING_ACCOUNT_HEADER]: accountId } : {};
const MAX_PAGE_SIZE = 200;
// The most rows one entity-directory page returns.
const DIRECTORY_PAGE_MAX = 500;
// Pages beyond those a window needs that a walk may read, for pages emptied by deletions.
const DIRECTORY_EMPTY_PAGE_ALLOWANCE = 20;
const MAX_DETAIL_CONCURRENCY = 8;
// The content categories Core filters by; 'all' is sent as no category.
const CONTENT_CATEGORIES = new Set(['straight', 'gay', 'trans']);
const DIRECTORY_SORTS = new Set(['name', 'sceneCount', 'created_at', 'birth_date', 'random']);
const UUID_PATTERN = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;

const emptyFavorites = { scenes: [], performers: [], studios: [], tags: [] };

const boundedInteger = (value, fallback, maximum) =>
  Math.min(Math.max(Number.parseInt(String(value), 10) || fallback, 1), maximum);

const availableRenditions = (presentation) =>
  (presentation?.renditions || []).filter((rendition) =>
    (rendition.availability || []).some((location) => location.available)
  );

const selectPresentation = (scene) => {
  const presentations = (scene?.editions || []).flatMap((edition) =>
    (edition.presentations || []).map((presentation) => ({
      ...presentation,
      editionId: edition.id,
    }))
  );
  return (
    presentations.find(
      (presentation) =>
        presentation.projection !== 'rectilinear' && availableRenditions(presentation).length > 0
    ) ||
    presentations.find((presentation) => availableRenditions(presentation).length > 0) ||
    presentations[0] ||
    null
  );
};

const selectRendition = (presentation) =>
  (availableRenditions(presentation).length > 0
    ? availableRenditions(presentation)
    : presentation?.renditions || []
  )
    .slice()
    .sort(
      (left, right) =>
        Number(right.height || 0) - Number(left.height || 0) ||
        Number(right.bitrate || 0) - Number(left.bitrate || 0)
    )[0] || null;

const toProtocolEntity = (entity, sceneCount = 0) => ({
  id: entity.id,
  name: entity.name,
  image_path: null,
  sceneCount: sceneCount,
});

const toProtocolSceneSummary = (scene) => ({
  id: scene.id,
  title: scene.title,
  details: scene.description || '',
  date: scene.releaseDate || null,
  created_at: scene.createdAt,
  updated_at: scene.updatedAt,
  paths: {
    screenshot: scene.artworkState === 'ready' ? scene.artworkUrl : null,
    preview: null,
    stream: null,
    sprite: null,
    vtt: null,
  },
  files: [],
  studio: null,
  performers: [],
  tags: [],
  captions: [],
  scene_markers: [],
});

// Core names a seek asset's content `url` (RenditionSeekAsset); older test doubles used `contentUrl`.
const seekAssetUrl = (asset) => asset?.url || asset?.contentUrl || null;

const readySeekAsset = (rendition, type) =>
  (rendition?.seekAssets || []).find((asset) => asset.type === type && asset.status === 'ready');

const toProtocolScene = (scene, relationships, markers = []) => {
  const presentation = selectPresentation(scene);
  const rendition = selectRendition(presentation);
  const studios = relationships.studio || [];
  return {
    ...toProtocolSceneSummary(scene),
    presentation: presentation
      ? {
          id: presentation.id,
          editionId: presentation.editionId,
          kind: presentation.kind,
          projection: presentation.projection,
          horizontalFov: presentation.horizontalFov,
          verticalFov: presentation.verticalFov,
          stereoLayout: presentation.stereoLayout,
          eyeOrder: presentation.eyeOrder,
          lensProfile: presentation.lensProfile,
          flatViewMode: presentation.flatViewMode,
          projectionEvidence: presentation.projectionEvidence,
        }
      : null,
    files: rendition
      ? (presentation.renditions || []).map((item) => ({
          selected: item.id === rendition.id,
          presentation_id: presentation.id,
          edition_id: presentation.editionId,
          path: null,
          duration: Math.max(0, Number(item.durationMs || 0)) / 1000,
          size: Number(item.blob?.size || 0),
          width: Number(item.width || 0),
          height: Number(item.height || 0),
          video_codec: item.videoCodec || '',
          audio_codec: item.audioCodec || '',
          subtitle_codec: item.subtitleCodec || '',
          bit_rate: Number(item.bitrate || 0),
          frame_rate: null,
          container: item.container || '',
          rendition_id: item.id,
        }))
      : [],
    paths: {
      screenshot: scene.artworkState === 'ready' ? scene.artworkUrl : null,
      preview: seekAssetUrl(readySeekAsset(rendition, 'preview')),
      sprite: seekAssetUrl(readySeekAsset(rendition, 'sprite')),
      vtt: seekAssetUrl(readySeekAsset(rendition, 'vtt')),
      stream: null,
      funscript: null,
    },
    timed_actions: (rendition?.timedActions || []).filter(
      (track) => track.enabled && track.status === 'playable'
    ),
    interactive: (rendition?.timedActions || []).some(
      (track) => track.enabled && track.status === 'playable'
    ),
    studio: studios[0] ? toProtocolEntity(studios[0]) : null,
    performers: (relationships.performer || []).map((entity) => toProtocolEntity(entity)),
    tags: (relationships.tag || []).map((entity) => toProtocolEntity(entity)),
    captions: rendition?.subtitleCodec ? [{ language_code: '', caption_type: 'External' }] : [],
    scene_markers: markers.map((marker) => ({
      id: marker.id,
      title: marker.title,
      seconds: Number(marker.startMs || 0) / 1000,
      end_seconds: Number(marker.endMs || 0) / 1000,
    })),
  };
};

async function mapConcurrent(values, concurrency, mapper) {
  const result = new Array(values.length);
  let cursor = 0;
  const workers = Array.from({ length: Math.min(concurrency, values.length) }, async () => {
    while (cursor < values.length) {
      const index = cursor;
      cursor += 1;
      result[index] = await mapper(values[index], index);
    }
  });
  await Promise.all(workers);
  return result;
}

export function createVelvetProtocolCatalog({
  baseUrl,
  token,
  libraryId: configuredLibraryId,
  fetchImpl = globalThis.fetch,
  userDataStore,
  playbackStore,
} = {}) {
  const normalizedBaseUrl = String(baseUrl || '').replace(/\/$/, '');
  if (!normalizedBaseUrl) throw new Error('Velvet protocol catalog requires a server URL');
  if (typeof token !== 'function' && !String(token || '').trim()) {
    throw new Error('Velvet protocol catalog requires an internal catalog credential');
  }
  if (typeof fetchImpl !== 'function') throw new Error('Velvet protocol catalog requires fetch');
  // `token` is a string or a function answering the current one (a renewed browser session).
  const bearer = () => (typeof token === 'function' ? token() : token);

  const request = async (path, { method = 'GET', headers = {} } = {}) => {
    const response = await fetchImpl(new URL(path, `${normalizedBaseUrl}/`), {
      method,
      headers: {
        ...headers,
        Accept: 'application/json',
        Authorization: `Bearer ${bearer()}`,
        'Velvet-API-Version': API_VERSION,
      },
    });
    if (!response.ok) {
      const error = new Error(`Velvet catalog request failed (${response.status})`);
      error.status = response.status;
      throw error;
    }
    return response.json();
  };

  const fetchResource = async (path, { method = 'GET', headers = {}, signal } = {}) => {
    if (!String(path || '').startsWith('/api/v1/')) {
      throw new Error('Velvet resource path is not authorized');
    }
    return fetchImpl(new URL(path, `${normalizedBaseUrl}/`), {
      method,
      ...(signal ? { signal } : {}),
      headers: {
        Accept: '*/*',
        Authorization: `Bearer ${bearer()}`,
        'Velvet-API-Version': API_VERSION,
        ...headers,
      },
    });
  };

  let resolvedLibraryId = String(configuredLibraryId || '').trim();
  const getLibraryId = async () => {
    if (resolvedLibraryId) return resolvedLibraryId;
    const page = await request('/api/v1/libraries?limit=1');
    const first = page.items?.[0];
    if (!first?.id) throw new Error('Velvet protocol catalog has no configured media library');
    resolvedLibraryId = first.id;
    return resolvedLibraryId;
  };

  const getStoredFavorites = async (userId) => {
    if (!userId || !userDataStore?.getUserData) return emptyFavorites;
    try {
      return (await userDataStore.getUserData(userId, 'favorites')) || emptyFavorites;
    } catch {
      return emptyFavorites;
    }
  };
  const getUserFavoriteIds = async (userId) =>
    getFavoriteSceneIds(await getStoredFavorites(userId));
  const getUserFavoriteRecords = async (userId) =>
    getFavoriteScenes(await getStoredFavorites(userId));

  const getRelationships = async (sceneId) => {
    const values = await Promise.all(
      ['performer', 'studio', 'tag'].map(async (kind) => {
        try {
          const response = await request(
            `/api/v1/scenes/${encodeURIComponent(sceneId)}/relationships/${kind}`
          );
          return [kind, response.items || []];
        } catch (error) {
          if (error.status === 404) return [kind, []];
          throw error;
        }
      })
    );
    return Object.fromEntries(values);
  };

  const getMarkers = async (sceneId) => {
    try {
      const response = await request(
        `/api/v1/scenes/${encodeURIComponent(sceneId)}/markers?limit=200`
      );
      return response.items || [];
    } catch {
      return [];
    }
  };

  const resolveSceneId = async (sceneId) => {
    const requestedId = String(sceneId || '').trim();
    if (UUID_PATTERN.test(requestedId)) return requestedId;
    const parameters = new URLSearchParams({ namespace: 'stash', externalId: requestedId });
    const resolution = await request(`/api/v1/scenes/resolve?${parameters}`);
    if (!resolution.sceneId) throw new Error('Velvet scene alias did not resolve');
    return resolution.sceneId;
  };

  // `actingAccount` is the owner (principal digest) of the player the detail is read for. Core
  // counts the scene's lookup on open against that owner, not this shared catalog credential.
  const getSceneById = async (sceneId, { actingAccount } = {}) => {
    const canonicalSceneId = await resolveSceneId(sceneId);
    const scene = await request(`/api/v1/scenes/${encodeURIComponent(canonicalSceneId)}`, {
      headers: actingAccountHeaders(actingAccount),
    });
    const [relationships, markers] = await Promise.all([
      getRelationships(scene.id),
      getMarkers(scene.id),
    ]);
    return toProtocolScene(scene, relationships, markers);
  };

  const getScenesByIds = async (sceneIds) =>
    (
      await mapConcurrent(
        [...new Set((sceneIds || []).map(String).filter(Boolean))].slice(0, MAX_PAGE_SIZE),
        MAX_DETAIL_CONCURRENCY,
        async (sceneId) => {
          try {
            return await getSceneById(sceneId);
          } catch (error) {
            if (error.status === 404) return null;
            throw error;
          }
        }
      )
    ).filter(Boolean);

  const listSceneSummaries = async ({
    query = '',
    startIndex = 0,
    limit = 50,
    video,
    entityKind,
    entityId,
  } = {}) => {
    const libraryId = await getLibraryId();
    const safeLimit = boundedInteger(limit, 50, MAX_PAGE_SIZE);
    const safeStart = Math.max(Number.parseInt(String(startIndex), 10) || 0, 0);
    let cursor = null;
    let skipped = 0;
    let total = 0;
    const collected = [];

    while (collected.length < safeLimit) {
      const parameters = new URLSearchParams({ limit: String(MAX_PAGE_SIZE) });
      if (video === 'vr' || video === 'flat') parameters.set('video', video);
      if (entityId && ['studio', 'performer', 'tag'].includes(entityKind))
        parameters.set(`${entityKind}Id`, entityId);
      if (query) parameters.set('q', String(query).slice(0, 500));
      if (cursor) parameters.set('cursor', cursor);
      const page = await request(
        `/api/v1/libraries/${encodeURIComponent(libraryId)}/scenes?${parameters}`
      );
      total = Number(page.total || 0);
      const items = page.items || [];
      if (skipped + items.length <= safeStart) {
        skipped += items.length;
      } else {
        const offset = Math.max(0, safeStart - skipped);
        collected.push(...items.slice(offset, offset + safeLimit - collected.length));
        skipped += items.length;
      }
      cursor = page.nextCursor;
      if (!cursor || items.length === 0) break;
    }
    return { scenes: collected.map(toProtocolSceneSummary), total, startIndex: safeStart };
  };

  // One protocol page of performers, studios or tags, by name, with scene counts. Jellyfin
  // clients page by offset and Core by cursor: summary pages of up to 500 rows are walked to the
  // offset, so a headset never downloads the whole directory.
  const listEntities = async (kind, { startIndex = 0, limit = 50, video } = {}, restarts = 0) => {
    const libraryId = await getLibraryId();
    const safeLimit = boundedInteger(limit, PROTOCOL_ENTITY_PAGE_SIZE, MAX_PAGE_SIZE);
    const safeStart = Math.max(Number.parseInt(String(startIndex), 10) || 0, 0);
    let cursor = null;
    let skipped = 0;
    let total = 0;
    const collected = [];
    // A page can be empty and still have more after it (its entities were deleted since the
    // order was read), so only a missing cursor ends the walk; a cursor seen before, or a walk far
    // longer than the window needs, ends it too instead of spinning.
    const seen = new Set();
    const pageCap =
      Math.ceil((safeStart + safeLimit) / DIRECTORY_PAGE_MAX) + DIRECTORY_EMPTY_PAGE_ALLOWANCE;
    for (let pages = 0; collected.length < safeLimit && pages < pageCap; pages += 1) {
      const wanted = Math.max(0, safeStart - skipped) + safeLimit - collected.length;
      const parameters = new URLSearchParams({
        kind,
        limit: String(Math.min(DIRECTORY_PAGE_MAX, Math.max(1, wanted))),
      });
      if (video === 'vr' || video === 'flat') parameters.set('video', video);
      if (cursor) parameters.set('cursor', cursor);
      let page;
      try {
        page = await request(
          `/api/v1/libraries/${encodeURIComponent(libraryId)}/entity-directory/summary?${parameters}`
        );
      } catch (error) {
        // 409 directory_cursor_expired: the order this walk follows is gone; walk again from the
        // first page, twice at most.
        if (cursor && error.status === 409 && restarts < 2) {
          return listEntities(kind, { startIndex, limit, video }, restarts + 1);
        }
        throw error;
      }
      total = Number(page.total || 0);
      const items = page.items || [];
      if (skipped + items.length <= safeStart) skipped += items.length;
      else {
        const offset = Math.max(0, safeStart - skipped);
        collected.push(...items.slice(offset, offset + safeLimit - collected.length));
        skipped += items.length;
      }
      cursor = page.nextCursor;
      if (!cursor || seen.has(cursor)) break;
      seen.add(cursor);
    }
    return {
      items: collected.map((entity) => toProtocolEntity(entity, entity.sceneCount)),
      total,
      startIndex: safeStart,
    };
  };

  const getEntityGraph = async (entityId) => {
    const libraryId = await getLibraryId();
    return request(
      `/api/v1/libraries/${encodeURIComponent(libraryId)}/entities/${encodeURIComponent(entityId)}`
    );
  };

  // Players that ask for the same page at once share its one request.
  const listRequests = new Map();
  const shareScenePage = (filters) => {
    const key = JSON.stringify(filters);
    if (!listRequests.has(key)) {
      listRequests.set(
        key,
        listScenePage(filters).finally(() => listRequests.delete(key))
      );
    }
    return listRequests.get(key);
  };

  // Core's entity answer names its oldest 200 scenes. This reads `count` more, `skip` after those, in
  // the same order from the scene list. `named` are left out rather than counted off: a tag's answer
  // also names scenes tagged only through a marker, which the list does not have.
  const positions = createListPositions();
  const listScenesAfterNamed = async ({ kind, entityId, named, sceneCount, skip, count }) => {
    const filters = { sort: 'created_at', direction: 'asc', [`${kind}Id`]: entityId };
    const list = JSON.stringify(filters);
    // `passed` scenes that are not named come before `cursor`. `apart` named ones are not in the
    // list; `beyond` is how many scenes the entity has in all that the list does not.
    let [passed, place] = positions.nearest(list, skip) || [0, null];
    let cursor = place?.cursor || '';
    let apart = place?.apart;
    const startOver = () => {
      positions.forget(list);
      [passed, place, cursor, apart] = [0, null, '', undefined];
    };
    const scenes = [];
    let listed = 0;
    while (scenes.length < count) {
      const wanted = Math.max(0, skip - passed) + count - scenes.length;
      let page;
      try {
        page = await shareScenePage({
          ...filters,
          // From the start, the named ones come first.
          limit: Math.min(MAX_PAGE_SIZE, wanted + (cursor ? 0 : named.size)),
          cursor,
        });
      } catch (error) {
        // Core no longer takes a remembered cursor.
        if (error.status !== 400 || !place) throw error;
        startOver();
        continue;
      }
      listed = page.total;
      const beyond = sceneCount - listed;
      if (place && place.beyond !== beyond) {
        // Scenes came or went that only one of the two knows, so the counts no longer fit.
        startOver();
        continue;
      }
      place = null;
      const others = page.items.filter((scene) => !named.has(scene.id));
      apart ??= named.size - (page.items.length - others.length);
      scenes.push(...others.slice(Math.max(0, skip - passed)).slice(0, count - scenes.length));
      passed += others.length;
      // An empty page or the same cursor again would loop.
      if (!page.nextCursor || page.nextCursor === cursor || !page.items.length) break;
      cursor = page.nextCursor;
      positions.set(list, passed, { cursor, apart, beyond });
    }
    return { scenes, total: listed + apart };
  };

  const getEntityScenePage = async ({
    entityId,
    entityKind,
    userId,
    startIndex = 0,
    limit = 50,
    video,
  }) => {
    const graph =
      entityKind && (video === 'vr' || video === 'flat') ? null : await getEntityGraph(entityId);
    const safeStart = Math.max(Number.parseInt(String(startIndex), 10) || 0, 0);
    const safeLimit = boundedInteger(limit, 50, MAX_PAGE_SIZE);
    const page =
      video === 'vr' || video === 'flat'
        ? await listSceneSummaries({
            startIndex: safeStart,
            limit: safeLimit,
            video,
            entityId,
            entityKind: entityKind || graph.entity.kind,
          })
        : null;
    let related = page?.scenes;
    let total = page?.total;
    if (!page) {
      const named = graph.scenes || [];
      related = named.slice(safeStart, safeStart + safeLimit);
      total = Number(graph.sceneCount || related.length);
      const kind = entityKind || graph.entity?.kind;
      if (
        related.length < safeLimit &&
        safeStart < total &&
        total > named.length &&
        ['performer', 'studio', 'tag'].includes(kind)
      ) {
        const more = await listScenesAfterNamed({
          kind,
          // The entity's own ID: the asked one may have been merged into it, which the list ignores.
          entityId: graph.entity?.id || entityId,
          named: new Set(named.map((scene) => scene.id)),
          sceneCount: total,
          skip: Math.max(0, safeStart - named.length),
          count: safeLimit - related.length,
        });
        related = [...related, ...more.scenes];
        total = more.total;
      }
    }
    const scenes = await getScenesByIds(related.map((scene) => scene.id));
    const progressMap = playbackStore?.getAllPlaybackProgress?.(userId) || new Map();
    const favoriteIds = await getUserFavoriteIds(userId);
    return {
      scenes: scenes.map((scene) => ({
        scene,
        playbackProgress: progressMap.get(scene.id),
        isFavorite: favoriteIds.has(scene.id),
      })),
      total,
      startIndex: safeStart,
    };
  };

  const getSceneLibraryPage = async ({
    userId,
    startIndex = 0,
    limit = 50,
    query = '',
    video,
  } = {}) => {
    const page = await listSceneSummaries({ query, startIndex, limit, video });
    const progressMap = playbackStore?.getAllPlaybackProgress?.(userId) || new Map();
    const favoriteIds = await getUserFavoriteIds(userId);
    return {
      scenes: page.scenes.map((scene) => ({
        scene,
        playbackProgress: progressMap.get(scene.id),
        isFavorite: favoriteIds.has(scene.id),
      })),
      total: page.total,
      startIndex: page.startIndex,
    };
  };

  const getProtocolLibraryItems = async ({ query = {}, userId } = {}) => {
    const input = { ...normalizeProtocolItemsQuery(query), video: query.video };
    if (input.parentId === 'studios-library') {
      const result = await listEntities('studio', input);
      return {
        kind: 'studios',
        studios: result.items,
        total: result.total,
        startIndex: result.startIndex,
      };
    }
    if (input.parentId === 'tags-library') {
      const result = await listEntities('tag', input);
      return {
        kind: 'tags',
        tags: result.items,
        total: result.total,
        startIndex: result.startIndex,
      };
    }
    if (input.hasFavoriteFilter) {
      const favorites = await getUserFavoriteRecords(userId);
      return {
        kind: 'favorites',
        favorites: favorites.slice(input.startIndex, input.startIndex + input.limit),
        total: favorites.length,
        startIndex: input.startIndex,
      };
    }
    const entityParent = /^(performer|studio|tag)-(.+)$/.exec(input.parentId || '');
    const explicitEntityId = input.personIds
      ? input.personIds.split(',')[0].replace('performer-', '')
      : input.studioIds
        ? input.studioIds.split(',')[0].replace('studio-', '')
        : input.genreIds
          ? input.genreIds.split(',')[0].replace('tag-', '')
          : null;
    if (entityParent || explicitEntityId) {
      return {
        kind: 'scenes',
        ...(await getEntityScenePage({
          entityId: entityParent?.[2] || explicitEntityId,
          entityKind:
            entityParent?.[1] ||
            (input.personIds ? 'performer' : input.studioIds ? 'studio' : 'tag'),
          video: input.video,
          userId,
          startIndex: input.startIndex,
          limit: input.limit,
        })),
      };
    }
    return {
      kind: 'scenes',
      ...(await getSceneLibraryPage({
        userId,
        startIndex: input.startIndex,
        limit: input.limit,
        query: input.searchTerm,
        video: input.video,
        sort: mapProtocolSort(input),
      })),
    };
  };

  const getProtocolLatestScenes = async ({ userId, limit = 20 } = {}) =>
    (await getSceneLibraryPage({ userId, limit: boundedInteger(limit, 20, 50) })).scenes;

  const getProtocolSuggestions = getProtocolLatestScenes;

  const getProtocolSearchHints = async ({ searchTerm, limit = 20 } = {}) => {
    const query = String(searchTerm || '').trim();
    if (query.length < 2) return { scenes: [], total: 0 };
    const page = await listSceneSummaries({
      query,
      limit: Math.min(boundedInteger(limit, 20, 50) * 5, 200),
    });
    const scenes = page.scenes
      .map((scene) => ({ scene, score: scoreProtocolScene(query, scene) }))
      .filter(({ score }) => score > 0)
      .sort((left, right) => right.score - left.score)
      .slice(0, boundedInteger(limit, 20, 50))
      .map(({ scene }) => scene);
    return { scenes, total: scenes.length };
  };

  // DeoVR reads: one Core request per list, with no per-scene requests.
  const SCENE_SORTS = new Set(['created_at', 'updated_at', 'title', 'duration', 'release_date']);
  const SCENE_FILTERS = [
    'studioId',
    'anyStudioId',
    'performerId',
    'tagId',
    'featuredCategory',
    'excludeSceneId',
    'excludePerformerId',
    'excludeStudioId',
    'excludeTagId',
  ];
  const BLOCK_FILTERS = SCENE_FILTERS.filter((name) => name.startsWith('exclude'));
  // A filter may hold several IDs (Core requires each), sent as repeated parameters.
  const appendFilters = (parameters, names, filters) => {
    for (const name of names) {
      for (const value of [filters[name]].flat()) {
        if (value) parameters.append(name, String(value));
      }
    }
  };
  // `category` is the account's content category (straight, gay, trans); omitted for all.
  const availableMedia = { headers: { 'Velvet-Available-Only': 'true' } };
  const listScenePage = async ({
    availableOnly = false,
    linksOnly = false,
    sort = 'created_at',
    direction = 'desc',
    video = '',
    cursor = '',
    limit = 100,
    query = '',
    category = '',
    ...filters
  } = {}) => {
    const libraryId = await getLibraryId();
    const parameters = new URLSearchParams({
      limit: String(boundedInteger(limit, 100, MAX_PAGE_SIZE)),
      sort: SCENE_SORTS.has(sort) ? sort : 'created_at',
      direction: direction === 'asc' ? 'asc' : 'desc',
    });
    if (availableOnly) parameters.set('countMode', 'page');
    if (video === 'vr' || video === 'flat') parameters.set('video', video);
    if (CONTENT_CATEGORIES.has(category)) parameters.set('category', category);
    if (query) parameters.set('q', String(query).slice(0, 500));
    appendFilters(parameters, SCENE_FILTERS, filters);
    if (cursor) parameters.set('cursor', String(cursor));
    const page = await request(
      `/api/v1/libraries/${encodeURIComponent(libraryId)}/scenes?${parameters}`,
      availableOnly && linksOnly
        ? { headers: { ...availableMedia.headers, 'Velvet-Scene-Fields': 'id' } }
        : availableOnly
          ? availableMedia
          : {}
    );
    return {
      items: page.items || [],
      total: Number(page.total || 0),
      nextCursor: page.nextCursor || null,
    };
  };

  // Core answers at most 50 IDs per read; unknown IDs are omitted. Items keep the given order.
  const listScenesByIds = async (sceneIds, { availableOnly = false } = {}) => {
    const ids = [...new Set((sceneIds || []).map(String).filter((id) => UUID_PATTERN.test(id)))];
    if (ids.length === 0) return [];
    const libraryId = await getLibraryId();
    const chunks = [];
    for (let start = 0; start < ids.length; start += 50) chunks.push(ids.slice(start, start + 50));
    const pages = await Promise.all(
      chunks.map((chunk) =>
        request(
          `/api/v1/libraries/${encodeURIComponent(libraryId)}/scenes?${new URLSearchParams({
            ids: chunk.join(','),
          })}`,
          availableOnly ? availableMedia : {}
        )
      )
    );
    const byId = new Map(pages.flatMap((page) => page.items || []).map((item) => [item.id, item]));
    return ids.map((id) => byId.get(id)).filter(Boolean);
  };

  // One scene for DeoVR: its detail (renditions, seek assets, timed actions), its list summary
  // (description, release date, performers, studios, tags) and its markers, read in parallel.
  // actingAccount is the owner the scene is read for (DeoVR's viewer), when there is one.
  const getSceneDetails = async (sceneId, { actingAccount = '' } = {}) => {
    const canonicalSceneId = await resolveSceneId(sceneId);
    const [scene, summaries, markers] = await Promise.all([
      request(`/api/v1/scenes/${encodeURIComponent(canonicalSceneId)}`, {
        headers: actingAccountHeaders(actingAccount),
      }),
      listScenesByIds([canonicalSceneId]),
      getMarkers(canonicalSceneId),
    ]);
    return { scene, summary: summaries[0] || {}, markers };
  };

  const listEntityPage = async (kind, { cursor = '', limit = 100 } = {}) => {
    const libraryId = await getLibraryId();
    const parameters = new URLSearchParams({
      kind,
      limit: String(boundedInteger(limit, 100, MAX_PAGE_SIZE)),
    });
    if (cursor) parameters.set('cursor', String(cursor));
    const page = await request(
      `/api/v1/libraries/${encodeURIComponent(libraryId)}/entities?${parameters}`
    );
    return { items: page.items || [], nextCursor: page.nextCursor || null };
  };

  // Core's stable scene number (DeoVR's id) back to the scene, or null when no scene holds it.
  const resolveSceneNumber = async (numericId) => {
    try {
      return (await request(`/api/v1/scene-numbers/${encodeURIComponent(String(numericId))}`))
        .sceneId;
    } catch (error) {
      if (error.status === 404) return null;
      throw error;
    }
  };

  // The first studios, performers or tags with the most scenes, as summary rows (id, name,
  // sceneCount): Core sorts and limits, so only those rows are read.
  const listEntityDirectory = async (
    kind,
    { video = '', limit = PROTOCOL_ENTITY_PAGE_SIZE } = {}
  ) => {
    const libraryId = await getLibraryId();
    const parameters = new URLSearchParams({
      kind,
      sort: 'sceneCount',
      direction: 'desc',
      limit: String(boundedInteger(limit, PROTOCOL_ENTITY_PAGE_SIZE, DIRECTORY_PAGE_MAX)),
    });
    if (video === 'vr' || video === 'flat') parameters.set('video', video);
    const page = await request(
      `/api/v1/libraries/${encodeURIComponent(libraryId)}/entity-directory/summary?${parameters}`
    );
    return page.items || [];
  };

  // One page of the directory with names: items, total and the cursor of the next page. Names
  // sort A to Z; the other sorts put the most, newest or latest first. `category` is for
  // performers and studios only (Core refuses it on tags).
  const listEntityDirectoryPage = async (
    kind,
    {
      video = '',
      cursor = '',
      limit = 24,
      sort = 'name',
      query = '',
      category = '',
      excludeEntityId = [],
    } = {}
  ) => {
    const libraryId = await getLibraryId();
    const order = DIRECTORY_SORTS.has(sort) ? sort : 'name';
    const parameters = new URLSearchParams({
      kind,
      sort: order,
      direction: order === 'name' ? 'asc' : 'desc',
      limit: String(boundedInteger(limit, 24, DIRECTORY_PAGE_MAX)),
    });
    if (video === 'vr' || video === 'flat') parameters.set('video', video);
    if (kind !== 'tag' && CONTENT_CATEGORIES.has(category)) parameters.set('category', category);
    if (query) parameters.set('q', String(query).slice(0, 500));
    appendFilters(parameters, ['excludeEntityId'], { excludeEntityId });
    if (cursor) parameters.set('cursor', String(cursor));
    const page = await request(
      `/api/v1/libraries/${encodeURIComponent(libraryId)}/entity-directory?${parameters}`
    );
    return {
      items: page.items || [],
      total: Number(page.total || 0),
      nextCursor: page.nextCursor || null,
    };
  };

  // One page of Core's recommendation candidates: the account's own when `personal`, else the
  // library's. Items keep their scene, score, reasons and sources.
  const listRecommendationPage = async ({
    personal = false,
    seed = '',
    limit = 100,
    cursor = '',
    video = '',
    category = '',
  } = {}) => {
    const libraryId = await getLibraryId();
    const parameters = new URLSearchParams({
      limit: String(boundedInteger(limit, 100, MAX_PAGE_SIZE)),
    });
    if (seed) parameters.set('seed', String(seed));
    if (video === 'vr' || video === 'flat') parameters.set('video', video);
    if (CONTENT_CATEGORIES.has(category)) parameters.set('category', category);
    if (cursor) parameters.set('cursor', String(cursor));
    const kind = personal ? 'account-recommendations' : 'recommendations';
    const page = await request(
      `/api/v1/libraries/${encodeURIComponent(libraryId)}/${kind}?${parameters}`
    );
    return { items: page.items || [], nextCursor: page.nextCursor || null };
  };

  // One page of the scenes Core relates to a scene, as scene list items.
  const listRelatedScenePage = async (sceneId, { video = '', cursor = '', limit = 60 } = {}) => {
    const libraryId = await getLibraryId();
    const parameters = new URLSearchParams({ limit: String(boundedInteger(limit, 60, 100)) });
    if (video === 'vr' || video === 'flat') parameters.set('video', video);
    if (cursor) parameters.set('cursor', String(cursor));
    const page = await request(
      `/api/v1/libraries/${encodeURIComponent(libraryId)}/scenes/${encodeURIComponent(
        sceneId
      )}/recommendations?${parameters}`
    );
    return {
      items: (page.items || []).map((item) => item?.scene).filter((scene) => scene?.id),
      nextCursor: page.nextCursor || null,
    };
  };

  // Core's catalog search over the given kinds, as discovery results (kind, id, title, artwork).
  const searchDiscovery = async (
    query,
    { kinds = [], limit = 50, category = '', ...blocks } = {}
  ) => {
    const libraryId = await getLibraryId();
    const parameters = new URLSearchParams({
      q: String(query || '').slice(0, 500),
      limit: String(boundedInteger(limit, 50, MAX_PAGE_SIZE)),
    });
    for (const kind of kinds) parameters.append('kind', kind);
    if (CONTENT_CATEGORIES.has(category)) parameters.set('category', category);
    appendFilters(parameters, BLOCK_FILTERS, blocks);
    const page = await request(
      `/api/v1/libraries/${encodeURIComponent(libraryId)}/search?${parameters}`
    );
    return page.items || [];
  };

  // The calculated featured categories, in their order.
  const listFeaturedCategories = async () => {
    const libraryId = await getLibraryId();
    const page = await request(
      `/api/v1/libraries/${encodeURIComponent(libraryId)}/featured-categories`
    );
    return page.items || [];
  };

  // Asks Core for a rendition's seek video. Best effort: never throws.
  const requestSeekVideo = async (sceneId, renditionId) => {
    try {
      const response = await fetchImpl(
        new URL(
          `/api/v1/scenes/${encodeURIComponent(sceneId)}/renditions/${encodeURIComponent(
            renditionId
          )}/seek-video`,
          `${normalizedBaseUrl}/`
        ),
        {
          method: 'POST',
          headers: {
            Accept: 'application/json',
            Authorization: `Bearer ${bearer()}`,
            'Velvet-API-Version': API_VERSION,
          },
        }
      );
      return response.ok;
    } catch {
      return false;
    }
  };

  const getRecentlyAddedScenes = async (limit = 50, video) =>
    getScenesByIds((await listSceneSummaries({ limit, video })).scenes.map((scene) => scene.id));
  const getLatestReleaseScenes = async (limit = 50, video) =>
    getScenesByIds((await listSceneSummaries({ limit, video })).scenes.map((scene) => scene.id));
  const getScenesByEntity = async (entityId, limit = 50) =>
    (await getEntityScenePage({ entityId, limit })).scenes.map(({ scene }) => scene);

  const findMatchingTagIds = async (searchTerm) => {
    const page = await listEntities('tag', { limit: 200 });
    const query = String(searchTerm || '')
      .trim()
      .toLocaleLowerCase();
    if (query.length < 2) return [];
    return page.items
      .filter((tag) =>
        String(tag.name || '')
          .toLocaleLowerCase()
          .includes(query)
      )
      .map((tag) => tag.id);
  };

  const findScenes = async ({ filter = {}, sceneFilter } = {}) => {
    const entityFilter = sceneFilter?.performers || sceneFilter?.studios || sceneFilter?.tags;
    if (entityFilter?.value?.[0]) {
      const page = await getEntityScenePage({
        entityId: String(entityFilter.value[0]),
        startIndex: Math.max(0, (Number(filter.page || 1) - 1) * Number(filter.per_page || 50)),
        limit: Number(filter.per_page || 50),
      });
      return { count: page.total, scenes: page.scenes.map(({ scene }) => scene) };
    }
    const page = await getSceneLibraryPage({
      startIndex: Math.max(0, (Number(filter.page || 1) - 1) * Number(filter.per_page || 50)),
      limit: Number(filter.per_page || 50),
      query: filter.q || '',
    });
    return {
      count: page.total,
      scenes: await getScenesByIds(page.scenes.map(({ scene }) => scene.id)),
    };
  };

  const autocomplete = async (query = '', limit = 8) => {
    const [performers, studios, tags, scenes] = await Promise.all([
      listEntities('performer', { limit }),
      listEntities('studio', { limit }),
      listEntities('tag', { limit }),
      listSceneSummaries({ query, limit }),
    ]);
    const needle = String(query || '')
      .trim()
      .toLocaleLowerCase();
    const matches = (items) =>
      items.filter(
        (item) =>
          !needle ||
          String(item.name || '')
            .toLocaleLowerCase()
            .includes(needle)
      );
    return {
      findPerformers: { performers: matches(performers.items) },
      findStudios: { studios: matches(studios.items) },
      findTags: { tags: matches(tags.items) },
      findScenes: { scenes: scenes.scenes },
    };
  };

  return {
    fetchResource,
    findScenes,
    autocomplete,
    getLibraryId,
    resolveSceneId,
    getSceneById,
    getScenesByIds,
    listScenePage,
    listScenesByIds,
    getSceneDetails,
    listEntityPage,
    listEntityDirectory,
    listEntityDirectoryPage,
    listRecommendationPage,
    listRelatedScenePage,
    searchDiscovery,
    listFeaturedCategories,
    resolveSceneNumber,
    requestSeekVideo,
    getEntityGraph,
    getUserFavoriteIds,
    getUserFavoriteRecords,
    getRecentlyAddedScenes,
    getLatestReleaseScenes,
    getScenesByTag: getScenesByEntity,
    getScenesByStudio: getScenesByEntity,
    getVRTags: async () => {
      const page = await listEntities('tag', { limit: 200 });
      return page.items.filter((tag) => /(?:^|\b)(?:vr|180|360|virtual)(?:\b|$)/i.test(tag.name));
    },
    getVRStudios: async () => (await listEntities('studio', { limit: 20, video: 'vr' })).items,
    getPerformersLibraryPage: async (input) => {
      const page = await listEntities('performer', input);
      return { performers: page.items, total: page.total, startIndex: page.startIndex };
    },
    getStudiosLibraryPage: async (input) => {
      const page = await listEntities('studio', input);
      return { studios: page.items, total: page.total, startIndex: page.startIndex };
    },
    getTagsLibraryPage: async (input) => {
      const page = await listEntities('tag', input);
      return { tags: page.items, total: page.total, startIndex: page.startIndex };
    },
    getFavoriteScenesPage: async ({ userId, startIndex = 0, limit = 50 } = {}) => {
      const favorites = await getUserFavoriteRecords(userId);
      return {
        favorites: favorites.slice(startIndex, startIndex + limit),
        total: favorites.length,
        startIndex,
      };
    },
    getSceneLibraryPage,
    getStudioScenePage: ({ studioId, ...input }) =>
      getEntityScenePage({ entityId: studioId, entityKind: 'studio', ...input }),
    getTagScenePage: ({ tagId, ...input }) =>
      getEntityScenePage({ entityId: tagId, entityKind: 'tag', ...input }),
    getPerformerScenePage: ({ performerId, ...input }) =>
      getEntityScenePage({ entityId: performerId, entityKind: 'performer', ...input }),
    findMatchingTagIds,
    getProtocolLibraryItems,
    getProtocolLatestScenes,
    getProtocolSuggestions,
    getProtocolSearchHints,
  };
}
