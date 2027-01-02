import { isCanonicalSceneId } from './canonicalSceneQueries';
import {
  getCanonicalScene,
  listCanonicalScenes,
  listSceneRelationships,
  resolveCanonicalSceneAlias,
  type CanonicalScene,
  type CanonicalSceneListItem,
  type CanonicalSceneListOptions,
  type CanonicalScenePage,
  type CatalogEntity,
} from './canonicalScenesSdk';
import {
  getCatalogEntity,
  listCatalogEntities,
  type CatalogEntityKind,
  listCatalogEntityDirectoryFullPage,
  listCatalogEntityDirectorySummary,
  type CatalogEntitySummary,
} from '../admin/catalogEntitiesApi';
import { getDefaultLibraryId } from './librarySelection';
import type { SentExclusions } from '../settings/entityExclusions';

export interface CatalogEntityView {
  id: string;
  name: string;
  description: string;
  sceneCount: number;
  birthdate?: string;
  country?: string;
  gender?: string;
  artworkUrl?: string;
  /** Temporary view alias for legacy presentation components; value is always an authorized Velvet URL. */
  image_path?: string;
}

export interface CatalogSceneView {
  id: string;
  libraryId?: string;
  title: string;
  description?: string;
  createdAt: string;
  updatedAt: string;
  studio?: { id: string; name: string };
  performers: Array<{ id: string; name: string; artworkUrl?: string }>;
  tags: Array<{ id: string; name: string }>;
  durationSeconds: number;
  width: number;
  height: number;
  artworkUrl: string;
  artworkState?: CanonicalScene['artworkState'];
  /** The backup still while the server holds the cover; never in artworkUrl. */
  artworkWaiting?: { backupUrl: string };
  previewState?: 'missing' | 'pending' | 'running' | 'ready' | 'failed' | 'stale';
  previewUrl?: string;
  isVr: boolean;
  interactive: boolean;
  videoCodec?: string;
  audioCodec?: string;
  bitrate?: number;
  frameRate?: string;
}

export interface CatalogSceneViewPage {
  total: number;
  nextCursor: string | null;
  scenes: CatalogSceneView[];
}

// Reads through library selection's shared list, so a deleted library stops being the default.
export const getDefaultVelvetLibraryId = (signal?: AbortSignal): Promise<string> =>
  getDefaultLibraryId(signal);

const firstRendition = (scene: CanonicalScene) =>
  scene.editions[0]?.presentations[0]?.renditions[0];

const toEntityView = (entity: CatalogEntity): CatalogEntityView => {
  const artworkUrl = entity.artworkState === 'ready' ? entity.artworkUrl : undefined;
  return {
    id: entity.id,
    name: entity.name,
    description: entity.description,
    sceneCount: entity.sceneCount,
    artworkUrl,
    image_path: artworkUrl,
  };
};

export const toSceneView = (scene: CanonicalScenePage['items'][number]): CatalogSceneView => ({
  id: scene.id,
  libraryId: scene.libraryId,
  title: scene.title,
  description: scene.description,
  createdAt: scene.createdAt,
  updatedAt: scene.updatedAt,
  studio: scene.studios[0],
  performers: scene.performers,
  tags: scene.tags,
  durationSeconds: scene.durationMs / 1000,
  width: scene.width,
  height: scene.height,
  artworkState: scene.artworkState,
  artworkUrl: scene.artworkState === 'ready' ? scene.artworkUrl : '',
  artworkWaiting: scene.artworkWaiting,
  previewState: scene.previewState,
  previewUrl: scene.previewUrl,
  isVr: scene.isVr,
  interactive: scene.interactive,
});

/** One server page of a library's scenes; filters such as performerId run on the server. */
export const listLibrarySceneViews = async (
  libraryId: string,
  cursor: string | null | undefined,
  signal?: AbortSignal,
  options: CanonicalSceneListOptions & { query?: string } = {}
): Promise<CatalogSceneViewPage> => {
  const { query, ...listOptions } = options;
  const page = await listCanonicalScenes(libraryId, cursor, query, signal, listOptions);
  return { total: page.total, nextCursor: page.nextCursor, scenes: page.items.map(toSceneView) };
};

export const listSceneViews = async (
  cursor?: string | null,
  query?: string,
  signal?: AbortSignal,
  limit = 100,
  options: CanonicalSceneListOptions = {}
): Promise<CatalogSceneViewPage> => {
  const libraryId = await getDefaultVelvetLibraryId(signal);
  return listLibrarySceneViews(libraryId, cursor, signal, { ...options, limit, query });
};

export interface EntityScenePage {
  total: number;
  nextCursor: string | null;
  prevCursor: string | null;
  scenes: CanonicalSceneListItem[];
}

export const listEntitySceneViews = async (
  libraryId: string,
  kind: Extract<CatalogEntityKind, 'performer' | 'studio'>,
  entityId: string,
  cursor?: string | null,
  signal?: AbortSignal,
  limit = 40,
  video?: 'vr' | 'flat',
  contentType?: 'film' | 'scene',
  orientation?: 'portrait',
  /** What the viewer blocked. */
  blocks: SentExclusions = {}
): Promise<EntityScenePage> => {
  const page = await listCanonicalScenes(libraryId, cursor, undefined, signal, {
    limit,
    sort: 'created_at',
    direction: 'desc',
    ...(video ? { video } : {}),
    ...(contentType ? { contentType } : {}),
    ...(orientation ? { orientation } : {}),
    ...blocks,
    ...(kind === 'performer' ? { performerId: [entityId] } : { studioId: [entityId] }),
  });
  return {
    total: page.total,
    nextCursor: page.nextCursor,
    prevCursor: page.prevCursor ?? null,
    scenes: page.items,
  };
};

export type EntityViewSort = 'name' | 'created_at' | 'scene_count';

// Core's directory sort for each view sort, and the largest page it returns.
const DIRECTORY_SORT = {
  name: 'name',
  created_at: 'created_at',
  scene_count: 'sceneCount',
} as const satisfies Record<EntityViewSort, string>;
const MAX_DIRECTORY_PAGE = 500;

const toSummaryView = (entity: CatalogEntitySummary): CatalogEntityView => {
  const artworkUrl = entity.artworkUrl || undefined;
  return {
    id: entity.id,
    name: entity.name,
    description: '',
    sceneCount: entity.sceneCount,
    artworkUrl,
    image_path: artworkUrl,
  };
};

/**
 * One page of a directory. Performers and studios read summary rows from Core a page at a time:
 * Core sorts, filters, searches (query) and pages with an opaque cursor, and caches every page
 * behind an ETag, so browse never downloads the whole directory. Name sorts ascending
 * by default, the others newest or largest first.
 */
export const listEntityViews = async (
  kind: CatalogEntityKind,
  cursor?: string | null,
  signal?: AbortSignal,
  limit = 50,
  query?: string,
  sort: EntityViewSort = 'name',
  options: {
    libraryId?: string;
    direction?: 'asc' | 'desc';
    video?: 'vr' | 'flat';
    /** Content category for performers; Core drops the performers it hides by gender. */
    category?: 'straight' | 'gay' | 'trans';
    /** What the viewer blocked of this kind, at most 50. */
    excludeEntityId?: string[];
    /** Fetch priority, low for a background read (a prefetch). */
    priority?: RequestPriority;
  } = {}
) => {
  const libraryId = options.libraryId || (await getDefaultVelvetLibraryId(signal));
  if (kind === 'performer' || kind === 'studio' || kind === 'tag') {
    const request = {
      ...(kind === 'performer' && options.category ? { category: options.category } : {}),
      ...(options.video ? { video: options.video } : {}),
      ...(options.excludeEntityId ? { excludeEntityId: options.excludeEntityId } : {}),
      sort: DIRECTORY_SORT[sort],
      direction: options.direction ?? (sort === 'name' ? ('asc' as const) : ('desc' as const)),
      limit: Math.min(Math.max(1, limit), MAX_DIRECTORY_PAGE),
      ...(query?.trim() ? { q: query.trim() } : {}),
      ...(cursor ? { cursor } : {}),
    };
    if (kind === 'tag') {
      // Tags are shown with their description, which summary rows leave out.
      const page = await listCatalogEntityDirectoryFullPage(libraryId, kind, signal, request);
      return {
        total: page.total,
        nextCursor: page.nextCursor ?? null,
        entities: page.items.map(toEntityView),
      };
    }
    const page = await listCatalogEntityDirectorySummary(
      libraryId,
      kind,
      signal,
      request,
      options.priority ? { priority: options.priority } : {}
    );
    return {
      total: page.total,
      nextCursor: page.nextCursor ?? null,
      entities: page.items.map(toSummaryView),
      contentCategoriesPending: page.contentCategoriesPending === true,
    };
  }
  const page = await listCatalogEntities(libraryId, kind, cursor, signal, limit, query);
  return { total: page.total, nextCursor: page.nextCursor, entities: page.items.map(toEntityView) };
};

export const getEntityView = async (
  entityId: string,
  signal?: AbortSignal
): Promise<CatalogEntityView & { scenes: Array<{ id: string; title: string }> }> => {
  const libraryId = await getDefaultVelvetLibraryId(signal);
  const graph = await getCatalogEntity(libraryId, entityId, signal, true);
  const claim = (field: string): string | undefined => {
    const candidates = graph.metadataClaims
      .filter(
        (item) =>
          item.field === field && item.status !== 'expired' && typeof item.value === 'string'
      )
      .sort(
        (left, right) =>
          right.authority - left.authority ||
          right.confidence - left.confidence ||
          right.observedAt.localeCompare(left.observedAt)
      );
    return candidates[0]?.value as string | undefined;
  };
  return {
    ...toEntityView(graph.entity),
    sceneCount: graph.sceneCount,
    birthdate: claim('birthdate'),
    country: claim('country'),
    gender: claim('gender'),
    scenes: graph.scenes,
  };
};

export const getSceneView = async (
  sceneId: string,
  signal?: AbortSignal
): Promise<CatalogSceneView> => {
  const canonicalSceneId = isCanonicalSceneId(sceneId)
    ? sceneId
    : await resolveCanonicalSceneAlias('stash', sceneId, signal);
  const [scene, performers, studios, tags] = await Promise.all([
    getCanonicalScene(canonicalSceneId, signal),
    listSceneRelationships(canonicalSceneId, 'performer', signal),
    listSceneRelationships(canonicalSceneId, 'studio', signal),
    listSceneRelationships(canonicalSceneId, 'tag', signal),
  ]);
  return toCanonicalSceneView(scene, performers, studios, tags);
};

/** A scene's view from its canonical scene and relationships. */
export const toCanonicalSceneView = (
  scene: CanonicalScene,
  performers: CatalogEntity[],
  studios: CatalogEntity[],
  tags: CatalogEntity[]
): CatalogSceneView => {
  const rendition = firstRendition(scene);
  const presentation = scene.editions[0]?.presentations[0];
  return {
    id: scene.id,
    libraryId: scene.library.id,
    title: scene.title,
    description: scene.description,
    createdAt: scene.createdAt,
    updatedAt: scene.updatedAt,
    studio: studios[0] ? { id: studios[0].id, name: studios[0].name } : undefined,
    performers: performers.map(({ id, name }) => ({ id, name })),
    tags: tags.map(({ id, name }) => ({ id, name })),
    durationSeconds: (rendition?.durationMs ?? 0) / 1000,
    width: rendition?.width ?? 0,
    height: rendition?.height ?? 0,
    artworkState: scene.artworkState,
    artworkUrl: scene.artworkState === 'ready' ? scene.artworkUrl : '',
    artworkWaiting: scene.artworkWaiting,
    isVr: Boolean(
      presentation &&
      (!['', 'flat', 'rectilinear', '2d'].includes(presentation.projection.toLowerCase()) ||
        !['', 'mono', 'none', '2d'].includes(presentation.stereoLayout.toLowerCase()))
    ),
    interactive: Boolean(rendition?.timedActions.some((track) => track.enabled)),
    videoCodec: rendition?.videoCodec,
    audioCodec: rendition?.audioCodec,
    bitrate: rendition?.bitrate,
    frameRate: rendition?.frameRate,
  };
};
