import type { Scene } from '../../utils/recommendations';

export const EXCLUDED_ENTITY_TYPES = ['scenes', 'studios', 'performers', 'tags'] as const;

export type ExcludedEntityType = (typeof EXCLUDED_ENTITY_TYPES)[number];

/**
 * How many blocks of each type a catalog read takes (Core's bounds). An account can hold more:
 * from an earlier version, or from two browsers that synced. Then the first ones are sent.
 */
export const EXCLUDED_ENTITY_LIMITS: Record<ExcludedEntityType, number> = {
  scenes: 200,
  studios: 50,
  performers: 50,
  tags: 50,
};

export interface ExcludedEntity {
  id: string;
  name: string;
}

export type ExcludedEntities = Record<ExcludedEntityType, ExcludedEntity[]>;

export const DEFAULT_EXCLUDED_ENTITIES: ExcludedEntities = {
  scenes: [],
  studios: [],
  performers: [],
  tags: [],
};

/** The blocked IDs a catalog read takes, by its parameters. */
export interface SentExclusions {
  excludeSceneId?: string[];
  excludePerformerId?: string[];
  excludeStudioId?: string[];
  excludeTagId?: string[];
}

/** What a viewer blocked as catalog reads send it: the first ones of each type, and no empty list. */
export const sentExclusions = (excluded: Partial<ExcludedEntities> | undefined): SentExclusions => {
  const sent: SentExclusions = {};
  for (const [name, type] of [
    ['excludeSceneId', 'scenes'],
    ['excludePerformerId', 'performers'],
    ['excludeStudioId', 'studios'],
    ['excludeTagId', 'tags'],
  ] as const) {
    const list = excluded?.[type];
    if (list?.length)
      sent[name] = list.slice(0, EXCLUDED_ENTITY_LIMITS[type]).map((item) => item.id);
  }
  return sent;
};

type SceneWithEntities = Partial<Pick<Scene, 'id' | 'studio' | 'studios' | 'performers' | 'tags'>>;

const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null;

const normalizeEntity = (value: unknown): ExcludedEntity | null => {
  if (!isRecord(value) || typeof value.id !== 'string' || typeof value.name !== 'string') {
    return null;
  }

  const id = value.id.trim();
  const name = value.name.trim();
  return id && name ? { id, name } : null;
};

const normalizeEntityList = (value: unknown): ExcludedEntity[] => {
  if (!Array.isArray(value)) {
    return [];
  }

  const seen = new Set<string>();
  return value.reduce<ExcludedEntity[]>((entities, item) => {
    const entity = normalizeEntity(item);
    if (!entity || seen.has(entity.id)) {
      return entities;
    }

    seen.add(entity.id);
    entities.push(entity);
    return entities;
  }, []);
};

export const normalizeExcludedEntities = (value: unknown): ExcludedEntities => {
  const source = isRecord(value) ? value : {};

  return {
    scenes: normalizeEntityList(source.scenes),
    studios: normalizeEntityList(source.studios),
    performers: normalizeEntityList(source.performers),
    tags: normalizeEntityList(source.tags),
  };
};

export const addExcludedEntity = (
  current: ExcludedEntities,
  type: ExcludedEntityType,
  entity: ExcludedEntity
): ExcludedEntities => {
  const normalized = normalizeExcludedEntities(current);
  const nextEntity = normalizeEntity(entity);
  if (!nextEntity || normalized[type].some((item) => item.id === nextEntity.id)) {
    return normalized;
  }

  return {
    ...normalized,
    [type]: [...normalized[type], nextEntity],
  };
};

export const removeExcludedEntity = (
  current: ExcludedEntities,
  type: ExcludedEntityType,
  id: string
): ExcludedEntities => {
  const normalized = normalizeExcludedEntities(current);

  return {
    ...normalized,
    [type]: normalized[type].filter((entity) => entity.id !== id),
  };
};

export const sceneMatchesExcludedEntities = (
  scene: SceneWithEntities,
  excludedEntities: ExcludedEntities
): boolean => {
  const excludedScenes = new Set(excludedEntities.scenes.map((entity) => entity.id));
  const excludedStudios = new Set(excludedEntities.studios.map((entity) => entity.id));
  const excludedPerformers = new Set(excludedEntities.performers.map((entity) => entity.id));
  const excludedTags = new Set(excludedEntities.tags.map((entity) => entity.id));

  if (scene.id && excludedScenes.has(scene.id)) {
    return true;
  }

  if (
    (scene.studios ?? (scene.studio ? [scene.studio] : [])).some((studio) =>
      excludedStudios.has(studio.id)
    )
  ) {
    return true;
  }

  if (scene.performers?.some((performer) => excludedPerformers.has(performer.id))) {
    return true;
  }

  return Boolean(scene.tags?.some((tag) => excludedTags.has(tag.id)));
};

export const filterScenesByExcludedEntities = <TScene extends SceneWithEntities>(
  scenes: TScene[],
  excludedEntities: ExcludedEntities
): TScene[] => {
  const normalized = normalizeExcludedEntities(excludedEntities);
  if (
    normalized.scenes.length === 0 &&
    normalized.studios.length === 0 &&
    normalized.performers.length === 0 &&
    normalized.tags.length === 0
  ) {
    return scenes;
  }

  return scenes.filter((scene) => !sceneMatchesExcludedEntities(scene, normalized));
};
