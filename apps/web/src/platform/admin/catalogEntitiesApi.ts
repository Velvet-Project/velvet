import {
  createCatalogEntity as sdkCreateCatalogEntity,
  deleteCatalogEntity as sdkDeleteCatalogEntity,
  getCatalogEntity as sdkGetCatalogEntity,
  getCatalogEntityById as sdkGetCatalogEntityById,
  listCatalogEntities as sdkListCatalogEntities,
  listCatalogEntityDirectory as sdkListCatalogEntityDirectory,
  listCatalogEntityDirectorySummary as sdkListCatalogEntityDirectorySummary,
  listCatalogEntityDirectoryLetters as sdkListCatalogEntityDirectoryLetters,
  listCatalogEntityMerges as sdkListCatalogEntityMerges,
  listCatalogEntitySplits as sdkListCatalogEntitySplits,
  mergeCatalogEntity as sdkMergeCatalogEntity,
  resolveCatalogEntityAlias as sdkResolveCatalogEntityAlias,
  unmergeCatalogEntity as sdkUnmergeCatalogEntity,
  unsplitCatalogEntity as sdkUnsplitCatalogEntity,
  updateCatalogEntity as sdkUpdateCatalogEntity,
  type CatalogEntity,
  type CatalogEntityDirectoryKind,
  type CatalogEntityGraph,
  type CatalogEntityKind,
  type CatalogEntityMerge,
  type CatalogEntitySplit,
  type CatalogEntityPage,
  type CatalogEntitySummary,
  type CreateCatalogEntityRequest,
  type UpdateCatalogEntityRequest,
} from '../velvet/generated';
import { callVelvetSdk, compatibleVelvetSignal, VelvetSdkError } from '../velvet/sdkTransport';
export type {
  CatalogEntity,
  CatalogEntitySummary,
  CatalogEntityGraph,
  CatalogEntityKind,
  CatalogEntityPage,
  CreateCatalogEntityRequest as CreateCatalogEntityInput,
  SceneMarker,
} from '../velvet/generated';

/** Administrator-only provider-match filter: `unorganized` entities have no provider match. */
export type CatalogEntityOrganization = 'organized' | 'unorganized';

export interface CatalogEntityDirectoryFilters {
  video?: 'vr' | 'flat';
  gender?: string[];
  country?: string[];
  ethnicity?: string[];
  eyeColor?: string[];
  hairColor?: string[];
  activeOnly?: boolean;
  organization?: CatalogEntityOrganization;
  sort?: 'name' | 'created_at' | 'sceneCount' | 'birth_date' | 'random';
  direction?: 'asc' | 'desc';
  /** Content category (performers only); Core drops the performers it hides by gender. */
  category?: 'straight' | 'gay' | 'trans';
  /** Keep only the first 1-500 entities of the sorted, filtered directory. */
  limit?: number;
  /** Studios only: top-level studios or subsidiaries. */
  parent?: 'top' | 'subsidiary';
  /** What the viewer blocked, at most 50. */
  excludeEntityId?: string[];
}

export const listCatalogEntities = async (
  libraryId: string,
  kind: CatalogEntityKind,
  cursor?: string | null,
  signal?: AbortSignal,
  limit = 50,
  query?: string,
  filters: { organization?: CatalogEntityOrganization } = {}
): Promise<CatalogEntityPage> =>
  callVelvetSdk(() =>
    sdkListCatalogEntities({
      path: { libraryId },
      query: {
        kind,
        limit,
        ...(cursor ? { cursor } : {}),
        ...(query ? { q: query } : {}),
        ...(filters.organization ? { organization: filters.organization } : {}),
      },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

export interface CatalogEntitySummaryQuery extends CatalogEntityDirectoryFilters {
  /** 1-500 rows per page; omitted only by a read that needs every row's name. */
  limit?: number;
  /** Name contains this text, ignoring case (pickers). */
  q?: string;
  /** The previous page's nextCursor. */
  cursor?: string;
}

/** One page of summary rows and the cursor to the next, if any. */
export interface CatalogEntitySummaryPage {
  items: CatalogEntitySummary[];
  total: number;
  nextCursor?: string;
  /** Core is still sorting the library into content categories; the page can be short. */
  contentCategoriesPending?: boolean;
}

/**
 * One page of the directory as summary rows (id, name, sceneCount, artworkUrl), for browse
 * tiles and pickers. Core caches every page and answers with an ETag and
 * `private, no-cache`, so the browser revalidates instead of downloading an unchanged page.
 */
export const listCatalogEntityDirectorySummary = async (
  libraryId: string,
  kind: CatalogEntityDirectoryKind,
  signal: AbortSignal | undefined,
  query: CatalogEntitySummaryQuery,
  /** A background read (a prefetch) asks the browser for low fetch priority. */
  init: { priority?: RequestPriority } = {}
): Promise<CatalogEntitySummaryPage> => {
  const { q, cursor, ...filters } = query;
  const trimmed = q?.trim();
  return callVelvetSdk(() =>
    sdkListCatalogEntityDirectorySummary({
      path: { libraryId },
      query: {
        kind,
        ...filters,
        ...(trimmed ? { q: trimmed } : {}),
        ...(cursor ? { cursor } : {}),
      },
      signal: compatibleVelvetSignal(signal),
      ...(init.priority ? { priority: init.priority } : {}),
      throwOnError: true,
    })
  ).then((value) => ({
    items: value.items,
    total: value.total,
    ...(value.nextCursor ? { nextCursor: value.nextCursor } : {}),
    ...(value.contentCategoriesPending ? { contentCategoriesPending: true } : {}),
  }));
};

/** One page of the directory in full rows (description, parent), for the A-Z browse. */
export const listCatalogEntityDirectoryFullPage = async (
  libraryId: string,
  kind: CatalogEntityDirectoryKind,
  signal: AbortSignal | undefined,
  query: CatalogEntitySummaryQuery
): Promise<{
  items: CatalogEntity[];
  total: number;
  nextCursor?: string;
  contentCategoriesPending?: boolean;
}> => {
  const { q, cursor, ...filters } = query;
  const trimmed = q?.trim();
  return callVelvetSdk(() =>
    sdkListCatalogEntityDirectory({
      path: { libraryId },
      query: {
        kind,
        ...filters,
        ...(trimmed ? { q: trimmed } : {}),
        ...(cursor ? { cursor } : {}),
      },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  ).then((value) => ({
    items: value.items,
    total: value.total,
    ...(value.nextCursor ? { nextCursor: value.nextCursor } : {}),
    contentCategoriesPending: value.contentCategoriesPending,
  }));
};

/**
 * Where each letter starts in the directory read by name with these filters, as a cursor for
 * listCatalogEntityDirectoryFullPage or the summary pages.
 */
export const listCatalogEntityDirectoryLetters = async (
  libraryId: string,
  kind: CatalogEntityDirectoryKind,
  signal: AbortSignal | undefined,
  query: Omit<CatalogEntityDirectoryFilters, 'limit' | 'sort'> & { q?: string }
): Promise<Array<{ letter: string; cursor?: string }>> => {
  const { q, ...filters } = query;
  const trimmed = q?.trim();
  return callVelvetSdk(() =>
    sdkListCatalogEntityDirectoryLetters({
      path: { libraryId },
      query: { kind, ...filters, ...(trimmed ? { q: trimmed } : {}) },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  ).then((value) => value.letters);
};

export const createCatalogEntity = async (
  libraryId: string,
  input: CreateCatalogEntityRequest
): Promise<CatalogEntity> =>
  callVelvetSdk(() =>
    sdkCreateCatalogEntity({ path: { libraryId }, body: input, throwOnError: true })
  );

/** Its scenes stay empty unless asked for: listing them reads all of a popular entity's scenes. */
export const getCatalogEntity = async (
  libraryId: string,
  entityId: string,
  signal?: AbortSignal,
  includeScenes = false
): Promise<CatalogEntityGraph> =>
  callVelvetSdk(() =>
    sdkGetCatalogEntity({
      path: { libraryId, entityId },
      query: includeScenes ? undefined : { includeScenes },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

/** Canonical share links resolve their owning library on the server. Answers without scenes. */
export const getCatalogEntityById = (
  entityId: string,
  signal?: AbortSignal
): Promise<CatalogEntityGraph> =>
  callVelvetSdk(() =>
    sdkGetCatalogEntityById({
      path: { entityId },
      query: { includeScenes: false },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

export const resolveCatalogEntityAlias = async (
  libraryId: string,
  namespace: string,
  externalId: string,
  signal?: AbortSignal
): Promise<string> =>
  (
    await callVelvetSdk(() =>
      sdkResolveCatalogEntityAlias({
        path: { libraryId },
        query: { namespace, externalId },
        signal: compatibleVelvetSignal(signal),
        throwOnError: true,
      })
    )
  ).entityId;

export const updateCatalogEntity = async (
  libraryId: string,
  entityId: string,
  input: UpdateCatalogEntityRequest
): Promise<CatalogEntity> =>
  callVelvetSdk(() =>
    sdkUpdateCatalogEntity({ path: { libraryId, entityId }, body: input, throwOnError: true })
  );

export const deleteCatalogEntity = async (libraryId: string, entityId: string): Promise<void> => {
  await callVelvetSdk(() =>
    sdkDeleteCatalogEntity({ path: { libraryId, entityId }, throwOnError: true })
  );
};

export type CatalogEntityMergeEvent = CatalogEntityMerge;

export const listCatalogEntityMerges = async (
  libraryId: string,
  entityId: string,
  signal?: AbortSignal
): Promise<CatalogEntityMergeEvent[]> =>
  (
    await callVelvetSdk(() =>
      sdkListCatalogEntityMerges({
        path: { libraryId, entityId },
        signal: compatibleVelvetSignal(signal),
        throwOnError: true,
      })
    )
  ).items;

export type CatalogEntitySplitEvent = CatalogEntitySplit;

/** A performer's recorded splits, newest first. */
export const listCatalogEntitySplits = async (
  libraryId: string,
  entityId: string,
  signal?: AbortSignal
): Promise<CatalogEntitySplitEvent[]> =>
  (
    await callVelvetSdk(() =>
      sdkListCatalogEntitySplits({
        path: { libraryId, entityId },
        signal: compatibleVelvetSignal(signal),
        throwOnError: true,
      })
    )
  ).items;

/** Undoes a split: the performer it made is merged back into entityId, the one that kept the record. */
/**
 * Undoes a split from the page of either of its performers (or of one a merge put it in), and
 * returns the performer that page shows now: the page's own, or the one the unsplit merged it into.
 */
export const unsplitCatalogEntity = async (
  libraryId: string,
  entityId: string,
  splitId: string
): Promise<string> => {
  const graph: CatalogEntityGraph = await callVelvetSdk(() =>
    sdkUnsplitCatalogEntity({ path: { libraryId, entityId, splitId }, throwOnError: true })
  );
  return graph.entity.id;
};

export const unmergeCatalogEntity = async (libraryId: string, entityId: string): Promise<void> => {
  await callVelvetSdk(() =>
    sdkUnmergeCatalogEntity({ path: { libraryId, entityId }, throwOnError: true })
  );
};

/** A StashDB performer a refused merge would combine. */
export type StashDBPerson = { externalId: string; name: string };

/**
 * Checks a merge without changing anything. It resolves with the StashDB performers the merge
 * would combine when StashDB lists them as different performers (the merge is then refused), or
 * an empty list when the merge may go ahead; other failures reject.
 */
export const checkCatalogEntityMerge = async (
  libraryId: string,
  destinationId: string,
  sourceId: string,
  signal?: AbortSignal
): Promise<StashDBPerson[]> => {
  try {
    await callVelvetSdk(() =>
      sdkMergeCatalogEntity({
        path: { libraryId, entityId: destinationId },
        body: { sourceId, reason: 'manual identity merge', dryRun: true },
        signal: compatibleVelvetSignal(signal),
        throwOnError: true,
      })
    );
    return [];
  } catch (error) {
    if (error instanceof VelvetSdkError && error.code === 'performer_stashdb_identity_conflict') {
      const people = (error.details as { stashdbPeople?: StashDBPerson[] } | undefined)
        ?.stashdbPeople;
      return people && people.length > 0 ? people : [{ externalId: '', name: '' }];
    }
    throw error;
  }
};

export const mergeCatalogEntities = async (
  libraryId: string,
  destinationId: string,
  sourceId: string
): Promise<void> => {
  await callVelvetSdk(() =>
    sdkMergeCatalogEntity({
      path: { libraryId, entityId: destinationId },
      body: { sourceId, reason: 'manual identity merge' },
      throwOnError: true,
    })
  );
};
