// The sections every headset client lists, by key; encoders name them. Unshowable ones are skipped.
import { HeadsetRenewalUnavailableError, HeadsetSignedOutError } from './headset-session-core.js';
import { headsetListable } from './headset-presentation.js';

export const HEADSET_PAGE_SIZE = 100;
export const HEADSET_GROUP_SIZE = 40;
export const HEADSET_ENTITY_GROUPS = 8;
export const HEADSET_PLAYLIST_GROUPS = 10;
export const HEADSET_MAX_PAGE = 500;
export const HEADSET_HISTORY_LIMIT = 100;
// "All Scenes" reads at most this many scenes, newest first.
// HereSphere has no paging; a safety stop, not a page size.
export const HEADSET_ALL_SCENES_LIMIT = 50_000;
// The largest scene page Core's catalog client serves (MAX_PAGE_SIZE there); fewer reads for All Scenes.
export const HEADSET_ALL_SCENES_PAGE_SIZE = 200;
// A favorites check reads the owner's favorites this many at a time, at most this many pages.
export const HEADSET_FAVORITE_PAGE_SIZE = 200;
export const HEADSET_FAVORITE_MAX_PAGES = 50;

// A ratings read pages this many at a time, at most this many pages (5000, user data's limit).
export const HEADSET_RATING_PAGE_SIZE = 200;
export const HEADSET_RATING_MAX_PAGES = 25;

/** A person's scene rating as Core sends it: 0.5 to 5 in halves; anything else is no rating. */
export const headsetRating = (value) =>
  typeof value === 'number' && value >= 0.5 && value <= 5 && Number.isInteger(value * 2)
    ? value
    : null;
// Owner lists walk at most this many pages; a page past it is empty, never a repeat.
const OWNER_MAX_PAGE = 50;
const CORE_READ_CONCURRENCY = 8;
const SCAN_PAGE_CONCURRENCY = 3;

const SCENE_LISTS = {
  recent: { sort: 'created_at', video: 'vr' },
  latest: { sort: 'release_date', video: 'vr' },
  flat: { sort: 'created_at', video: 'flat' },
};
const ENTITY_FILTERS = { studio: 'studioId', performer: 'performerId', tag: 'tagId' };

// An optional read: null when it fails, except when the session itself has ended.
export const quietly = async (read) => {
  try {
    return await read();
  } catch (error) {
    // An ended or unrenewable session is the request's answer, not a missing optional read.
    if (error instanceof HeadsetSignedOutError || error instanceof HeadsetRenewalUnavailableError) {
      throw error;
    }
    return null;
  }
};

async function mapLimited(values, limit, mapper) {
  const results = new Array(values.length);
  let next = 0;
  await Promise.all(
    Array.from({ length: Math.min(limit, values.length) }, async () => {
      while (next < values.length) {
        const index = next;
        next += 1;
        results[index] = await mapper(values[index], index);
      }
    })
  );
  return results;
}

/** Whether a preferences document (its value) turns personalization on: a mode other than off. */
export const headsetPersonalizationOn = (preferences) => {
  const mode = preferences?.recommendationMode;
  return Boolean(mode) && mode !== 'off';
};

/** The Core cursor that starts each numbered page of a list, so page N costs one read after N-1. */
export function createHeadsetPageCursors({ maxLists = 500 } = {}) {
  const lists = new Map();
  return {
    get(key, page) {
      return lists.get(key)?.[page];
    },
    nearest(key, page) {
      const cursors = lists.get(key) || [];
      for (let known = Math.min(page, cursors.length - 1); known >= 1; known -= 1) {
        if (cursors[known] !== undefined) return [known, cursors[known]];
      }
      return [1, ''];
    },
    set(key, page, cursor) {
      if (!lists.has(key)) {
        if (lists.size >= maxLists) lists.delete(lists.keys().next().value);
        lists.set(key, []);
      }
      lists.get(key)[page] = cursor;
    },
  };
}

// The page number a section's title shows: only past the first page.
const shownPage = (page) => (page > 1 ? { page } : {});

// One All Scenes walk per video filter, reused by the library and scan HereSphere sends together.
export function createAllScenesCache({ ttlMs = 60_000, now = () => Date.now() } = {}) {
  const entries = new Map();
  return {
    get(key) {
      const entry = entries.get(key);
      if (entry && now() - entry.at <= ttlMs) return entry.items;
      // An expired walk would otherwise stay in memory.
      entries.delete(key);
      return undefined;
    },
    set(key, items) {
      entries.set(key, { at: now(), items });
    },
  };
}

export function createHeadsetLibrary({
  catalog,
  owner = null,
  video = '',
  cursors = createHeadsetPageCursors(),
  pageSize = HEADSET_PAGE_SIZE,
  groupSize = HEADSET_GROUP_SIZE,
  entityGroups = HEADSET_ENTITY_GROUPS,
  playlistGroups = HEADSET_PLAYLIST_GROUPS,
  listable = headsetListable,
  // Where a failed All Scenes page is reported; the walk keeps what it read.
  logger = null,
  // Shared catalog summaries only; never favorites, ratings or history.
  allScenesCache = null,
}) {
  const chosenVideo = video === 'vr' || video === 'flat' ? video : '';
  // Which items this client lists; Array.filter's index never reaches the rule.
  const showable = (items) => items.filter((item) => listable(item));
  const ownerJson = (path) => (owner ? quietly(() => owner.json(path)) : Promise.resolve(null));

  // Page `page` (1-based) of a Core scene list: one read plus a walk from the nearest cursor.
  const scenePage = async (key, query, page = 1) => {
    const number = Math.max(1, Number(page) || 1);
    if (number > HEADSET_MAX_PAGE) return [];
    let [at, cursor] = number === 1 ? [1, ''] : cursors.nearest(key, number);
    for (;;) {
      const result = await catalog.listScenePage({ ...query, limit: pageSize, cursor });
      if (result.nextCursor) cursors.set(key, at + 1, result.nextCursor);
      if (at === number) return result.items;
      if (!result.nextCursor) return [];
      at += 1;
      cursor = result.nextCursor;
    }
  };

  const sceneList = async (key, page = 1) => ({
    key,
    ...shownPage(page),
    items: showable(
      await scenePage(
        `${key}|${chosenVideo}`,
        { sort: SCENE_LISTS[key].sort, video: chosenVideo || SCENE_LISTS[key].video },
        page
      )
    ),
  });

  const personalizationOn = async () =>
    headsetPersonalizationOn((await ownerJson('/api/v1/user-settings/preferences'))?.value);

  // One page of the owner's favorites, or null when Core cannot be read.
  const favoritesPage = (libraryId, cursor) => {
    const parameters = new URLSearchParams({ limit: String(HEADSET_FAVORITE_PAGE_SIZE) });
    if (cursor) parameters.set('cursor', cursor);
    return ownerJson(`/api/v1/libraries/${encodeURIComponent(libraryId)}/favorites?${parameters}`);
  };

  // Scenes by id, tried twice; a failed read lists nothing rather than unclassified scenes.
  const browseScenes = async (ids) => {
    if (ids.length === 0) return [];
    return (
      (await quietly(() => catalog.listScenesByIds(ids))) ||
      (await quietly(() => catalog.listScenesByIds(ids))) ||
      []
    );
  };

  // Owner lists embed summaries without frame formats, so their scenes are read again.
  const ownerItems = async (entries) => {
    const embedded = entries.map((entry) => entry?.scene).filter((scene) => scene?.id);
    if (embedded.length === 0) return [];
    const browsed = await browseScenes(embedded.map((scene) => scene.id));
    const byId = new Map(browsed.map((scene) => [scene.id, scene]));
    return showable(
      embedded.filter((scene) => byId.has(scene.id)).map((scene) => byId.get(scene.id))
    );
  };

  // Page `page` of an owner list (favorites, continue), walking its cursors from the start.
  const ownerRail = async (rail, page = 1) => {
    const libraryId = await catalog.getLibraryId();
    const number = Math.max(1, Number(page) || 1);
    const section = { key: rail, ...shownPage(number) };
    if (number > OWNER_MAX_PAGE) return { ...section, items: [] };
    let cursor = '';
    for (let at = 1; ; at += 1) {
      const parameters = new URLSearchParams({ limit: String(pageSize) });
      if (cursor) parameters.set('cursor', cursor);
      const result = await ownerJson(
        `/api/v1/libraries/${encodeURIComponent(libraryId)}/${rail}?${parameters}`
      );
      if (!result) return at === 1 ? null : { ...section, items: [] };
      if (at === number) return { ...section, items: await ownerItems(result.items || []) };
      cursor = result.nextCursor || '';
      if (!cursor) return { ...section, items: [] };
    }
  };

  const newestHistory = (history) => (history?.items || []).slice(0, HEADSET_HISTORY_LIMIT);

  const historySections = (history, byId) => {
    const entries = newestHistory(history).filter((entry) => byId.has(entry.sceneId));
    const mostPlayed = entries
      .slice()
      .sort((left, right) => Number(right.playCount || 0) - Number(left.playCount || 0));
    const items = (list) => showable(list.map((entry) => byId.get(entry.sceneId)));
    return [
      { key: 'history', items: items(entries) },
      { key: 'mostplayed', items: items(mostPlayed) },
    ];
  };

  // The most-used studios and performers, and featured categories, else the most-used tags.
  const entityGroupsOf = async () => {
    const [studios, performers, featured] = await Promise.all([
      quietly(() =>
        catalog.listEntityDirectory('studio', { video: chosenVideo, limit: entityGroups })
      ),
      quietly(() =>
        catalog.listEntityDirectory('performer', { video: chosenVideo, limit: entityGroups })
      ),
      quietly(() => catalog.listFeaturedCategories()),
    ]);
    let categories = (featured || []).map((category) => ({
      group: 'category',
      name: category.name,
      query: { featuredCategory: category.tagId },
    }));
    if (categories.length === 0) {
      categories = (
        (await quietly(() =>
          catalog.listEntityDirectory('tag', { video: chosenVideo, limit: entityGroups })
        )) || []
      )
        .filter((tag) => Number(tag.sceneCount || 0) > 0)
        .map((tag) => ({ group: 'category', name: tag.name, query: { tagId: tag.id } }));
    }
    const top = (entities, kind) =>
      (entities || [])
        .filter((entity) => Number(entity.sceneCount || 0) > 0)
        .slice(0, entityGroups)
        .map((entity) => ({
          group: kind,
          name: entity.name,
          query: { [ENTITY_FILTERS[kind]]: entity.id },
        }));
    return [
      ...top(studios, 'studio'),
      ...top(performers, 'performer'),
      ...categories.slice(0, entityGroups),
    ];
  };

  const playlistSectionsOf = async (playlists) => {
    const chosen = (playlists?.items || []).slice(0, playlistGroups);
    const details = await mapLimited(chosen, CORE_READ_CONCURRENCY, (playlist) =>
      ownerJson(`/api/v1/playlists/${encodeURIComponent(playlist.id)}`)
    );
    const ids = details.map((detail) =>
      (detail?.items || [])
        .map((entry) => entry.sceneId)
        .filter(Boolean)
        .slice(0, groupSize)
    );
    const scenes = await browseScenes(ids.flat());
    const byId = new Map(scenes.map((scene) => [scene.id, scene]));
    return chosen.map((playlist, index) => ({
      key: 'group',
      group: 'playlist',
      name: playlist.name,
      items: showable(ids[index].filter((id) => byId.has(id)).map((id) => byId.get(id))),
    }));
  };

  return {
    // Whether the owner has personalization on (the recommendationMode setting is not off).
    personalizationOn,

    async home() {
      const sceneKeys = chosenVideo ? ['recent', 'latest'] : ['recent', 'latest', 'flat'];
      const [sceneSections, groupSections, favorites, ownerData] = await Promise.all([
        Promise.all(sceneKeys.map((key) => sceneList(key))),
        (async () => {
          const groups = await entityGroupsOf();
          return mapLimited(groups, CORE_READ_CONCURRENCY, async (group) => ({
            key: 'group',
            group: group.group,
            name: group.name,
            items: showable(
              (
                await quietly(() =>
                  catalog.listScenePage({
                    ...group.query,
                    ...(chosenVideo ? { video: chosenVideo } : {}),
                    limit: groupSize,
                  })
                )
              )?.items || []
            ),
          }));
        })(),
        owner ? ownerRail('favorites') : null,
        (async () => {
          if (!owner) return null;
          const on = await personalizationOn();
          const [continuing, history, playlists] = await Promise.all([
            on ? ownerRail('continue') : null,
            on ? ownerJson('/api/v1/history') : null,
            ownerJson('/api/v1/playlists'),
          ]);
          const historyIds = newestHistory(history)
            .map((entry) => entry.sceneId)
            .filter(Boolean);
          const [historyScenes, playlistSections] = await Promise.all([
            browseScenes(historyIds),
            playlists ? playlistSectionsOf(playlists) : [],
          ]);
          return {
            continuing,
            history,
            byId: new Map(historyScenes.map((scene) => [scene.id, scene])),
            playlists: playlistSections,
          };
        })(),
      ]);
      const sections = [...sceneSections];
      if (favorites) sections.push(favorites);
      if (ownerData?.continuing) sections.push(ownerData.continuing);
      if (ownerData?.history) sections.push(...historySections(ownerData.history, ownerData.byId));
      sections.push(...groupSections);
      if (ownerData?.playlists) sections.push(...ownerData.playlists);
      return sections.filter((section, index) => index === 0 || section.items.length > 0);
    },

    // A numbered page of a scene list or owner list, or null if unknown. History is one page.
    async listPage(key, page = 1) {
      if (SCENE_LISTS[key]) return sceneList(key, page);
      if (!owner) return null;
      if (key === 'favorites') return ownerRail('favorites', page);
      if (!['continue', 'history', 'mostplayed'].includes(key) || !(await personalizationOn())) {
        return null;
      }
      if (key === 'continue') return ownerRail('continue', page);
      if (page > 1) return { key, items: [] };
      const history = await ownerJson('/api/v1/history');
      if (!history) return null;
      const ids = newestHistory(history)
        .map((entry) => entry.sceneId)
        .filter(Boolean);
      const scenes = await browseScenes(ids);
      const [recent, mostPlayed] = historySections(
        history,
        new Map(scenes.map((scene) => [scene.id, scene]))
      );
      return key === 'history' ? recent : mostPlayed;
    },

    // Every scene of a studio, performer or tag, newest first, a numbered page at a time.
    async entityScenes(kind, entityId, name, page = 1) {
      const filter = ENTITY_FILTERS[kind];
      if (!filter) return null;
      const items = await scenePage(
        `${kind}:${entityId}|${chosenVideo}`,
        { [filter]: entityId, ...(chosenVideo ? { video: chosenVideo } : {}) },
        page
      );
      return { key: 'entity', name, ...shownPage(page), items: showable(items) };
    },

    // A numbered page of one of the owner's playlists, in its order; its title shows no page.
    async playlist(playlistId, name, page = 1) {
      const playlist = await ownerJson(`/api/v1/playlists/${encodeURIComponent(playlistId)}`);
      if (!playlist) return null;
      const sceneIds = (playlist.items || []).map((entry) => entry.sceneId).filter(Boolean);
      const start = (Math.max(1, page) - 1) * pageSize;
      const scenes = await browseScenes(sceneIds.slice(start, start + pageSize));
      return { key: 'playlist', name: name || playlist.name, items: showable(scenes) };
    },

    // Every scene, newest first, reading at most `limit`; a failed page keeps what was read.
    async allScenes({
      requireComplete = false,
      linksOnly = false,
      limit = HEADSET_ALL_SCENES_LIMIT,
      pageSize: size = HEADSET_ALL_SCENES_PAGE_SIZE,
    } = {}) {
      const cacheable =
        allScenesCache &&
        limit === HEADSET_ALL_SCENES_LIMIT &&
        size === HEADSET_ALL_SCENES_PAGE_SIZE;
      const key = linksOnly ? 'links:' + chosenVideo : chosenVideo;
      const cached = cacheable
        ? (allScenesCache.get(chosenVideo) ?? allScenesCache.get(key))
        : undefined;
      if (cached) return { key: 'all', items: showable(cached) };
      let complete = true;
      const items = [];
      const seen = new Set(['']);
      const ids = new Set();
      // The link index and metadata scan share a sort order and filter. Use
      // those page boundaries only as hints. The last response's nextCursor
      // always decides which page to consume, even during a library change.
      const boundariesKey = 'boundaries:' + chosenVideo;
      const hints = cacheable && !linksOnly ? allScenesCache.get(boundariesKey) : null;
      const read = (cursor) =>
        catalog.listScenePage({
          sort: 'created_at',
          ...(linksOnly ? { linksOnly: true } : {}),
          ...(chosenVideo ? { video: chosenVideo } : {}),
          limit: size,
          cursor,
        });
      let cursor = '';
      let ahead = [];
      while (items.length < limit) {
        let result;
        try {
          if (ahead[0]?.cursor !== cursor) {
            const at = hints?.indexOf(cursor) ?? -1;
            ahead =
              at < 0
                ? []
                : await Promise.all(
                    hints
                      .slice(at, at + SCAN_PAGE_CONCURRENCY)
                      .map(async (start) => ({ cursor: start, page: await read(start) }))
                  );
          }
          result = ahead.length ? ahead.shift().page : await read(cursor);
        } catch (error) {
          // A failed page ends the walk with the scenes already read.
          complete = false;
          logger?.warn?.('Headset All Scenes stopped at a failed page', {
            read: items.length,
            error: error?.message,
          });
          break;
        }
        if (!result) {
          complete = false;
          break;
        }
        const page = (result.items || [])
          .filter((item) => !ids.has(item.id))
          .slice(0, limit - items.length);
        for (const item of page) ids.add(item.id);
        items.push(...page);
        cursor = result.nextCursor || '';
        // A cursor Core already gave would loop; stop there.
        if (!cursor) break;
        if (seen.has(cursor) || page.length === 0) {
          complete = false;
          break;
        }
        seen.add(cursor);
      }
      if (!complete && requireComplete) throw new Error('Incomplete catalog');
      if (cacheable && complete) {
        allScenesCache.set(key, items);
        // The cursor after the last page at the safety cap isn't a page we read.
        if (linksOnly)
          allScenesCache.set(boundariesKey, [...seen].slice(0, Math.ceil(limit / size)));
      }
      return { key: 'all', items: showable(items) };
    },

    // The owner's favorite scene ids; empty without an owner or when Core cannot be read, or
    // null then with `unknownAsNull`.
    async favoriteIds({ unknownAsNull = false } = {}) {
      const ids = new Set();
      const unknown = unknownAsNull ? null : ids;
      if (!owner) return unknown;
      const libraryId = await quietly(() => catalog.getLibraryId());
      if (!libraryId) return unknown;
      let cursor = '';
      for (let page = 0; page < HEADSET_FAVORITE_MAX_PAGES; page += 1) {
        const result = await favoritesPage(libraryId, cursor);
        if (!result) return unknown;
        for (const entry of result.items || []) if (entry?.scene?.id) ids.add(entry.scene.id);
        cursor = result?.nextCursor || '';
        if (!cursor) break;
      }
      return ids;
    },

    // Whether the owner favorited one scene, reading only to the page that holds it; null when
    // Core cannot be read. Core has no single-scene favorite read.
    async isFavorite(sceneId) {
      if (!owner) return false;
      const libraryId = await quietly(() => catalog.getLibraryId());
      if (!libraryId) return null;
      let cursor = '';
      for (let page = 0; page < HEADSET_FAVORITE_MAX_PAGES; page += 1) {
        const result = await favoritesPage(libraryId, cursor);
        if (!result) return null;
        if ((result.items || []).some((entry) => entry?.scene?.id === sceneId)) return true;
        cursor = result.nextCursor || '';
        if (!cursor) return false;
      }
      return false;
    },

    // The owner's rating of one scene ({ rating }, null when unrated), or null when Core cannot
    // say: no owner, or user data without ratings. Ratings are not gated by personalization.
    async rating(sceneId) {
      if (!owner) return null;
      const libraryId = await quietly(() => catalog.getLibraryId());
      if (!libraryId) return null;
      const answer = await ownerJson(
        `/api/v1/libraries/${encodeURIComponent(libraryId)}/scenes/${encodeURIComponent(sceneId)}/rating`
      );
      return answer ? { rating: headsetRating(answer.rating) } : null;
    },

    // The owner's rated scenes as scene id → rating; empty without an owner or when Core cannot be read.
    async ratings({ unknownAsNull = false } = {}) {
      const rated = new Map();
      const unknown = unknownAsNull ? null : rated;
      if (!owner) return unknown;
      const libraryId = await quietly(() => catalog.getLibraryId());
      if (!libraryId) return unknown;
      let cursor = '';
      for (let page = 0; page < HEADSET_RATING_MAX_PAGES; page += 1) {
        const parameters = new URLSearchParams({ limit: String(HEADSET_RATING_PAGE_SIZE) });
        if (cursor) parameters.set('cursor', cursor);
        const result = await ownerJson(
          `/api/v1/libraries/${encodeURIComponent(libraryId)}/ratings?${parameters}`
        );
        if (!result) return unknown;
        for (const entry of result.items || []) {
          const value = headsetRating(entry?.rating);
          if (entry?.sceneId && value !== null) rated.set(entry.sceneId, value);
        }
        cursor = result?.nextCursor || '';
        if (!cursor) break;
      }
      return rated;
    },
  };
}
