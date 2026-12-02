/**
 * The DeoVR library: named groups ("scenes") of DeoVR's short entries.
 *
 * DeoVR documents only one kind of list entry: a video whose `video_url` returns that video's
 * JSON. It documents no paging, no "next" link and no list that opens another list. So every
 * group here holds videos only, and the library is flat: the scene lists, the owner's lists, and a
 * bounded set of studio, performer, category and playlist groups, each its own tab.
 *
 * The rest of the library is reached the way DeoVR documents for any selection: its own URL,
 * opened from a `deovr://<url>` deep link or typed into DeoVR's browser. Each list has numbered
 * pages, `/deovr/browse/<list>/<page>`, `/deovr/studio/<id>/<page>` and so on; see
 * docs/deovr-api-reference.md.
 *
 * DeoVR is a VR player, so its main lists hold VR scenes and flat scenes have a "2D" tab. A
 * `?video=vr|flat` choice narrows every list to that type instead.
 *
 * Personal groups come from the player owner's user data through Core (`owner.json`), read with
 * the player credential: Favorites and Playlists whenever Core holds user data, and the
 * history-based Continue Watching, Recently Watched and Most Played only while the owner's
 * personalization is on (the `preferences` setting `recommendationMode` is not `off`).
 */
import {
  HEADSET_ENTITY_GROUPS,
  HEADSET_GROUP_SIZE,
  HEADSET_HISTORY_LIMIT,
  HEADSET_MAX_PAGE,
  HEADSET_PAGE_SIZE,
  HEADSET_PLAYLIST_GROUPS,
  createHeadsetLibrary,
  createHeadsetPageCursors,
} from './headset-library.js';
import { toDeoVRLazyEntry } from './deovr-transform.js';
import { headsetSectionName } from './headset-section-names.js';

export const DEOVR_PAGE_SIZE = HEADSET_PAGE_SIZE;
export const DEOVR_GROUP_SIZE = HEADSET_GROUP_SIZE;
export const DEOVR_ENTITY_GROUPS = HEADSET_ENTITY_GROUPS;
export const DEOVR_PLAYLIST_GROUPS = HEADSET_PLAYLIST_GROUPS;
export const DEOVR_MAX_PAGE = HEADSET_MAX_PAGE;
export const DEOVR_HISTORY_LIMIT = HEADSET_HISTORY_LIMIT;
export const createDeoVRPageCursors = createHeadsetPageCursors;

/** DeoVR's tab name for a headset section, exactly as DeoVR has always shown it. */
export const deovrSectionName = headsetSectionName;

export function createDeoVRLibrary({
  catalog,
  owner = null,
  access,
  baseUrl = '',
  video = '',
  cursors = createDeoVRPageCursors(),
  pageSize = DEOVR_PAGE_SIZE,
  groupSize = DEOVR_GROUP_SIZE,
  entityGroups = DEOVR_ENTITY_GROUPS,
  playlistGroups = DEOVR_PLAYLIST_GROUPS,
}) {
  const base = String(baseUrl || '').replace(/\/$/, '');
  const library = createHeadsetLibrary({
    catalog,
    owner,
    video,
    cursors,
    pageSize,
    groupSize,
    entityGroups,
    playlistGroups,
  });
  const tab = (section) =>
    section && {
      name: deovrSectionName(section),
      list: section.items.map((item) => toDeoVRLazyEntry(item, { access, baseUrl: base })),
    };
  return {
    home: async () => (await library.home()).map(tab),
    listPage: async (key, page = 1) => tab(await library.listPage(key, page)),
    entityScenes: async (kind, entityId, name, page = 1) =>
      tab(await library.entityScenes(kind, entityId, name, page)),
    playlist: async (playlistId, name, page = 1) =>
      tab(await library.playlist(playlistId, name, page)),
  };
}
