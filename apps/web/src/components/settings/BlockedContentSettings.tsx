import React, { useEffect, useState } from 'react';
import { XMarkIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';

import { useSettings } from '../../app/context/SettingsProvider';
import {
  EXCLUDED_ENTITY_LIMITS,
  type ExcludedEntity,
  type ExcludedEntityType,
} from '../../platform/settings/entityExclusions';
import { searchVelvetCatalog, type DiscoveryKind } from '../../platform/velvet/catalogDiscoverySdk';
import { getDefaultVelvetLibraryId } from '../../platform/velvet/catalogViewModels';
import BlockLimitNote from '../BlockLimitNote';
import { SettingsRow } from './SettingsControls';

type BlockedSearchType = 'scenes' | 'performers' | 'tags';

const BLOCKED_SEARCH_TYPES: BlockedSearchType[] = ['scenes', 'performers', 'tags'];

interface BlockedSearchResult {
  id: string;
  name: string;
}

interface BlockedSearchRequest {
  excludedIds: Set<string>;
  query: string;
}

const createExcludedIdsKey = (entities: ExcludedEntity[]): string =>
  JSON.stringify(entities.map((entity) => entity.id));

const parseExcludedIdsKey = (key: string): Set<string> => new Set(JSON.parse(key) as string[]);

const getBlockedSearchCopy = (type: BlockedSearchType) => {
  switch (type) {
    case 'scenes':
      return {
        inputLabel: t`Block scenes`,
        placeholder: t`Search scenes...`,
        addLabel: (name: string) => t`Block scene ${name}`,
      };
    case 'performers':
      return {
        inputLabel: t`Block performers`,
        placeholder: t`Search performers...`,
        addLabel: (name: string) => t`Block performer ${name}`,
      };
    case 'tags':
      return {
        inputLabel: t`Block tags`,
        placeholder: t`Search tags...`,
        addLabel: (name: string) => t`Block tag ${name}`,
      };
  }
};

const getRemoveBlockedLabel = (type: ExcludedEntityType, name: string): string => {
  switch (type) {
    case 'scenes':
      return t`Remove blocked scene ${name}`;
    case 'studios':
      return t`Remove blocked studio ${name}`;
    case 'performers':
      return t`Remove blocked performer ${name}`;
    default:
      return t`Remove blocked tag ${name}`;
  }
};

/** Search and block scenes, performers and tags; list and unblock what is blocked. */
const BlockedContentSettings: React.FC = () => {
  const { excludedEntities, addExcludedEntity, removeExcludedEntity } = useSettings();
  const [blockedQueries, setBlockedQueries] = useState<Record<BlockedSearchType, string>>({
    scenes: '',
    performers: '',
    tags: '',
  });
  const [blockedResults, setBlockedResults] = useState<
    Record<BlockedSearchType, BlockedSearchResult[]>
  >({
    scenes: [],
    performers: [],
    tags: [],
  });
  const [blockedLoading, setBlockedLoading] = useState<Record<BlockedSearchType, boolean>>({
    scenes: false,
    performers: false,
    tags: false,
  });

  const excludedScenes = excludedEntities.scenes ?? [];
  const excludedStudios = excludedEntities.studios ?? [];
  const excludedPerformers = excludedEntities.performers ?? [];
  const excludedTags = excludedEntities.tags ?? [];
  const blockedSceneIdsKey = createExcludedIdsKey(excludedScenes);
  const blockedPerformerIdsKey = createExcludedIdsKey(excludedPerformers);
  const blockedTagIdsKey = createExcludedIdsKey(excludedTags);
  const hiddenEntityGroups: Array<{
    type: ExcludedEntityType;
    label: string;
    entities: ExcludedEntity[];
  }> = [
    { type: 'scenes', label: t`Scenes`, entities: excludedScenes },
    { type: 'studios', label: t`Studios`, entities: excludedStudios },
    { type: 'performers', label: t`Performers`, entities: excludedPerformers },
    { type: 'tags', label: t`Tags`, entities: excludedTags },
  ];
  const limitNote = ({ type, label, entities }: (typeof hiddenEntityGroups)[number]) => (
    <BlockLimitNote key={type} type={type} label={label} blocked={entities} />
  );
  const hasHiddenContent = hiddenEntityGroups.some((group) => group.entities.length > 0);

  useEffect(() => {
    let isStale = false;
    const blockedSearchRequests: Record<BlockedSearchType, BlockedSearchRequest> = {
      scenes: {
        query: blockedQueries.scenes,
        excludedIds: parseExcludedIdsKey(blockedSceneIdsKey),
      },
      performers: {
        query: blockedQueries.performers,
        excludedIds: parseExcludedIdsKey(blockedPerformerIdsKey),
      },
      tags: {
        query: blockedQueries.tags,
        excludedIds: parseExcludedIdsKey(blockedTagIdsKey),
      },
    };

    const updateSearch = async (
      type: BlockedSearchType,
      { query, excludedIds }: BlockedSearchRequest
    ) => {
      const trimmed = query.trim();
      if (trimmed.length < 2) {
        if (!isStale) {
          setBlockedResults((current) => ({ ...current, [type]: [] }));
          setBlockedLoading((current) => ({ ...current, [type]: false }));
        }
        return;
      }

      setBlockedLoading((current) => ({ ...current, [type]: true }));

      try {
        const libraryId = await getDefaultVelvetLibraryId();
        const kind: DiscoveryKind =
          type === 'scenes' ? 'scene' : type === 'performers' ? 'performer' : 'tag';
        const data = await searchVelvetCatalog(libraryId, {
          query: trimmed,
          kinds: [kind],
          sort: 'name',
          direction: 'asc',
        });
        if (isStale) return;
        setBlockedResults((current) => ({
          ...current,
          [type]: data.items
            .filter((item) => !excludedIds.has(item.id))
            .slice(0, 5)
            .map((item) => ({ id: item.id, name: item.title })),
        }));
      } catch (error) {
        if (!isStale) {
          console.error(`Failed to search blocked ${type}:`, error);
          setBlockedResults((current) => ({ ...current, [type]: [] }));
        }
      } finally {
        if (!isStale) {
          setBlockedLoading((current) => ({ ...current, [type]: false }));
        }
      }
    };

    void Promise.all(
      BLOCKED_SEARCH_TYPES.map((type) => updateSearch(type, blockedSearchRequests[type]))
    );

    return () => {
      isStale = true;
    };
  }, [
    blockedQueries.scenes,
    blockedQueries.performers,
    blockedQueries.tags,
    blockedSceneIdsKey,
    blockedPerformerIdsKey,
    blockedTagIdsKey,
  ]);

  const handleAddBlockedEntity = (type: BlockedSearchType, entity: BlockedSearchResult) => {
    addExcludedEntity(type, entity);
    setBlockedQueries((current) => ({ ...current, [type]: '' }));
    setBlockedResults((current) => ({ ...current, [type]: [] }));
  };

  return (
    <SettingsRow className="space-y-3">
      <div>
        <p className="text-sm text-pearl-200">{t`Blocked content`}</p>
        <p className="mt-0.5 text-xs text-pearl-500">
          {t`Block scenes, performers, and tags so they stay out of browse and discovery surfaces.`}
        </p>
      </div>

      <div className="space-y-4">
        {BLOCKED_SEARCH_TYPES.map((type) => {
          const copy = getBlockedSearchCopy(type);
          const full = excludedEntities[type].length >= EXCLUDED_ENTITY_LIMITS[type];
          return (
            <div key={type} className="space-y-2">
              <label
                htmlFor={`blocked-${type}`}
                className="block text-xs font-medium uppercase tracking-[0.16em] text-pearl-500"
              >
                {copy.inputLabel}
              </label>
              <input
                id={`blocked-${type}`}
                type="text"
                value={blockedQueries[type]}
                disabled={full}
                aria-describedby={`block-limit-${type}`}
                onChange={(event) =>
                  setBlockedQueries((current) => ({ ...current, [type]: event.target.value }))
                }
                placeholder={copy.placeholder}
                className="min-h-[44px] w-full rounded-lg border border-noir-700 bg-noir-900 px-3 py-2.5 text-sm text-pearl-100 placeholder:text-pearl-500 focus:border-crimson-500 focus:outline-none disabled:opacity-50"
              />
              {hiddenEntityGroups.filter((group) => group.type === type).map(limitNote)}
              {blockedLoading[type] ? (
                <p className="text-xs text-pearl-500">{t`Searching...`}</p>
              ) : null}
              {blockedResults[type].length > 0 && !full ? (
                <div className="flex flex-wrap gap-2">
                  {blockedResults[type].map((result) => (
                    <button
                      key={`${type}-${result.id}`}
                      type="button"
                      onClick={() => handleAddBlockedEntity(type, result)}
                      className="min-h-[44px] rounded-md border border-noir-600 bg-noir-800 px-3 py-2 text-sm text-pearl-200 transition-colors hover:bg-noir-700"
                      aria-label={copy.addLabel(result.name)}
                    >
                      {result.name}
                    </button>
                  ))}
                </div>
              ) : null}
            </div>
          );
        })}
      </div>

      {hasHiddenContent ? (
        <div className="space-y-3">
          {hiddenEntityGroups.map((group) =>
            group.entities.length > 0 ? (
              <div key={group.type} className="space-y-2">
                <p className="text-xs font-medium uppercase tracking-[0.16em] text-pearl-500">
                  {group.label}
                </p>
                {group.type === 'studios' && limitNote(group)}
                <div className="flex flex-wrap gap-2">
                  {group.entities.map((entity) => (
                    <span
                      key={`${group.type}-${entity.id}`}
                      className="flex items-center gap-1 rounded-md border border-noir-600 bg-noir-800 ps-3 text-xs font-medium text-pearl-200"
                    >
                      {entity.name}
                      <button
                        type="button"
                        onClick={() => removeExcludedEntity(group.type, entity.id)}
                        className="flex h-11 w-11 items-center justify-center rounded-md transition-colors duration-150 hover:bg-noir-700"
                        aria-label={getRemoveBlockedLabel(group.type, entity.name)}
                      >
                        <XMarkIcon className="h-3.5 w-3.5" aria-hidden="true" />
                      </button>
                    </span>
                  ))}
                </div>
              </div>
            ) : null
          )}
        </div>
      ) : (
        <p className="text-xs text-pearl-500">{t`No blocked content yet.`}</p>
      )}
    </SettingsRow>
  );
};

export default BlockedContentSettings;
