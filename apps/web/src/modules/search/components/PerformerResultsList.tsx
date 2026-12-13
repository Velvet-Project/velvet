import SearchResultArtwork from './SearchResultArtwork';
import React from 'react';
import { useNavigate } from '@tanstack/react-router';
import SearchSectionHeader from './SearchSectionHeader';
import { getSearchNavigationIntent, normalizeSearchResult } from '../searchContracts';

import { plural, t } from '@lingui/core/macro';
import { getGenderLabel } from '../../../utils/performerFilterData';

interface PerformerResult {
  id: string;
  name: string;
  image_path?: string;
  sceneCount?: number;
  gender?: string;
  artworkResolved?: boolean;
}

interface PerformerResultsListProps {
  performers: PerformerResult[];
  selectedIndex: number | null;
  optionIdPrefix?: string;
  baseIndex: number;
  onMouseEnter: (globalIndex: number) => void;
  onSelect: () => void;
}

const PerformerResultsList: React.FC<PerformerResultsListProps> = ({
  performers,
  selectedIndex,
  optionIdPrefix,
  baseIndex,
  onMouseEnter,
  onSelect,
}) => {
  const navigate = useNavigate();

  if (performers.length === 0) return null;

  return (
    <div>
      <SearchSectionHeader title={t`Performers`} compact />
      {performers.map((performer, i) => {
        const globalIndex = baseIndex + i;
        const isSelected = selectedIndex === globalIndex;

        return (
          <button
            key={performer.id}
            onClick={() => {
              navigate(
                getSearchNavigationIntent(
                  normalizeSearchResult({
                    kind: 'performer',
                    id: performer.id,
                    name: performer.name,
                  })
                )
              );
              onSelect();
            }}
            onMouseEnter={() => onMouseEnter(globalIndex)}
            id={optionIdPrefix && optionIdPrefix + globalIndex}
            data-search-index={globalIndex}
            role="option"
            aria-selected={isSelected}
            className={`w-full flex items-center gap-3 px-3 py-2.5 min-h-[44px] text-start transition-all duration-150 ${
              isSelected ? 'bg-noir-700' : 'hover:bg-noir-700/50'
            }`}
          >
            {/* Circular avatar */}
            <SearchResultArtwork
              id={performer.id}
              kind="performer"
              src={performer.image_path}
              resolved={performer.artworkResolved}
              className="shrink-0 w-9 h-9 rounded-full object-cover bg-noir-700"
            />
            {/* Name, gender and scene count */}
            <div className="flex-1 min-w-0">
              <div className="text-sm text-pearl-100 truncate">
                <bdi>{performer.name}</bdi>
              </div>
              {(performer.gender || performer.sceneCount !== undefined) && (
                <div className="text-xs text-pearl-500 truncate">
                  {[
                    performer.gender ? getGenderLabel(performer.gender) : '',
                    performer.sceneCount !== undefined
                      ? plural(performer.sceneCount, { one: '# scene', other: '# scenes' })
                      : '',
                  ]
                    .filter(Boolean)
                    .join(' · ')}
                </div>
              )}
            </div>
          </button>
        );
      })}
    </div>
  );
};

export default PerformerResultsList;
