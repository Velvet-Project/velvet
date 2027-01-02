// The Hub's browse routes (/api/headset/v1): lists, Home, directories, search and suggestions,
// read as the session. Mounted by headset-api-routes.js, whose error handler answers the errors
// thrown here.
import {
  headsetBlockedFilters,
  headsetEntityBlocked,
  headsetExcludedEntities,
  headsetSceneBlocked,
  headsetSceneInCategory,
} from './headset-account-filters.js';
import {
  headsetHomeInput,
  headsetHomeRails,
  headsetHomeVrFilter,
  readHomeFeedBody,
} from './headset-home-feed.js';
import { createHeadsetLibrary, headsetPersonalizationOn, quietly } from './headset-library.js';
import { headsetFeedbackDismissed, headsetFeedbackOrder } from './headset-scene-extras.js';
import { HeadsetRenewalUnavailableError, HeadsetSignedOutError } from './headset-session-core.js';
import {
  decodeV1Cursor,
  encodeV1Cursor,
  filteredPage,
  v1SceneAccepts,
} from './headset-v1-browse.js';
import { V1_PAGE_SIZE, toV1Card } from './headset-v1-transform.js';

/** The owner's user data cannot be read (or is off): 503 personal_data_unavailable. */
export class PersonalDataUnavailableError extends Error {}
/** A list or directory cursor Core no longer continues: 409 cursor_expired. */
export class HeadsetCursorExpiredError extends Error {}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;
// Core rows read behind each 24-row page of a scene list.
const SCENE_READ_LIMIT = 100;
const SCENE_LISTS = {
  new: { sort: 'created_at' },
  released: { sort: 'release_date' },
  all: { sort: 'title', direction: 'asc' },
};
const OWNER_LISTS = new Set(['collection', 'continue', 'history', 'following']);
// Following reads at most this many followed studios (Core's anyStudioId bound).
const FOLLOWED_STUDIOS_MAX = 50;
const ENTITY_FILTERS = { studio: 'studioId', performer: 'performerId', tag: 'tagId' };
const ENTITY_BLOCKS = {
  studio: 'excludeStudioId',
  performer: 'excludePerformerId',
  tag: 'excludeTagId',
};
// The Hub's directory sorts: names A to Z, newest first, most scenes first.
const DIRECTORY_SORTS = { name: 'name', recent: 'created_at', scenes: 'sceneCount' };
const CATEGORIES = new Set(['straight', 'gay', 'trans']);
// Core's history answers its newest 100 entries.
const HISTORY_LIMIT = 100;
// Continue rows behind card progress and Home: Web's cards read 200, Core's page holds up to 200.
const CONTINUE_PAGE = 200;
// What Web's Home reads (homeFeed.ts, useHomepageFeed.ts).
const HOME = {
  catalog: 40,
  candidates: 100,
  seed: 'home-v1',
  history: 50,
  directory: 100,
  favoriteScenes: 100,
};
const SUGGEST_KINDS = ['scene', 'performer', 'studio', 'tag'];
const SUGGEST_READ = 50;
const SUGGEST_GROUP = 8;
const QUERY_MIN = 2;
const QUERY_MAX = 200;

const isSessionError = (error) =>
  error instanceof HeadsetSignedOutError || error instanceof HeadsetRenewalUnavailableError;
const httpError = (status) => Object.assign(new Error(`headset request ${status}`), { status });

// One query value as text: '' when absent, null when repeated or not text.
const queryText = (value) => (value === undefined ? '' : typeof value === 'string' ? value : null);

/** The list filters and position of a request; a bad value is a 400. */
function listFilters(query) {
  const [video, projection, tagId, cursorText] = ['video', 'projection', 'tagId', 'cursor'].map(
    (name) => queryText(query[name])
  );
  if ([video, projection, tagId, cursorText].includes(null)) throw httpError(400);
  if (video && video !== 'vr' && video !== 'flat') throw httpError(400);
  if (projection && projection !== '180' && projection !== '360') throw httpError(400);
  // 180 and 360 are VR, never flat.
  if (projection && video === 'flat') throw httpError(400);
  if (tagId && !UUID.test(tagId)) throw httpError(400);
  const cursor = cursorText ? decodeV1Cursor(cursorText) : null;
  if (cursorText && !cursor) throw httpError(400);
  return { video, projection, tagId, cursor };
}

// Newest first by viewedAt; entries without a date last.
const newestHistory = (items) =>
  (Array.isArray(items) ? items : [])
    .map((entry, index) => ({ entry, at: Date.parse(entry?.viewedAt) || 0, index }))
    .sort((left, right) => right.at - left.at || left.index - right.index)
    .map(({ entry }) => entry);

const progressOf = (entry) => {
  const position = Number(entry?.positionMs);
  const duration = Number(entry?.durationMs);
  if (!(duration > 0) || !(position >= 0)) return null;
  return Math.min(1, position / duration);
};

const entityRow = (entity) => ({
  id: entity.id,
  name: entity.name || '',
  image: entity.artworkState === 'ready' && entity.artworkUrl ? entity.artworkUrl : null,
  sceneCount: Number(entity.sceneCount || 0),
});

/**
 * One request's reads as the session, each made at most once: settings, the content category,
 * and what enriches cards (favorites, continue progress). Owner reads fail softly (ER-09);
 * an ended session still answers the request.
 */
function browseReads(req, logger) {
  const { catalog, owner } = req.headset;
  const library = createHeadsetLibrary({ catalog, owner, listable: () => true, logger });
  const once = (read) => {
    let result;
    return () => (result ??= read());
  };
  // A settings document as { value } (null value when none is stored), or null when unreadable.
  const settings = (document) =>
    once(async () => {
      if (!owner) return null;
      try {
        return { value: (await owner.json(`/api/v1/user-settings/${document}`))?.value ?? null };
      } catch (error) {
        if (isSessionError(error)) throw error;
        return error?.status === 404 ? { value: null } : null;
      }
    });
  const preferences = settings('preferences');
  const visual = settings('visual');
  const libraryPath = once(
    async () => `/api/v1/libraries/${encodeURIComponent(await catalog.getLibraryId())}`
  );
  const continuePage = once(async () =>
    owner
      ? quietly(async () => owner.json(`${await libraryPath()}/continue?limit=${CONTINUE_PAGE}`))
      : null
  );
  // A personal read: an unreadable store is personal_data_unavailable.
  const personal = async (read) => {
    if (!owner) throw new PersonalDataUnavailableError();
    try {
      return await read();
    } catch (error) {
      if (isSessionError(error)) throw error;
      throw new PersonalDataUnavailableError();
    }
  };
  // On, off, or null when the preferences cannot be read.
  const personalization = async () => {
    const read = await preferences();
    return read ? headsetPersonalizationOn(read.value) : null;
  };
  const enrichment = once(async () => {
    const [favorites, continuing, personalizationOn] = await Promise.all([
      library.favoriteIds({ unknownAsNull: true }),
      continuePage(),
      personalization(),
    ]);
    // Web's cards show progress only while personalization is on (SceneCardProgressProvider).
    const progress =
      continuing && personalizationOn === true
        ? new Map((continuing.items || []).map((entry) => [entry?.scene?.id, progressOf(entry)]))
        : null;
    return { favorites, progress };
  });
  // Recommendation feedback while personalization is on; [] when off or unreadable.
  const feedback = once(async () => {
    if (!owner || (await personalization()) !== true) return [];
    const read = await quietly(() => owner.json('/api/v1/account/recommendation-feedback'));
    return Array.isArray(read?.items) ? read.items : [];
  });
  return {
    catalog,
    owner,
    preferences,
    visual,
    libraryPath,
    continuePage,
    enrichment,
    personal,
    personalization,
    feedback,
    // The account's content category, or undefined for all (or when the settings are unreadable).
    async category() {
      const category = (await visual())?.value?.contentCategory;
      return CATEGORIES.has(category) ? category : undefined;
    },
    // The account's blocked content (the visual settings' excludedEntities), normalized.
    async excluded() {
      return headsetExcludedEntities((await visual())?.value?.excludedEntities);
    },
  };
}

// A Core list or directory read whose 409 means its cursor expired; the Hub restarts the list.
// Core also answers 400 to a cursor bound to another category; with a cursor sent, that restarts too.
const restartable = async (cursor, read) => {
  try {
    return await read();
  } catch (error) {
    const status = Number(error?.status);
    if (status === 409 || (status === 400 && cursor)) {
      throw new HeadsetCursorExpiredError('cursor expired');
    }
    throw error;
  }
};

const cardOf = (scene, { favorites, progress }) =>
  toV1Card(scene, {
    favorite: favorites ? favorites.has(scene.id) : null,
    progress: progress ? (progress.get(scene.id) ?? null) : null,
  });
const withCard = (scene, enrichment) =>
  scene ? { ...scene, card: cardOf(scene, enrichment) } : scene;

// Lists, Home, directories, search and suggestions (SH-04, SH-12, SH-13, SH-16/17, SH-21).
export function mountHeadsetBrowseRoutes(
  router,
  { logger = console, now = () => Date.now() } = {}
) {
  const handle = (answer) => async (req, res, next) => {
    try {
      return res.json(await answer(req, browseReads(req, logger)));
    } catch (error) {
      return next(error);
    }
  };

  // A 24-row list answer: cards enriched with favorite and progress, and an opaque cursor. A
  // walk's own `progress` (continue's rows) wins over the continue rail's first page.
  const listAnswer = async (key, reads, walk) => {
    const [page, enrichment] = await Promise.all([walk, reads.enrichment()]);
    const progress = page.progress
      ? new Map([...(enrichment.progress || []), ...page.progress])
      : enrichment.progress;
    return {
      key,
      pageSize: V1_PAGE_SIZE,
      items: page.items.map((scene) => cardOf(scene, { ...enrichment, progress })),
      nextCursor: page.nextCursor ? encodeV1Cursor(page.nextCursor) : null,
    };
  };

  // A Core scene list as the session: Core applies video, tags, the content category and blocked
  // content (as Web's browse sends it); the walk keeps 180 or 360, and drops blocked content past
  // Core's bounds.
  const sceneWalk = async (reads, filters, query, keep = () => true) => {
    const [category, excluded] = await Promise.all([reads.category(), reads.excluded()]);
    const tagIds = [query.tagId, filters.tagId].filter(Boolean);
    const tagged = tagIds.length ? { tagId: tagIds.length > 1 ? tagIds : tagIds[0] } : {};
    return filteredPage({
      cursor: filters.cursor,
      accept: (scene) =>
        v1SceneAccepts(scene, { projection: filters.projection }) &&
        !headsetSceneBlocked(scene, excluded) &&
        keep(scene),
      read: (cursor) =>
        restartable(cursor, () =>
          reads.catalog.listScenePage({
            ...query,
            ...tagged,
            video: filters.video || (filters.projection ? 'vr' : ''),
            ...(category ? { category } : {}),
            ...headsetBlockedFilters(excluded),
            limit: SCENE_READ_LIMIT,
            cursor,
          })
        ),
    });
  };

  // What Web hides from Continue Watching and History, which Core does not filter: the content
  // category and blocked content (Web's Collection shows every favorite).
  const accountAccepts = async (reads) => {
    const [visual, excluded] = await Promise.all([reads.visual(), reads.excluded()]);
    const category = visual?.value?.contentCategory;
    return (scene) =>
      headsetSceneInCategory(scene, category) && !headsetSceneBlocked(scene, excluded);
  };

  // Scenes Core relates to one scene, as Web's scene page lists them (no content category).
  const relatedWalk = async (reads, sceneId, filters) => {
    const [excluded, feedback] = await Promise.all([reads.excluded(), reads.feedback()]);
    const page = await filteredPage({
      cursor: filters.cursor,
      accept: (scene) =>
        scene.id !== sceneId &&
        v1SceneAccepts(scene, filters) &&
        !headsetSceneBlocked(scene, excluded) &&
        !headsetFeedbackDismissed(scene, feedback),
      read: (cursor) =>
        restartable(cursor, () =>
          reads.catalog.listRelatedScenePage(sceneId, {
            video: filters.video || (filters.projection ? 'vr' : ''),
            cursor,
            limit: SCENE_READ_LIMIT,
          })
        ),
    });
    return { ...page, items: headsetFeedbackOrder(page.items, feedback) };
  };

  // Owner rows joined with their scenes' list items, which carry the frame formats.
  const joinScenes = async (reads, entries, idOf) => {
    const ids = entries.map(idOf).filter(Boolean);
    const scenes = ids.length ? await reads.catalog.listScenesByIds(ids) : [];
    const byId = new Map(scenes.map((scene) => [scene.id, scene]));
    return entries.map((entry) => byId.get(idOf(entry)));
  };

  // Favorites or continue, 24 rows a read, in Core's order, with the progress of the rows read.
  const ownerWalk = async (reads, rail, filters) => {
    const [libraryPath, account] = await Promise.all([
      reads.libraryPath(),
      rail === 'continue' ? accountAccepts(reads) : () => true,
    ]);
    const progress = new Map();
    const page = await filteredPage({
      cursor: filters.cursor,
      accept: (scene) => v1SceneAccepts(scene, filters) && account(scene),
      read: async (cursor) => {
        const parameters = new URLSearchParams({ limit: String(V1_PAGE_SIZE) });
        if (cursor) parameters.set('cursor', cursor);
        const answer = await reads.personal(() =>
          reads.owner.json(`${libraryPath}/${rail}?${parameters}`)
        );
        const entries = answer?.items || [];
        if (rail === 'continue') {
          for (const entry of entries) progress.set(entry?.scene?.id, progressOf(entry));
        }
        return {
          items: await joinScenes(reads, entries, (entry) => entry?.scene?.id),
          nextCursor: answer?.nextCursor || null,
        };
      },
    });
    return { ...page, ...(rail === 'continue' ? { progress } : {}) };
  };

  // The newest 100 history entries, cut into 24-row pages by the cursor's offset.
  const historyWalk = async (reads, filters) => {
    const [history, account] = await Promise.all([
      reads.personal(() => reads.owner.json('/api/v1/history')),
      accountAccepts(reads),
    ]);
    const entries = newestHistory(history?.items).slice(0, HISTORY_LIMIT);
    return filteredPage({
      cursor: filters.cursor,
      accept: (scene) => v1SceneAccepts(scene, filters) && account(scene),
      read: async () => ({
        items: await joinScenes(reads, entries, (entry) => entry?.sceneId),
        nextCursor: null,
      }),
    });
  };

  // Scenes of the followed studios, newest follows first, each rechecked against the follows.
  const followingWalk = async (reads, filters) => {
    const follows = await reads.personal(() => reads.owner.json('/api/v1/favorites/studios'));
    const studioIds = [
      ...new Set((follows?.items || []).map((entry) => entry?.id).filter((id) => UUID.test(id))),
    ].slice(0, FOLLOWED_STUDIOS_MAX);
    if (studioIds.length === 0) return { items: [], nextCursor: null };
    const followed = new Set(studioIds);
    return sceneWalk(reads, filters, { sort: 'created_at', anyStudioId: studioIds }, (scene) =>
      (scene.studios || []).some((studio) => followed.has(studio?.id))
    );
  };

  const empty = (key) => ({ key, pageSize: V1_PAGE_SIZE, items: [], nextCursor: null });

  router.get(
    '/lists/:key',
    handle(async (req, reads) => {
      const { key } = req.params;
      if (!SCENE_LISTS[key] && !OWNER_LISTS.has(key)) throw httpError(404);
      const filters = listFilters(req.query);
      if (SCENE_LISTS[key])
        return listAnswer(key, reads, sceneWalk(reads, filters, SCENE_LISTS[key]));
      if (!reads.owner) throw new PersonalDataUnavailableError();
      if (key === 'collection')
        return listAnswer(key, reads, ownerWalk(reads, 'favorites', filters));
      if (key === 'following') return listAnswer(key, reads, followingWalk(reads, filters));
      const personalization = await reads.personalization();
      if (personalization === null) throw new PersonalDataUnavailableError();
      if (!personalization) return empty(key);
      return listAnswer(
        key,
        reads,
        key === 'continue' ? ownerWalk(reads, 'continue', filters) : historyWalk(reads, filters)
      );
    })
  );

  router.get(
    '/directories/:kind',
    handle(async (req, reads) => {
      const { kind } = req.params;
      if (!ENTITY_FILTERS[kind]) throw httpError(404);
      const [video, sortName, cursorText] = ['video', 'sort', 'cursor'].map((name) =>
        queryText(req.query[name])
      );
      if ([video, sortName, cursorText].includes(null)) throw httpError(400);
      if (video && video !== 'vr' && video !== 'flat') throw httpError(400);
      const sort = DIRECTORY_SORTS[sortName || 'name'];
      if (!sort) throw httpError(400);
      const cursor = cursorText ? decodeV1Cursor(cursorText) : null;
      if (cursorText && !cursor) throw httpError(400);
      // Core refuses a category on tags.
      const category = kind === 'tag' ? undefined : await reads.category();
      const excluded = await reads.excluded();
      const blocked = headsetBlockedFilters(excluded)[ENTITY_BLOCKS[kind]];
      const page = await restartable(cursor?.c, () =>
        reads.catalog.listEntityDirectoryPage(kind, {
          ...(video ? { video } : {}),
          cursor: cursor?.c || '',
          limit: V1_PAGE_SIZE,
          sort,
          ...(category ? { category } : {}),
          ...(blocked ? { excludeEntityId: blocked } : {}),
        })
      );
      return {
        // Core leaves the blocked ones out up to its bound; the page drops any past it.
        items: (page.items || [])
          .filter((entity) => !headsetEntityBlocked(kind, entity.id, excluded))
          .map(entityRow),
        // Every entity the filters keep (Core's CatalogEntityDirectory.total); null when not a number.
        total: Number.isFinite(page.total) ? page.total : null,
        nextCursor: page.nextCursor ? encodeV1Cursor({ c: page.nextCursor, s: 0 }) : null,
      };
    })
  );

  router.get(
    '/directories/:kind/:id/scenes',
    handle(async (req, reads) => {
      const { kind, id } = req.params;
      if (!ENTITY_FILTERS[kind] || !UUID.test(id)) throw httpError(404);
      const filters = listFilters(req.query);
      return listAnswer(kind, reads, sceneWalk(reads, filters, { [ENTITY_FILTERS[kind]]: id }));
    })
  );

  router.get(
    '/scenes/:sceneId/related',
    handle(async (req, reads) => {
      const { sceneId } = req.params;
      if (!UUID.test(sceneId)) throw httpError(400);
      return listAnswer('related', reads, relatedWalk(reads, sceneId, listFilters(req.query)));
    })
  );

  router.get(
    '/search',
    handle(async (req, reads) => {
      const query = (queryText(req.query.q) ?? '').trim();
      if (!query || query.length > QUERY_MAX) throw httpError(400);
      const filters = listFilters(req.query);
      return listAnswer('search', reads, sceneWalk(reads, filters, { query }));
    })
  );

  // Typed suggestions, as Web's search box reads them; the Hub offers the typed text first.
  router.get(
    '/suggest',
    handle(async (req, reads) => {
      const query = queryText(req.query.q) ?? '';
      const typed = query.trim();
      if (typed.length < QUERY_MIN || typed.length > QUERY_MAX) return { query, groups: {} };
      const [category, excluded] = await Promise.all([reads.category(), reads.excluded()]);
      const results = await reads.catalog.searchDiscovery(typed, {
        kinds: SUGGEST_KINDS,
        limit: SUGGEST_READ,
        ...(category ? { category } : {}),
        ...headsetBlockedFilters(excluded),
      });
      // Core leaves blocked content out up to its bounds; what is past them goes here.
      const group = (kind) =>
        results
          .filter(
            (result) =>
              result?.kind === kind && result.id && !headsetEntityBlocked(kind, result.id, excluded)
          )
          .slice(0, SUGGEST_GROUP);
      const suggested = group('scene');
      const listed = suggested.length
        ? await reads.catalog.listScenesByIds(suggested.map((scene) => scene.id))
        : [];
      const hidden = new Set(
        listed.filter((scene) => headsetSceneBlocked(scene, excluded)).map((scene) => scene.id)
      );
      const scenes = suggested.filter((scene) => !hidden.has(scene.id));
      const covers = new Map(
        listed
          .filter((scene) => scene.artworkState === 'ready' && scene.artworkUrl)
          .map((scene) => [scene.id, scene.artworkUrl])
      );
      const entry = (result, image) => ({
        id: result.id,
        name: result.title || '',
        image: image || null,
        open: { kind: result.kind, id: result.id },
      });
      const entities = (kind) => group(kind).map((result) => entry(result, result.artworkUrl));
      return {
        query,
        groups: {
          performers: entities('performer'),
          studios: entities('studio'),
          tags: entities('tag'),
          scenes: scenes.map((result) => entry(result, covers.get(result.id))),
        },
      };
    })
  );

  /**
   * The Core reads Web's Home makes (homeFeed.ts, useHomepageFeed.ts), raw. Every read but the
   * catalog is soft: null on failure. `video` is Core's VR choice, '' for all.
   */
  const homeReads = async (reads, video) => {
    const { catalog, owner } = reads;
    const soft = (read) => (owner ? quietly(read) : Promise.resolve(null));
    const [libraryId, category, preferences, visual, libraryPath] = await Promise.all([
      catalog.getLibraryId(),
      reads.category(),
      reads.preferences(),
      reads.visual(),
      reads.libraryPath(),
    ]);
    const chosen = { ...(video ? { video } : {}), ...(category ? { category } : {}) };
    const favoritesOf = async () => {
      const [performers, studios, tags, scenes] = await Promise.all([
        ...['performers', 'studios', 'tags'].map((kind) =>
          soft(() => owner.json(`/api/v1/favorites/${kind}`))
        ),
        soft(() => owner.json(`${libraryPath}/favorites?limit=${HOME.favoriteScenes}`)),
      ]);
      if (![performers, studios, tags, scenes].every(Boolean)) return null;
      return { performers, studios, tags, scenes };
    };
    // Web's Home reads the account's own candidates only in account mode, and the library's
    // when those cannot be read.
    const recommendations = async () => {
      const read = (personal) =>
        quietly(() =>
          catalog.listRecommendationPage({
            personal,
            seed: HOME.seed,
            limit: HOME.candidates,
            ...chosen,
          })
        );
      const personal = preferences?.value?.recommendationMode === 'account';
      return (personal && (await read(true))) || read(false);
    };
    const [latest, candidates, history, directory, favorites, feedback, continuing] =
      await Promise.all([
        catalog.listScenePage({ sort: 'created_at', limit: HOME.catalog, ...chosen }),
        recommendations(),
        soft(() => owner.json('/api/v1/history')),
        quietly(() =>
          catalog.listEntityDirectoryPage('performer', {
            sort: 'created_at',
            limit: HOME.directory,
            ...chosen,
          })
        ),
        favoritesOf(),
        soft(() => owner.json('/api/v1/account/recommendation-feedback')),
        reads.continuePage(),
      ]);
    return {
      libraryId,
      preferences,
      visual,
      latest,
      candidates,
      history,
      directory,
      favorites,
      feedback,
      continuing,
    };
  };

  // Home's raw reads, keyed by the home-feed fixture's input names; /home/feed composes them.
  router.get(
    '/home',
    handle(async (req, reads) => {
      const { video } = listFilters({ video: req.query.video });
      const [home, enrichment] = await Promise.all([homeReads(reads, video), reads.enrichment()]);
      const { preferences, visual, latest, candidates, history, directory, favorites } = home;
      const sceneRows = (rows) =>
        (rows || []).map((row) => ({ ...row, scene: withCard(row.scene, enrichment) }));
      return {
        libraryId: home.libraryId,
        catalog: (latest.items || []).map((scene) => withCard(scene, enrichment)),
        candidates: candidates ? sceneRows(candidates.items) : null,
        extra: [],
        history: history ? newestHistory(history.items).slice(0, HOME.history) : null,
        directory: directory ? directory.items || [] : null,
        favorites: favorites
          ? {
              performers: favorites.performers.items || [],
              studios: favorites.studios.items || [],
              tags: favorites.tags.items || [],
              scenes: sceneRows(favorites.scenes.items),
            }
          : null,
        feedback: home.feedback ? home.feedback.items || [] : null,
        continueWatching: home.continuing ? sceneRows(home.continuing.items) : null,
        settings:
          preferences && visual ? { preferences: preferences.value, visual: visual.value } : null,
      };
    })
  );

  // Home composed as Web composes it (headset-home-feed.js), for this headset's exposure and
  // delivered cards. Nothing from the body is kept.
  router.post(
    '/home/feed',
    handle(async (req, reads) => {
      const hub = readHomeFeedBody(req.body, now());
      if (!hub) throw httpError(400);
      const { video: chosen } = listFilters({ video: req.query.video });
      const { vrFilter, video } = headsetHomeVrFilter(chosen, (await reads.visual())?.value);
      const [home, enrichment] = await Promise.all([homeReads(reads, video), reads.enrichment()]);
      // Continue rows joined with their scenes' list items, as the continue list is.
      const rows = (home.continuing?.items || []).filter((row) => row?.scene?.id);
      const joined = rows.length
        ? (await quietly(() => reads.catalog.listScenesByIds(rows.map((row) => row.scene.id)))) ||
          []
        : [];
      const joinedById = new Map(joined.map((scene) => [scene.id, scene]));
      const continuing = rows.flatMap((row) =>
        joinedById.has(row.scene.id) ? [{ ...row, scene: joinedById.get(row.scene.id) }] : []
      );
      const coreScenes = new Map(
        [
          ...(home.latest.items || []),
          ...(home.candidates?.items || []).map((row) => row?.scene),
          ...joined,
        ]
          .filter((scene) => scene?.id)
          .map((scene) => [scene.id, scene])
      );
      const composed = headsetHomeInput(
        {
          libraryId: home.libraryId,
          preferences: home.preferences?.value ?? null,
          visual: home.visual?.value ?? null,
          catalog: home.latest.items || [],
          candidates: home.candidates?.items || [],
          history: home.history?.items || [],
          directory: home.directory?.items || [],
          favorites: home.favorites && {
            performers: home.favorites.performers.items || [],
            studios: home.favorites.studios.items || [],
            tags: home.favorites.tags.items || [],
          },
          favoriteScenes: enrichment.favorites,
          feedback: home.feedback?.items || [],
          continuing,
        },
        { ...hub, vrFilter }
      );
      return headsetHomeRails(composed, (scene) => {
        const item = coreScenes.get(scene.id);
        return item ? cardOf(item, enrichment) : null;
      });
    })
  );
}
